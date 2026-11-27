package scheduler

import (
	"strings"
	"testing"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/spec"
)

func TestSleepIndexExactHostsAndGoRulesCaseInsensitively(t *testing.T) {
	// negative control: drop the "(?i)" prefix in Rebuild — APP-A.example.com stops matching.
	ix := NewSleepIndex()
	ix.Rebuild([]SleepEntry{
		{ID: "a", Hosts: []string{"app-a.example.com"}, Rules: []string{`^[a-z0-9-]+\.app-a\.example\.com$`}},
		{ID: "b"},
	})
	if ix.Size() != 2 {
		t.Errorf("size = %d", ix.Size())
	}
	if ix.Find("APP-A.example.com") != "a" || ix.Find("x.app-a.example.com") != "a" || ix.Find("app-b.example.com") != "" {
		t.Error("lookups")
	}
	// A rule RE2 rejects matches nothing and does not break the index.
	ix.Rebuild([]SleepEntry{{ID: "c", Hosts: []string{"c.example.com"}, Rules: []string{`(?=lookahead)`}}})
	if ix.Find("c.example.com") != "c" || ix.Size() != 1 {
		t.Error("a bad rule must be swallowed, the exact host kept")
	}
	exact, rules := SplitHosts([]string{"h.example.com", "(pattern) ^x$"})
	if strings.Join(exact, ",") != "h.example.com" || strings.Join(rules, ",") != "^x$" {
		t.Error("splitHosts")
	}
	if FormatDuration(5_400_000) != "1h30m" || FormatDuration(0) != "0s" || FormatDuration(86_400_000*3) != "3d" {
		t.Error("formatDuration")
	}
	if !strings.Contains(WakePage("h", "s<", Failed, "pull denied"), "s&lt;") {
		t.Error("wake page escaping")
	}
}

func TestTrafficMeterMovedResetUnreachable(t *testing.T) {
	// negative control: use `!=` instead of `>` in Sample's `total > prev` — the reset at 3000 counts
	// as a visit. (`>=` passes here: 1 >= 7 is false. The unchanged router in the next test catches it.)
	text := `traefik_router_requests_total{code="200",method="GET",protocol="http",router="app-wk@docker",service="app-wk@docker"} 5` + "\n"
	ok := true
	m := NewTrafficMeter("http://x/metrics", func(string) (string, bool) { return text, ok }, nil)
	m.Sample(1000)
	if !m.OK() || m.LastActivity([]string{"app-wk"}) != 0 {
		t.Error("first sample is a baseline")
	}
	text = strings.Replace(text, " 5", " 7", 1)
	m.Sample(2000)
	if m.LastActivity([]string{"app-wk"}) != 2000 {
		t.Error("an increase is activity")
	}
	text = strings.Replace(text, " 7", " 1", 1) // Traefik restarted
	m.Sample(3000)
	if m.LastActivity([]string{"app-wk"}) != 2000 {
		t.Error("a reset is a new baseline, not a visit")
	}
	ok = false
	m.Sample(4000)
	if m.OK() {
		t.Error("unreachable is not silence")
	}
	if NewTrafficMeter("", nil, nil).OK() {
		t.Error("no url: never ok")
	}
}

// Traefik creates a router's series on its first request, so a router that appears after the meter's
// baseline has just been visited.
func TestTrafficMeterARouterThatAppearsAfterTheBaselineIsActivity(t *testing.T) {
	// negative control: drop the `!seen && m.sampled && total > 0` arm in Sample — app-b reads 0.
	const a = `traefik_router_requests_total{code="200",method="GET",router="app-a@docker"} 5` + "\n"
	text := a
	m := NewTrafficMeter("http://x/metrics", func(string) (string, bool) { return text, true }, nil)
	m.Sample(1000)
	text = a + `traefik_router_requests_total{code="200",method="GET",router="app-b@docker"} 3` + "\n"
	m.Sample(2000)
	if got := m.LastActivity([]string{"app-b"}); got != 2000 {
		t.Errorf("a router's first request: last activity = %d, want 2000", got)
	}
	if got := m.LastActivity([]string{"app-a"}); got != 0 {
		t.Errorf("an unchanged router: last activity = %d, want 0", got)
	}
}

// A series that reads zero has served no request, whenever it appeared.
func TestTrafficMeterARouterThatAppearsAtZeroIsNotActivity(t *testing.T) {
	// negative control: drop `&& total > 0` from the `!seen` arm in Sample — app-b reads 2000.
	const a = `traefik_router_requests_total{code="200",method="GET",router="app-a@docker"} 5` + "\n"
	text := a
	m := NewTrafficMeter("http://x/metrics", func(string) (string, bool) { return text, true }, nil)
	m.Sample(1000)
	text = a + `traefik_router_requests_total{code="200",method="GET",router="app-b@docker"} 0` + "\n"
	m.Sample(2000)
	if got := m.LastActivity([]string{"app-b"}); got != 0 {
		t.Errorf("a router that appears at zero: last activity = %d, want 0", got)
	}
}

func TestTickDecidesAfterFromNewestContainerIdleFromMeterNeverTwice(t *testing.T) {
	// negative control: skip the `meta.Asleep` check — the second tick after sleeping sleeps again.
	var slept []string
	now := int64(1_000_000_000)
	metrics := `traefik_router_requests_total{router="app-wk@docker"} 1` + "\n"
	metricsOK := true
	meter := NewTrafficMeter("http://x", func(string) (string, bool) { return metrics, metricsOK }, nil)
	st, err := spec.Parse("version: 1\nstack: wk\ncompose: {file: c.yml, profiles: []}\nsleep: {idle: 1h, after: 2d}\naxes: []\n", map[string]string{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	asleep := false
	startedAt := now - 3_600_000 // deployed an hour ago
	s := New(Deps{
		List:    func() ([]Candidate, error) { return []Candidate{{ID: "wk", Kind: spec.Isolated, Asleep: asleep}}, nil },
		Resolve: func(string) (*spec.Stack, error) { return st, nil },
		Runtime: func(*spec.Stack) (RuntimeView, error) {
			sa := startedAt
			return RuntimeView{Reachable: true, StartedAt: []*int64{&sa}, Routers: []string{"app-wk"}}, nil
		},
		IsBusy: func(string) bool { return false },
		Sleep:  func(id string, _ *spec.Stack, reason string) { slept = append(slept, id+":"+reason); asleep = true },
		Meter:  meter,
		Now:    func() int64 { return now },
	})
	s.Tick() // baseline; idle clock starts at boot
	if len(slept) != 0 {
		t.Fatal("baseline")
	}
	now += 30 * 60_000
	s.Tick()
	if len(slept) != 0 {
		t.Fatal("30m idle < 1h")
	}
	now += 31 * 60_000
	metrics = strings.Replace(metrics, " 1", " 2", 1) // a visit just now
	s.Tick()
	if len(slept) != 0 {
		t.Fatal("activity reset the clock")
	}
	now += 61 * 60_000
	s.Tick()
	if strings.Join(slept, ",") != "wk:idle 1h" {
		t.Fatalf("got %v", slept)
	}
	s.Tick()
	if strings.Join(slept, ",") != "wk:idle 1h" {
		t.Fatal("asleep: not again")
	}

	// `after`: with the meter down, idle cannot decide, but a 2-day-old deploy can.
	slept = nil
	asleep = false
	metricsOK = false
	s.Tick()
	if len(slept) != 0 {
		t.Fatal("meter down: idle must not decide")
	}
	startedAt = now - 2*86_400_000
	s.Tick()
	if strings.Join(slept, ",") != "wk:after 2d" {
		t.Fatalf("got %v", slept)
	}
}

func TestWakePageSaysWhichOfTheThreeThingsIsTrue(t *testing.T) {
	// negative control: delete the `case Starting` arm so it falls into the default — a visitor
	// whose preview is already awake and merely still booting is told it "was asleep", which is the
	// class of untrue-but-plausible message this state exists to stop.
	page := func(state WakeState, err string) string { return WakePage("app-pr-9.example.com", "pr-9", state, err) }

	waking := page(Waking, "")
	if !strings.Contains(waking, "was asleep") || !strings.Contains(waking, `class="waking"`) {
		t.Errorf("waking: %s", waking)
	}
	// Starting is the window the report is about: awake, not answering. It must not claim sleep,
	// and it must keep the waking title and the breathing lamp (only .failed stills it).
	starting := page(Starting, "")
	if strings.Contains(starting, "was asleep") {
		t.Error("a woken stack was never asleep by then")
	}
	if !strings.Contains(starting, "is awake and getting ready to answer") || !strings.Contains(starting, `class="starting"`) {
		t.Errorf("starting: %s", starting)
	}
	if !strings.Contains(starting, "Waking your preview") || !strings.Contains(starting, `class="lamp"`) {
		t.Error("starting is still converging: it keeps the title and the lamp")
	}
	// Busy is a third true thing: not asleep, not booting — another job holds the stack.
	busy := page(Busy, "")
	if strings.Contains(busy, "was asleep") || !strings.Contains(busy, "another update") || !strings.Contains(busy, `class="busy"`) {
		t.Errorf("busy: %s", busy)
	}
	// A failure is a different page: it quotes the reason instead of breathing.
	failed := page(Failed, "app: exited with code 1")
	if !strings.Contains(failed, "couldn&#39;t start") || !strings.Contains(failed, "app: exited with code 1") {
		t.Errorf("failed: %s", failed)
	}
	if !strings.Contains(failed, `class="failed"`) {
		t.Error("the failed class is what stills the lamp")
	}
}

// negative control: return (boot, true) always → every row but "boot" fails.
func TestRecency(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	text := `traefik_router_requests_total{router="app-wk@docker"} 1`
	m := NewTrafficMeter("http://x/metrics", func(string) (string, bool) { return text, true }, nil)
	m.Sample(1000)
	text = `traefik_router_requests_total{router="app-wk@docker"} 2`
	m.Sample(9000)
	cases := []struct {
		name string
		rt   RuntimeView
		want int64
		ok   bool
	}{
		// negative control: drop the Reachable check → 5000 with ok.
		{"unreachable", RuntimeView{StartedAt: []*int64{ms(5000)}}, 0, false},
		// negative control: drop `|| len(rt.StartedAt) == 0` → 100 with ok.
		{"nothing runs", RuntimeView{Reachable: true, StartedAt: []*int64{}}, 0, false},
		// negative control: skip latestStart → 100 (boot).
		{"newest start", RuntimeView{Reachable: true, StartedAt: []*int64{ms(3000), nil, ms(5000)}}, 5000, true},
		// negative control: skip LastActivity → 5000.
		{"last request", RuntimeView{Reachable: true, StartedAt: []*int64{ms(5000)}, Routers: []string{"app-wk"}}, 9000, true},
		// negative control: start since at 0 instead of boot → 0.
		{"boot", RuntimeView{Reachable: true, StartedAt: []*int64{nil}}, 100, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := Recency(100, c.rt, m); got != c.want || ok != c.ok {
				t.Fatalf("Recency = %d %v, want %d %v", got, ok, c.want, c.ok)
			}
		})
	}
}
