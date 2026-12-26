package dag

import (
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// gormlin_bugs:547, run 1947018d at 14:09:24 PT: stop_run landed while a
// review task's child was retained but not yet activated. The admission
// returned the stop, recovery settled that attempt, and then refused the whole
// run on every later pass (admission_effect_unconfirmed), because the spent
// prepared-admission record was never released. The run stayed "running".
// This drives the same order through the real admission: the child is
// retained, the run is stopped, then activation sees the stop.
func TestStopRunDuringAdmissionDoesNotWedgeTheRun(t *testing.T) {
	f := newGoalHoldFixture(t, "a")
	f.s.activation.Lock() // hold activation: the admission stops after Retain
	type admitted struct{ err error }
	done := make(chan admitted, 1)
	go func() {
		_, err := f.s.admitTask(f.ctx, f.producer, f.run.RunID, "a", false)
		done <- admitted{err}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for retained := false; !retained; {
		if time.Now().After(deadline) {
			f.s.activation.Unlock()
			t.Fatal("the child was never retained")
		}
		_ = f.s.read(f.run.RunID, func(r *runDoc) error {
			if a := r.currentAttempt(r.task("a")); a != nil && a.Admission != nil {
				retained = true
			}
			return nil
		})
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := f.s.stopRun(f.ctx, seam.DAGTaskCommand{RunID: f.run.RunID, CommandID: seam.NewOpaqueID()}); err != nil {
		f.s.activation.Unlock()
		t.Fatalf("stop_run: %v", err)
	}
	f.s.activation.Unlock()
	got := <-done
	if got.err == nil {
		t.Fatal("the admission ignored the stop")
	}
	logs := f.logs.String()
	if strings.Contains(logs, "DAG child admission incomplete") || !strings.Contains(logs, "DAG child admission stopped by a requested cancel") {
		t.Fatalf("a requested stop was logged as a broken admission:\n%s", logs)
	}
	for pass := 1; pass <= 2; pass++ {
		if err := f.s.RecoverAdmissions(f.ctx, f.run.RunID); err != nil {
			t.Fatalf("recovery pass %d held the stopped run: %v\n%s", pass, err, f.logs.String())
		}
	}
	if err := f.s.Reconcile(f.ctx, f.run.RunID); err != nil {
		t.Fatalf("reconcile after the stop: %v", err)
	}
	if !strings.Contains(f.logs.String(), "DAG incomplete admission recovered after a requested cancel") {
		t.Fatalf("recovery after the stop is not a receipt:\n%s", f.logs.String())
	}
}
