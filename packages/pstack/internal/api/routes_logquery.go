package api

// GET /api/deployments/:id/logs/query: one deployment's lines from Loki, redacted.
//
// The caller never writes LogQL. The selector is built here from the deployment's own compose
// services as exact `service_name` values under the stack's own `compose_project` / `swarm_stack`, and `q`/`regex` reach the query only inside one
// strconv.Quote literal each, so nothing a caller sends can close the selector, add a stage or turn
// the log query into a metric one. Loki is dialled by the address docker reports for the control
// `loki` container on the `logs` network, never by the name `loki`: pstack also sits on
// preview-ingress and preview-shared, where a preview service of that name would answer.
//
// `service_name` alone is ambiguous: stack `pr-1` service `api-web` and stack `pr-1-api` service
// `web` are both `pr-1-api-web`. The loki driver also labels every stream with the compose project
// or the swarm stack, which is the stack name, so the selector and the stream check both use it.

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/auth"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/autolabel"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/inspect"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/js"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jsonx"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/redact"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/registry"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/spec"
)

const (
	logQueryWindow  = time.Hour       // the default: the hour before `until`
	logQueryMaxSpan = 168 * time.Hour // the rendered max_query_lookback and the default retention
	logQueryMaxBody = 16 << 20
	logQueryMaxText = 256 // q and regex, in UTF-16 units
)

// lokiClient: no redirects (a 3xx is an answer, never a hop), no proxy (HTTP_PROXY must never carry
// a query off the host), a short dial so a pstack that is not on the logs network answers fast, and
// a total timeout under Loki's own 1m query_timeout.
var lokiClient = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		Proxy:       nil,
		DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
	},
}

// lokiBase is Loki's query API at the address docker reported.
func lokiBase(ip string) string { return "http://" + net.JoinHostPort(ip, "3100") }

// lokiStackLabel is the label the loki driver takes from docker's own project/namespace label.
func lokiStackLabel(st *spec.Stack) string {
	if st.Compose != nil && st.Compose.Orchestrator == spec.Swarm {
		return "swarm_stack"
	}
	return "compose_project"
}

// lokiQuery is the whole LogQL: the stack by `stackLabel`, an exact selector over
// `<stack>-<service>` labels, then the line filters. One service is `=`; several are `=~` over QuoteMeta'd alternatives, which Loki anchors at
// both ends, so it is a set and never a prefix. services must not be empty.
func lokiQuery(stackLabel, stack string, services []string, q, regex string) string {
	sel := `{` + stackLabel + `=` + strconv.Quote(stack) + `, `
	if len(services) == 1 {
		sel += `service_name=` + strconv.Quote(stack+"-"+services[0]) + `}`
	} else {
		alts := make([]string, len(services))
		for i, svc := range services {
			alts[i] = regexp.QuoteMeta(stack + "-" + svc)
		}
		sel += `service_name=~` + strconv.Quote(strings.Join(alts, "|")) + `}`
	}
	if q != "" {
		sel += ` |= ` + strconv.Quote(q)
	}
	if regex != "" {
		sel += ` |~ ` + strconv.Quote(regex)
	}
	return sel
}

// logQueryTime reads `since`/`until`: a duration is that long ago, anything else must be RFC3339.
func logQueryTime(raw string, now time.Time) (time.Time, bool) {
	if durationRe.MatchString(raw) {
		ms, ok := spec.ParseDuration(raw)
		if !ok {
			return time.Time{}, false
		}
		// Past any retention (365d at most). Capped so the Duration cannot overflow.
		if far := int64(400 * 24 * time.Hour / time.Millisecond); ms > far {
			ms = far
		}
		return now.Add(-time.Duration(ms) * time.Millisecond), true
	}
	t, err := time.Parse(time.RFC3339, raw)
	return t, err == nil
}

type logQueryEntry struct {
	Ts      string `json:"ts"`
	Service string `json:"service"`
	Text    string `json:"text"`
	ns      int64
}

// lokiStreams is the part of a query_range answer this route reads. A matrix or vector fails to
// decode into Values, which is one more way a metric answer is refused.
type lokiStreams struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Stream map[string]string `json:"stream"`
			Values [][2]string       `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

// deploymentLogsQuery is GET /api/deployments/:id/logs/query.
func (s *Server) deploymentLogsQuery(w http.ResponseWriter, r *http.Request, dep *registry.Deployment, vars map[string]string, who *auth.Principal) error {
	st, err := s.resolveDep(dep.ID, vars)
	if err != nil {
		return err
	}
	raw := r.URL.RawQuery

	// The services whose streams are this deployment's: read from the compose, no docker, so a stack
	// that is down or asleep still answers.
	logged := []string{}
	if st.Compose != nil {
		if doc, err := composeDoc(st, dep.Dir); err == nil {
			logged = autolabel.LoggedServices(doc, st.Compose.Profiles)
		}
	}
	svc, hasSvc := query(raw, "service")
	if hasSvc {
		if !serviceRe.MatchString(svc) {
			writeError(w, 400, `"`+svc+`" is not a valid compose service name`)
			return nil
		}
		// Membership is the scope: `api-web` on stack pr-1 would otherwise select pr-1-api's `web`.
		found := false
		for _, name := range logged {
			found = found || name == svc
		}
		if !found {
			writeError(w, 400, `"`+svc+`" is not a service of this deployment that ships logs to Loki`)
			return nil
		}
		logged = []string{svc}
	}

	text, _ := query(raw, "q")
	regex, _ := query(raw, "regex")
	for _, p := range [][2]string{{"q", text}, {"regex", regex}} {
		if js.Len(p[1]) > logQueryMaxText {
			writeError(w, 400, p[0]+" is longer than "+strconv.Itoa(logQueryMaxText)+" characters")
			return nil
		}
	}
	if _, err := regexp.Compile(regex); err != nil {
		writeError(w, 400, "regex is not a valid RE2 expression")
		return nil
	}

	now := time.Now()
	sinceRaw, hasSince := query(raw, "since")
	untilRaw, hasUntil := query(raw, "until")
	end, start := now, time.Time{}
	if hasUntil {
		t, ok := logQueryTime(untilRaw, now)
		if !ok {
			writeError(w, 400, `until="`+untilRaw+`" is not a duration (10m, 2h, 1h30m) or an RFC3339 time`)
			return nil
		}
		end = t
	}
	start = end.Add(-logQueryWindow)
	if hasSince {
		t, ok := logQueryTime(sinceRaw, now)
		if !ok {
			writeError(w, 400, `since="`+sinceRaw+`" is not a duration (10m, 2h, 1h30m) or an RFC3339 time`)
			return nil
		}
		start = t
	}
	if !start.Before(end) {
		writeError(w, 400, "since must be before until")
		return nil
	}
	if end.Sub(start) > logQueryMaxSpan {
		writeError(w, 400, "the window is longer than 168h")
		return nil
	}

	limit := int(clamp(numParam(raw, "limit", 200), 1, 2000, 200))
	direction := "backward"
	if d, ok := query(raw, "direction"); ok {
		if d != "backward" && d != "forward" {
			writeError(w, 400, `direction="`+d+`" is not backward or forward`)
			return nil
		}
		direction = d
	}

	// Loki filters on the lines as stored, unredacted: a match or a miss would tell a viewer or a
	// share link what a masked value is.
	if (text != "" || regex != "") && !who.Allows(auth.Developer) {
		writeError(w, 403, "q and regex need the developer role: they match unredacted lines")
		return nil
	}

	ip, found, reachable := inspect.LokiQueryIP(s.host)
	if !reachable {
		writeError(w, 503, "docker did not answer, so Loki could not be found")
		return nil
	}
	if !found {
		writeError(w, 409, "logging is off on this host. Turn it on with: pstack logging loki")
		return nil
	}
	base := s.opts.LokiURL
	if base == "" {
		if ip == "" {
			writeError(w, 503, "Loki is not running. See the Control page.")
			return nil
		}
		base = lokiBase(ip)
	}

	entries := []logQueryEntry{}
	if len(logged) > 0 {
		var status int
		var msg string
		if entries, status, msg = s.lokiRange(r, base, lokiStackLabel(st), st.Stack, logged, text, regex, start, end, limit, direction); status != 0 {
			writeError(w, status, msg)
			return nil
		}
	}

	var service any
	if hasSvc {
		service = svc
	}
	var since, until any
	if hasSince {
		since = sinceRaw
	}
	if hasUntil {
		until = untilRaw
	}
	writeJSON(w, 200, jsonx.O(
		"stack", st.Stack,
		"service", service,
		"since", since,
		"until", until,
		"limit", limit,
		"direction", direction,
		"lines", len(entries),
		"entries", entries,
	))
	return nil
}

// lokiRange asks Loki and returns the redacted entries in `direction` order, or a status and a
// sentence. Loki's own body is never part of the sentence.
func (s *Server) lokiRange(r *http.Request, base, stackLabel, stack string, services []string, text, regex string, start, end time.Time, limit int, direction string) ([]logQueryEntry, int, string) {
	const unreadable = "Loki's answer could not be read"
	params := url.Values{
		"query":     {lokiQuery(stackLabel, stack, services, text, regex)},
		"start":     {strconv.FormatInt(start.UnixNano(), 10)},
		"end":       {strconv.FormatInt(end.UnixNano(), 10)},
		"limit":     {strconv.Itoa(limit)},
		"direction": {direction},
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, strings.TrimRight(base, "/")+"/loki/api/v1/query_range?"+params.Encode(), nil)
	if err != nil {
		return nil, 503, "Loki's address could not be read"
	}
	res, err := lokiClient.Do(req)
	if err != nil {
		return nil, 503, "Loki did not answer. If this host was upgraded by hand, run: pstack upgrade (it puts pstack on the logs network)."
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode >= 400 && res.StatusCode < 500:
		return nil, 502, "Loki refused the query (HTTP " + strconv.Itoa(res.StatusCode) + ")"
	case res.StatusCode != 200:
		return nil, 502, "Loki answered HTTP " + strconv.Itoa(res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, logQueryMaxBody+1))
	if err != nil {
		return nil, 502, unreadable
	}
	if len(body) > logQueryMaxBody {
		return nil, 502, "Loki's answer was over 16 MiB. Narrow the window or lower limit."
	}
	var out lokiStreams
	if json.Unmarshal(body, &out) != nil || out.Status != "success" || out.Data.ResultType != "streams" {
		return nil, 502, unreadable
	}

	// The service of a line is looked up from the labels this server asked for, never cut out of the
	// label, and a stream it did not ask for, or another stack's, is dropped.
	byLabel := map[string]string{}
	for _, svc := range services {
		byLabel[stack+"-"+svc] = svc
	}
	secrets := append([]string{s.opts.Token}, s.secretValues()...)
	entries := []logQueryEntry{}
	for _, stream := range out.Data.Result {
		svc, ok := byLabel[stream.Stream["service_name"]]
		if !ok || (stream.Stream["compose_project"] != stack && stream.Stream["swarm_stack"] != stack) {
			continue
		}
		for _, v := range stream.Values {
			ns, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				return nil, 502, unreadable
			}
			entries = append(entries, logQueryEntry{
				Ts:      time.Unix(0, ns).UTC().Format(time.RFC3339Nano),
				Service: svc,
				// The same call, with the same values, as GET …/logs.
				Text: redact.RedactText(v[1], secrets...),
				ns:   ns,
			})
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if direction == "forward" {
			return entries[i].ns < entries[j].ns
		}
		return entries[i].ns > entries[j].ns
	})
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return entries, 0, ""
}
