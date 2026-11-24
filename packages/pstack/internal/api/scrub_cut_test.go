package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/events"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jobs"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/registry"
)

// negative control: RedactText in startLifecycle's scrub → the secret's first characters are in the
// job record.
func TestACutStepMessageCarriesNoSecretPrefix(t *testing.T) {
	const secret = "NOT-A-REAL-SECRET-0123456789abcd"
	s, err := New(Options{DataDir: t.TempDir(), Token: "t0ken", RoutingDir: t.TempDir(), Bus: events.New(), Log: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	if _, err := s.hostVars.Put("DB_PASSWORD", secret, true); err != nil {
		t.Fatal(err)
	}
	// The hook's first stderr line is 290 characters and then the secret: stack.firstLine cuts it at
	// 300, ten characters into the value, before the scrub sees it.
	hook := `printf '%290s%s\n' '' '` + secret + `' | tr ' ' x >&2; exit 1`
	dep, err := s.registry.Put("pr-1", "version: 1\nstack: pr-1\naxes:\n  - name: db\n    up: \""+strings.ReplaceAll(hook, `\`, `\\`)+"\"\n    down: \"true\"\n", registry.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.resolveDep("pr-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	job, ok := s.startLifecycle("pr-1", dep, st, jobs.Up, lifecycleOptions{By: "test"})
	if !ok {
		t.Fatal("not started")
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if job, _ = s.jobs.Get(job.ID); job.State != jobs.Queued && job.State != jobs.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("job never finished")
		}
	}
	b, _ := json.Marshal(job)
	record := string(b)
	if job.State != jobs.Failed || !strings.Contains(record, strings.Repeat("x", 290)) {
		t.Fatalf("state %s, or the fixture's long line is not in the record: %s", job.State, record)
	}
	if strings.Contains(record, secret[:10]) {
		t.Errorf("the secret's first characters reached the job record: %s", record)
	}
}
