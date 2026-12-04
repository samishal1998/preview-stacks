package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/auth"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/events"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/exec"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/share"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/spec"
)

const (
	lqToken  = "t0ken-0123456789abcdef"
	lqSecret = "s3cr3t-db-password-value"
	// web and api.v2 ship to Loki; db keeps its own driver.
	lqCompose = `services:
  web: {image: nginx}
  api.v2: {image: a}
  db:
    image: postgres
    logging: {driver: json-file}
`
	lqPath = "/api/deployments/pr-1/logs/query"
)

// lokiFake is an httptest Loki that records each query_range it is asked.
type lokiFake struct {
	*httptest.Server
	mu     sync.Mutex
	hits   []url.Values
	answer func(w http.ResponseWriter)
}

func (f *lokiFake) asked() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values{}, f.hits...)
}

func lqStreams(streams string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[` + streams + `]}}`))
	}
}

func lqStream(label string, values ...string) string {
	return `{"stream":{"compose_project":"pr-1","service_name":"` + label + `"},"values":[` + strings.Join(values, ",") + `]}`
}

func lqValue(ns int64, line string) string {
	b, _ := json.Marshal([2]string{strconv.FormatInt(ns, 10), line})
	return string(b)
}

type lqDocker int

const (
	lqLokiUp lqDocker = iota
	lqNoLoki
	lqSilent
)

// lqServer is a real New() server holding deployment pr-1 (stack pr-1), a fake docker and a fake Loki
// reached through Options.LokiURL.
func lqServer(t *testing.T, docker lqDocker, compose string, answer func(http.ResponseWriter)) (*Server, *lokiFake) {
	t.Helper()
	f := &lokiFake{answer: answer}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/loki/api/v1/query_range" {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.hits = append(f.hits, r.URL.Query())
		f.mu.Unlock()
		f.answer(w)
	}))
	t.Cleanup(f.Close)
	s, err := New(Options{DataDir: t.TempDir(), Token: lqToken, RoutingDir: t.TempDir(), LokiURL: f.URL, Bus: events.New(), Log: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	d := exec.NewFake(nil, "")
	d.Answer = func(cmd string) (exec.Result, bool) {
		switch {
		case strings.HasPrefix(cmd, "docker ps -aq"):
			switch docker {
			case lqSilent:
				return exec.Result{OK: false, Code: 1, Stderr: "Cannot connect to the Docker daemon"}, true
			case lqNoLoki:
				return exec.Result{OK: true}, true
			}
			return exec.Result{OK: true, Stdout: "l1\n"}, true
		case strings.HasPrefix(cmd, "docker inspect"):
			return exec.Result{OK: true, Stdout: loggingInspect}, true
		}
		return exec.Result{OK: true}, true
	}
	s.host = d
	if _, err := s.hostVars.Put("DB_PASSWORD", lqSecret, true); err != nil {
		t.Fatal(err)
	}
	crDeploy(t, s, "pr-1", "pr-1", compose)
	return s, f
}

var lqRoot = &auth.Principal{Kind: auth.KindRoot}

// lqGet drives dispatch and the role gate as `who`.
func lqGet(t *testing.T, s *Server, who *auth.Principal, rawQuery string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	target := lqPath
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	r := httptest.NewRequest("GET", target, nil)
	if err := s.routes(w, r, lqPath, who, map[string]string{}); err != nil {
		s.fail(w, err)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s: not a JSON object: %d %s", target, w.Code, w.Body.String())
	}
	return w.Code, out
}

// lqCompact is the body without its indentation, key order kept.
func lqCompact(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, w.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestLokiQuerySelector(t *testing.T) {
	t.Run("the stack label follows the orchestrator and splits a shared service_name", func(t *testing.T) {
		// negative control: return "compose_project" for swarm in lokiStackLabel — a swarm stack's query matches no stream.
		// negative control: drop the stack label from lokiQuery — the two queries are one string.
		swarm := &spec.Stack{Compose: &spec.ComposeSpec{Orchestrator: spec.Swarm}}
		compose := &spec.Stack{Compose: &spec.ComposeSpec{Orchestrator: spec.Compose}}
		if lokiStackLabel(swarm) != "swarm_stack" || lokiStackLabel(compose) != "compose_project" {
			t.Errorf("got %s, %s", lokiStackLabel(swarm), lokiStackLabel(compose))
		}
		if a, b := lokiQuery("compose_project", "pr-1", []string{"api-web"}, "", ""), lokiQuery("compose_project", "pr-1-api", []string{"web"}, "", ""); a == b {
			t.Errorf("both are %s", a)
		}
	})

	t.Run("one service is an exact match", func(t *testing.T) {
		// negative control: build one service with `=~` — the string differs.
		if got := lokiQuery("compose_project", "pr-1", []string{"web"}, "", ""); got != `{compose_project="pr-1", service_name="pr-1-web"}` {
			t.Errorf("got %s", got)
		}
	})

	t.Run("several services are an anchored set that a longer sibling stack cannot match", func(t *testing.T) {
		// negative control: drop regexp.QuoteMeta from lokiQuery — `pr-1-apiXv2` matches.
		// negative control: build `{service_name=~"pr-1-.*"}` (a prefix) — the sibling labels match.
		got := lokiQuery("swarm_stack", "pr-1", []string{"web", "api.v2"}, "", "")
		if got != `{swarm_stack="pr-1", service_name=~"pr-1-web|pr-1-api\\.v2"}` {
			t.Fatalf("got %s", got)
		}
		pattern, err := strconv.Unquote(strings.TrimSuffix(strings.TrimPrefix(got, `{swarm_stack="pr-1", service_name=~`), `}`))
		if err != nil {
			t.Fatal(err)
		}
		// Loki anchors a regex matcher at both ends.
		re := regexp.MustCompile(`^(?:` + pattern + `)$`)
		for _, own := range []string{"pr-1-web", "pr-1-api.v2"} {
			if !re.MatchString(own) {
				t.Errorf("%s is not selected", own)
			}
		}
		for _, foreign := range []string{"pr-1-api-web", "pr-1-web-2", "pr-10-web", "pr-1-apiXv2", "xpr-1-web", "pr-1-db"} {
			if re.MatchString(foreign) {
				t.Errorf("%s is selected", foreign)
			}
		}
	})
}

func TestLokiQueryFiltersStayInsideOneString(t *testing.T) {
	// negative control: replace strconv.Quote(q) with `"` + q + `"` in lokiQuery — QuotedPrefix stops early or the round trip differs.
	const sel = `{compose_project="pr-1", service_name="pr-1-web"}`
	for _, in := range []string{
		`"`, "`", `\`, "\n", `} or {`, `"} or {service_name=~".+"`, `" } | unwrap x`, "\xff\xfe",
		`" | line_format "{{.x}}`, `") | count_over_time({a="b"}[1m]`, "`} | json | x=`", `\"`, "\x00",
	} {
		for _, c := range []struct {
			op, q, regex string
		}{{" |= ", in, ""}, {" |~ ", "", in}} {
			got := lokiQuery("compose_project", "pr-1", []string{"web"}, c.q, c.regex)
			rest, ok := strings.CutPrefix(got, sel+c.op)
			if !ok {
				t.Fatalf("%q: %s does not start with the selector and one operator", in, got)
			}
			lit, err := strconv.QuotedPrefix(rest)
			if err != nil || lit != rest || !strings.HasPrefix(lit, `"`) {
				t.Fatalf("%q: %s is not one double-quoted literal to the end (%q, %v)", in, rest, lit, err)
			}
			if back, err := strconv.Unquote(lit); err != nil || back != in {
				t.Errorf("%q: unquotes to %q (%v)", in, back, err)
			}
		}
	}

	t.Run("both filters, in order, and nothing else", func(t *testing.T) {
		// negative control: append the regex before q in lokiQuery — the string differs.
		if got := lokiQuery("compose_project", "pr-1", []string{"web"}, `a"b`, `c|d`); got != sel+` |= "a\"b" |~ "c|d"` {
			t.Errorf("got %s", got)
		}
	})
}

func TestLokiBase(t *testing.T) {
	// negative control: concatenate ip + ":3100" without JoinHostPort — the IPv6 case fails.
	if got := lokiBase("172.20.0.3"); got != "http://172.20.0.3:3100" {
		t.Errorf("got %s", got)
	}
	if got := lokiBase("fd00::3"); got != "http://[fd00::3]:3100" {
		t.Errorf("got %s", got)
	}
}

func TestLogsQuery(t *testing.T) {
	const t0 = int64(1796292000_000000000) // 2026-12-03T10:00:00Z

	t.Run("the query, the merge and the redaction", func(t *testing.T) {
		// negative control: return v[1] without redact.RedactText in lokiRange — the token and the stored secret come back.
		// negative control: drop the byLabel check — pr-1-api-web's line is returned.
		// negative control: drop the sort in lokiRange — the entries arrive stream by stream.
		s, f := lqServer(t, lqLokiUp, lqCompose, lqStreams(
			lqStream("pr-1-web", lqValue(t0+3, "c token="+lqToken), lqValue(t0+1, "a "+lqSecret+" end"))+","+
				lqStream("pr-1-api.v2", lqValue(t0+2, "b DB_PASSWORD=hunter2hunter2"))+","+
				lqStream("pr-1-api-web", lqValue(t0+9, "another stack's line")),
		))
		before := time.Now()
		code, got := lqGet(t, s, lqRoot, "")
		after := time.Now()
		if code != 200 {
			t.Fatalf("%d %v", code, got)
		}
		want := `{"direction":"backward","entries":[` +
			`{"service":"web","text":"c token=••••••","ts":"2026-12-03T10:00:00.000000003Z"},` +
			`{"service":"api.v2","text":"b DB_PASSWORD=••••••","ts":"2026-12-03T10:00:00.000000002Z"},` +
			`{"service":"web","text":"a •••••• end","ts":"2026-12-03T10:00:00.000000001Z"}],` +
			`"limit":200,"lines":3,"service":null,"since":null,"stack":"pr-1","until":null}`
		if b, _ := json.Marshal(got); string(b) != want {
			t.Errorf("body\n got %s\nwant %s", b, want)
		}
		hits := f.asked()
		if len(hits) != 1 {
			t.Fatalf("%d upstream calls", len(hits))
		}
		// Field order is the contract (rule 1), which a decoded map cannot show.
		w := httptest.NewRecorder()
		if err := s.routes(w, httptest.NewRequest("GET", lqPath, nil), lqPath, lqRoot, map[string]string{}); err != nil {
			t.Fatal(err)
		}
		if order := `{"stack":"pr-1","service":null,"since":null,"until":null,"limit":200,"direction":"backward","lines":3,"entries":[{"ts":"2026-12-03T10:00:00.000000003Z","service":"web","text":"c token=`; !strings.HasPrefix(lqCompact(t, w), order) {
			t.Errorf("field order: %s", w.Body.String())
		}
		h := hits[0]
		if h.Get("query") != `{compose_project="pr-1", service_name=~"pr-1-web|pr-1-api\\.v2"}` || h.Get("limit") != "200" || h.Get("direction") != "backward" {
			t.Errorf("asked %v", h)
		}
		start, _ := strconv.ParseInt(h.Get("start"), 10, 64)
		end, _ := strconv.ParseInt(h.Get("end"), 10, 64)
		if end < before.UnixNano() || end > after.UnixNano() || end-start != int64(time.Hour) {
			t.Errorf("window %d..%d, want the hour before now", start, end)
		}

		t.Run("forward is oldest first", func(t *testing.T) {
			// negative control: ignore `direction` in lokiRange's sort — the first entry is still the newest.
			_, got := lqGet(t, s, lqRoot, "direction=forward")
			first := got["entries"].([]any)[0].(map[string]any)
			if first["ts"] != "2026-12-03T10:00:00.000000001Z" || f.asked()[2].Get("direction") != "forward" {
				t.Errorf("first %v, asked %v", first, f.asked()[2])
			}
		})

		t.Run("limit truncates what Loki over-returned, and is capped", func(t *testing.T) {
			// negative control: drop the `len(entries) > limit` cut — three entries come back for limit=2.
			// negative control: clamp to 5000 instead of 2000 — the echo and the upstream limit read 5000.
			_, got := lqGet(t, s, lqRoot, "limit=2")
			if n := len(got["entries"].([]any)); n != 2 || got["lines"] != float64(2) || got["limit"] != float64(2) {
				t.Errorf("limit=2: %d entries, %v", n, got)
			}
			_, got = lqGet(t, s, lqRoot, "limit=999999")
			hits := f.asked()
			if got["limit"] != float64(2000) || hits[len(hits)-1].Get("limit") != "2000" {
				t.Errorf("cap: echoed %v, asked %s", got["limit"], hits[len(hits)-1].Get("limit"))
			}
			_, got = lqGet(t, s, lqRoot, "limit=nope")
			if got["limit"] != float64(200) {
				t.Errorf("default: %v", got["limit"])
			}
		})

		t.Run("service narrows to one exact label, and the filters ride quoted", func(t *testing.T) {
			// negative control: skip `logged = []string{svc}` — the selector still lists both services.
			code, got := lqGet(t, s, lqRoot, "service=web&q="+url.QueryEscape(`"} or {`)+"&regex="+url.QueryEscape("a|b")+"&since=2h&until=1h")
			hits := f.asked()
			h := hits[len(hits)-1]
			if code != 200 || h.Get("query") != `{compose_project="pr-1", service_name="pr-1-web"} |= "\"} or {" |~ "a|b"` {
				t.Errorf("%d asked %s", code, h.Get("query"))
			}
			if got["service"] != "web" || got["since"] != "2h" || got["until"] != "1h" {
				t.Errorf("echo %v", got)
			}
			start, _ := strconv.ParseInt(h.Get("start"), 10, 64)
			end, _ := strconv.ParseInt(h.Get("end"), 10, 64)
			if end-start != int64(time.Hour) || time.Since(time.Unix(0, end)) < time.Hour {
				t.Errorf("window %d..%d", start, end)
			}
		})

		t.Run("an RFC3339 window is passed through in nanoseconds", func(t *testing.T) {
			// negative control: parse since/until with durations only — 400.
			code, _ := lqGet(t, s, lqRoot, "since=2026-12-01T00:00:00Z&until=2026-12-02T00:00:00.5Z")
			hits := f.asked()
			h := hits[len(hits)-1]
			if code != 200 || h.Get("start") != "1796083200000000000" || h.Get("end") != "1796169600500000000" {
				t.Errorf("%d asked %v", code, h)
			}
		})
	})

	t.Run("bad parameters are 400 and never reach Loki", func(t *testing.T) {
		// negative control: drop the membership check on `service` — service=db is asked of Loki as pr-1-db.
		// negative control: drop the logQueryMaxSpan check — the 169h window is 200.
		s, f := lqServer(t, lqLokiUp, lqCompose, lqStreams(""))
		for q, want := range map[string]string{
			"service=..%2Fx":                       "not a valid compose service name",
			"service=db":                           `"db" is not a service of this deployment that ships logs to Loki`,
			"service=api-web":                      "not a service of this deployment",
			"direction=sideways":                   "is not backward or forward",
			"since=nope":                           `since="nope" is not a duration`,
			"until=2026-13-45T99:00:00Z":           "is not a duration",
			"since=169h":                           "the window is longer than 168h",
			"since=8d":                             "the window is longer than 168h",
			"since=1h&until=2h":                    "since must be before until",
			"since=1h&until=1h":                    "since must be before until",
			"since=99999999999999999999999d":       "the window is longer than 168h",
			"regex=" + url.QueryEscape("a("):       "regex is not a valid RE2 expression",
			"q=" + strings.Repeat("x", 257):        "q is longer than 256 characters",
			"regex=" + strings.Repeat("x", 257):    "regex is longer than 256 characters",
			"since=2026-12-01T00:00:00Z&until=30d": "since must be before until",
		} {
			code, got := lqGet(t, s, lqRoot, q)
			if msg, _ := got["error"].(string); code != 400 || !strings.Contains(msg, want) {
				t.Errorf("%s: %d %v, want 400 %q", q, code, got, want)
			}
		}
		if n := len(f.asked()); n != 0 {
			t.Errorf("%d upstream calls", n)
		}
		if code, _ := lqGet(t, s, lqRoot, "since=168h"); code != 200 {
			t.Errorf("the 168h window itself: %d", code)
		}
	})

	t.Run("no logged service is 200 with [] and no upstream call", func(t *testing.T) {
		// negative control: call lokiRange with an empty list — Loki is asked an empty selector.
		// negative control: start `entries` nil — the JSON reads null.
		s, f := lqServer(t, lqLokiUp, "services:\n  db:\n    image: postgres\n    logging: {driver: json-file}\n", lqStreams(""))
		w := httptest.NewRecorder()
		if err := s.routes(w, httptest.NewRequest("GET", lqPath, nil), lqPath, lqRoot, map[string]string{}); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || !strings.HasSuffix(lqCompact(t, w), `"lines":0,"entries":[]}`) || len(f.asked()) != 0 {
			t.Errorf("%d %s, %d upstream calls", w.Code, w.Body.String(), len(f.asked()))
		}
	})

	t.Run("logging off is 409, docker silent is 503", func(t *testing.T) {
		// negative control: drop the `!found` branch — logging off reaches the fake Loki and answers 200.
		// negative control: fold `!reachable` into `!found` — a silent docker answers 409.
		s, f := lqServer(t, lqNoLoki, lqCompose, lqStreams(""))
		code, got := lqGet(t, s, lqRoot, "")
		if code != 409 || got["error"] != "logging is off on this host. Turn it on with: pstack logging loki" {
			t.Errorf("off: %d %v", code, got)
		}
		if len(f.asked()) != 0 {
			t.Error("Loki was asked with logging off")
		}
		s, _ = lqServer(t, lqSilent, lqCompose, lqStreams(""))
		code, got = lqGet(t, s, lqRoot, "")
		if code != 503 || got["error"] != "docker did not answer, so Loki could not be found" {
			t.Errorf("silent: %d %v", code, got)
		}
	})

	t.Run("a Loki with no address on the logs network is 503, and one that does not answer names the fix", func(t *testing.T) {
		// negative control: dial lokiBase("") when the IP is empty — the sentence is the dial failure's.
		// negative control: map a client error to 502 — the code differs.
		s, _ := lqServer(t, lqLokiUp, lqCompose, lqStreams(""))
		s.opts.LokiURL = "" // loggingInspect carries no NetworkSettings: found, no address
		code, got := lqGet(t, s, lqRoot, "")
		if code != 503 || got["error"] != "Loki is not running. See the Control page." {
			t.Errorf("no address: %d %v", code, got)
		}
		s.opts.LokiURL = "http://127.0.0.1:1"
		code, got = lqGet(t, s, lqRoot, "")
		if msg, _ := got["error"].(string); code != 503 || !strings.Contains(msg, "run: pstack upgrade") {
			t.Errorf("refused: %d %v", code, got)
		}
	})

	t.Run("Loki's error body is never echoed", func(t *testing.T) {
		// negative control: append the upstream body to the 502 sentence — MARKER appears.
		for status, want := range map[int]string{400: "Loki refused the query (HTTP 400)", 429: "Loki refused the query (HTTP 429)", 500: "Loki answered HTTP 500", 204: "Loki answered HTTP 204"} {
			s, _ := lqServer(t, lqLokiUp, lqCompose, func(w http.ResponseWriter) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`parse error MARKER-7f3a at line 1: {service_name="pr-2-web"}`))
			})
			w := httptest.NewRecorder()
			if err := s.routes(w, httptest.NewRequest("GET", lqPath, nil), lqPath, lqRoot, map[string]string{}); err != nil {
				t.Fatal(err)
			}
			if w.Code != 502 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "MARKER") || strings.Contains(w.Body.String(), "pr-2") {
				t.Errorf("%d: %d %s", status, w.Code, w.Body.String())
			}
		}
	})

	t.Run("a redirect is an answer, never a hop", func(t *testing.T) {
		// negative control: drop CheckRedirect from lokiClient — the target is hit and its lines come back 200.
		var hops int
		var mu sync.Mutex
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hops++
			mu.Unlock()
			lqStreams(lqStream("pr-1-web", lqValue(t0, "from the redirect target")))(w)
		}))
		defer target.Close()
		s, _ := lqServer(t, lqLokiUp, lqCompose, func(w http.ResponseWriter) {
			w.Header().Set("location", target.URL+"/loki/api/v1/query_range")
			w.WriteHeader(302)
		})
		code, got := lqGet(t, s, lqRoot, "")
		mu.Lock()
		defer mu.Unlock()
		if code != 502 || got["error"] != "Loki answered HTTP 302" || hops != 0 {
			t.Errorf("%d %v, %d hops", code, got, hops)
		}
	})

	t.Run("an oversized body is bounded", func(t *testing.T) {
		// negative control: read res.Body without io.LimitReader in lokiRange — the fake gets all 64 MiB out.
		// negative control: drop the `len(body) > logQueryMaxBody` check — the cut body fails to decode and the sentence is the unreadable one.
		const total = 64 << 20
		var wrote int
		done := make(chan struct{})
		s, _ := lqServer(t, lqLokiUp, lqCompose, func(w http.ResponseWriter) {
			defer close(done)
			chunk := []byte(strings.Repeat("x", 1<<20))
			for wrote < total {
				n, err := w.Write(chunk)
				wrote += n
				if err != nil {
					return
				}
			}
		})
		code, got := lqGet(t, s, lqRoot, "")
		if code != 502 || got["error"] != "Loki's answer was over 16 MiB. Narrow the window or lower limit." {
			t.Errorf("%d %v", code, got)
		}
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the fake Loki is still writing")
		}
		// 16 MiB and a byte were read; the rest of what it wrote sat in socket buffers.
		if wrote >= 32<<20 {
			t.Errorf("Loki got %d MiB out of 64", wrote>>20)
		}
	})

	t.Run("anything but a streams answer is refused", func(t *testing.T) {
		// negative control: drop the `ResultType != "streams"` check — the empty matrix answers 200.
		for name, body := range map[string]string{
			"matrix":       `{"status":"success","data":{"resultType":"matrix","result":[]}}`,
			"matrix rows":  `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[[1796292000,"3"]]}]}}`,
			"vector":       `{"status":"success","data":{"resultType":"vector","result":[]}}`,
			"not success":  `{"status":"error","data":{"resultType":"streams","result":[]}}`,
			"not JSON":     `<html>`,
			"bad time":     `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"compose_project":"pr-1","service_name":"pr-1-web"},"values":[["soon","x"]]}]}}`,
			"empty object": `{}`,
		} {
			s, _ := lqServer(t, lqLokiUp, lqCompose, func(w http.ResponseWriter) { _, _ = w.Write([]byte(body)) })
			code, got := lqGet(t, s, lqRoot, "")
			if code != 502 || got["error"] != "Loki's answer could not be read" {
				t.Errorf("%s: %d %v", name, code, got)
			}
		}
	})

	t.Run("q and regex need developer; the rest is a viewer's", func(t *testing.T) {
		// negative control: drop the who.Allows(auth.Developer) gate — a viewer's and a share link's q reach Loki.
		s, f := lqServer(t, lqLokiUp, lqCompose, lqStreams(""))
		sh := &auth.Principal{Kind: auth.KindShare, Deployment: "pr-1", Views: []share.View{share.Logs}}
		for _, who := range []*auth.Principal{principalOf("viewer"), sh} {
			if code, _ := lqGet(t, s, who, ""); code != 200 {
				t.Errorf("%s: plain read %d", who.Kind, code)
			}
			n := len(f.asked())
			for _, q := range []string{"q=PASSWORD", "regex=PASSWORD%3Da"} {
				code, got := lqGet(t, s, who, q)
				if code != 403 || got["error"] != "q and regex need the developer role: they match unredacted lines" {
					t.Errorf("%s %s: %d %v", who.Kind, q, code, got)
				}
			}
			if len(f.asked()) != n {
				t.Errorf("%s: a refused filter reached Loki", who.Kind)
			}
		}
		for _, role := range []string{"developer", "maintainer", "admin"} {
			if code, _ := lqGet(t, s, principalOf(role), "q=PASSWORD&regex=a"); code != 200 {
				t.Errorf("%s: %d", role, code)
			}
		}
	})
}

// TestLogsQueryMirrorsLogsPermissions: the query route is reachable by exactly who reaches GET …/logs.
func TestLogsQueryMirrorsLogsPermissions(t *testing.T) {
	// negative control: drop the logsQueryRe row from permissions.go — every role is refused the query (default deny).
	// negative control: drop "/logs/query" from shareAllows' logs case — the in-scope share is refused.
	const logs, q = "/api/deployments/pr-1/logs", "/api/deployments/pr-1/logs/query"
	whos := []*auth.Principal{{Kind: auth.KindRoot}}
	for _, role := range []string{"viewer", "developer", "maintainer", "admin", "nobody"} {
		whos = append(whos, principalOf(role))
	}
	for _, who := range whos {
		for _, method := range []string{"GET", "POST", "PUT", "DELETE"} {
			if a, b := allowed(who, method, logs), allowed(who, method, q); a != b {
				t.Errorf("%v %s: logs %v, query %v", who, method, a, b)
			}
		}
	}
	if !allowed(principalOf("viewer"), "GET", q) || allowed(principalOf("nobody"), "GET", q) {
		t.Error("a viewer reads the query; an unranked role does not")
	}

	link := func(dep string, views ...share.View) *auth.Principal {
		return &auth.Principal{Kind: auth.KindShare, Deployment: dep, Views: views}
	}
	for _, c := range []struct {
		name string
		who  *auth.Principal
		want bool
	}{
		{"logs view, own deployment", link("pr-1", share.Logs), true},
		{"both views", link("pr-1", share.Details, share.Logs), true},
		{"details view only", link("pr-1", share.Details), false},
		{"logs view, another deployment", link("pr-2", share.Logs), false},
		{"no views", link("pr-1"), false},
	} {
		for _, method := range []string{"GET", "POST"} {
			a, b := shareAllows(c.who, method, logs), shareAllows(c.who, method, q)
			if a != b || (method == "GET" && b != c.want) || (method == "POST" && b) {
				t.Errorf("%s %s: logs %v, query %v, want %v", c.name, method, a, b, c.want)
			}
		}
	}
	// A longer path under the query is nobody's.
	if shareAllows(link("pr-1", share.Logs), "GET", q+"/x") {
		t.Error("a share reached a path under the query")
	}
}

// TestLogsQueryThroughTheGate: the whole chain, as a bearer and as a share link.
func TestLogsQueryThroughTheGate(t *testing.T) {
	// negative control: drop the logsQueryRe dispatch block from routes.go — the root call is 404.
	// negative control: drop "/logs/query" from shareAllows' logs case — the logs-view link is 403.
	s, _ := lqServer(t, lqLokiUp, lqCompose, lqStreams(lqStream("pr-1-web", lqValue(1, "hello"))))
	call := func(bearer, path string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		if bearer != "" {
			r.Header.Set("authorization", "Bearer "+bearer)
		}
		s.handle(w, r)
		return w.Code
	}
	link := func(dep string, views ...share.View) string {
		tok, _, err := share.Sign(lqToken, dep, views, 60_000, time.Now().UnixMilli())
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	for _, c := range []struct {
		name, bearer, path string
		want               int
	}{
		{"root", lqToken, lqPath, 200},
		{"no credential", "", lqPath, 401},
		{"an unknown deployment", lqToken, "/api/deployments/nope/logs/query", 404},
		{"a logs-view link", link("pr-1", share.Logs), lqPath, 200},
		{"a logs-view link with a filter", link("pr-1", share.Logs), lqPath + "?q=x", 403},
		{"a details-only link", link("pr-1", share.Details), lqPath, 403},
		{"another deployment's link", link("pr-2", share.Logs), lqPath, 403},
	} {
		if got := call(c.bearer, c.path); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestLogsQueryHyphenSplitNeighbour(t *testing.T) {
	// Stack pr-1 service api-web and stack pr-1-api service web both ship as service_name=pr-1-api-web.
	// negative control: drop the stack label from lokiQuery — the query is `{service_name="pr-1-api-web"}`, the neighbour's too.
	// negative control: drop the stack-label check in lokiRange — the neighbour's line is returned.
	stream := func(labels, line string) string {
		return `{"stream":{"service_name":"pr-1-api-web",` + labels + `},"values":[` + lqValue(1, line) + `]}`
	}
	s, f := lqServer(t, lqLokiUp, "services:\n  api-web: {image: nginx}\n", lqStreams(
		stream(`"compose_project":"pr-1"`, "mine")+","+
			stream(`"compose_project":"pr-1-api"`, "neighbour, compose")+","+
			stream(`"swarm_stack":"pr-1-api"`, "neighbour, swarm")+","+
			stream(`"host":"h"`, "no stack label"),
	))
	code, got := lqGet(t, s, lqRoot, "")
	if b, _ := json.Marshal(got["entries"]); code != 200 || string(b) != `[{"service":"api-web","text":"mine","ts":"1970-01-01T00:00:00.000000001Z"}]` {
		t.Errorf("%d %s", code, b)
	}
	if q := f.asked()[0].Get("query"); q != `{compose_project="pr-1", service_name="pr-1-api-web"}` {
		t.Errorf("query %s", q)
	}
}
