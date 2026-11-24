package api

import (
	"strings"
	"testing"
	"time"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/events"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jobs"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/log"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/registry"
)

// A job that has decided its outcome still reads `running` until its last line is written. A cancel
// POSTed then stops nothing, so it must not answer "cancelled".
//
// negative control: ignore Cancel's bool in the cancel route again → 200 `cancelled`.
func TestCancelWhileAJobIsEndingIsA409(t *testing.T) {
	s, err := New(Options{DataDir: t.TempDir(), Token: "t0ken", RoutingDir: t.TempDir(), Bus: events.New(), Log: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	dep, err := s.registry.Put("pr-1", "version: 1\nstack: pr-1\naxes:\n  - name: db\n    up: \"exec sleep 20\"\n    down: \"true\"\n", registry.PutOptions{})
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
	// The subscriber holds the job between deciding its outcome and publishing it: the last line is
	// fanned out to it synchronously, outside the registry's lock.
	ending, release := make(chan struct{}), make(chan struct{})
	_, _, off, ok := s.jobs.Subscribe(job.ID, func(e log.Event) {
		if strings.Contains(e.Message, "NOT undone") {
			close(ending)
			<-release
		}
	})
	if !ok {
		t.Fatal("no such job")
	}
	defer off()
	if !s.jobs.Cancel(job.ID, "the first cancel") {
		t.Fatal("the running job refused its cancel")
	}
	select {
	case <-ending:
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled job never wrote its last line")
	}
	if j, _ := s.jobs.Get(job.ID); j.State != jobs.Running {
		t.Fatalf("the fixture is not in the window: state %s", j.State)
	}
	code, body := crCall(t, s, "POST", "/api/jobs/"+job.ID+"/cancel", "")
	close(release)
	if code != 409 || body["cancelled"] != nil || !strings.Contains(body["error"].(string), "already finished") {
		t.Fatalf("cancel while ending = %d %v, want 409 already finished", code, body)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if j, _ := s.jobs.Get(job.ID); j.State == jobs.Cancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the job never ended")
		}
	}
}
