package dag

import (
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// stalledRun is a run of an agent in its Main whose first task was admitted
// more than the bound ago and never reached a provider.
func stalledRun(t *testing.T, caller string) (*retryFixture, seam.OpaqueID) {
	t.Helper()
	f := newRetryFixture(t)
	if _, err := f.s.conversations.SelectAgentRoute(f.ctx, seam.SelectAgentRouteCommand{CatalogActionOwner: seam.CatalogActionOwner{CommandID: seam.NewOpaqueID(), Endpoint: f.endpoint},
		StandingAgentID: f.parent.StandingAgentID, ConversationID: f.parent.ConversationID}); err != nil {
		t.Fatal(err)
	}
	attempt, _ := f.admit("task")
	f.s.started = time.Now().Add(-time.Hour)
	if err := f.s.mutate(f.run, func(r *runDoc) error {
		_, a := r.attempt(attempt)
		a.AdmittedAt = time.Now().Add(-dispatchStallAfter - time.Minute).UTC().Format(time.RFC3339Nano)
		r.CallerOperationID = caller
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f, attempt
}

func (f *retryFixture) notices() []seam.InboxItem {
	f.t.Helper()
	items, err := f.s.conversations.PrepareInboxStart(f.ctx, f.parent.ConversationID)
	if err != nil {
		f.t.Fatal(err)
	}
	return items
}

// gormlin_bugs 94: an attempt that never starts is told to the parent once.
func TestAStalledAttemptIsToldOnce(t *testing.T) {
	f, attempt := stalledRun(t, "submit")
	for range 3 {
		if err := f.s.Reconcile(f.ctx, f.run); err != nil {
			t.Fatal(err)
		}
	}
	f.s.stall.warned = nil // what a restart forgets; the saved run remembers
	if err := f.s.Reconcile(f.ctx, f.run); err != nil {
		t.Fatal(err)
	}
	items := f.notices()
	if len(items) != 1 || items[0].DAGHold == nil || items[0].DAGHold.Kind != seam.DAGNoticeStalled || items[0].DAGHold.AttemptID != attempt || items[0].Origin != seam.InboxOriginDAGHold {
		t.Fatalf("notices of a stalled attempt: %+v", items)
	}
	text := items[0].Content.Blocks[0].Text
	for _, want := range []string{"task task", "after 4m0s", "stays pending", "retry replaces", "cancel ends", "run_id=" + string(f.run), "task_id=task"} {
		if !strings.Contains(text, want) {
			t.Errorf("the notice does not say %q:\n%s", want, text)
		}
	}
	if run, err := f.state(); err != nil || len(run.HoldWakes) != 1 || run.task("task").State != "pending" || run.State != "running" {
		t.Fatalf("a stall is only told: %v %s", err, run.task("task").State)
	}
	if out, err := f.s.QueuePlainRetry(f.ctx, seam.DAGTaskCommand{Endpoint: f.endpoint, CommandID: "retry", Action: seam.DAGActionRetry, RunID: f.run, TaskID: "task"}); err != nil || out.Disposition != reasonRetryQueued {
		t.Fatalf("the retry the notice names: %+v %v", out, err)
	}
}
