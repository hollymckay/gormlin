package dag

import (
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// gormlin_bugs:500 as observed (run 5f41c02c): the reviewed task and the second
// reviewer are cancelled and the escalating reviewer is the last pending task.
// It settles and the run ends instead of reporting one active task forever.
func TestObservedZombieRunEnds(t *testing.T) {
	work := &taskDoc{ID: "codeview3", State: "cancelled", Current: "w3",
		Attempts: []*attemptDoc{{ID: "w3", State: "cancelled"}}}
	solAttempt := &attemptDoc{ID: "sol-1", State: "completed", Verdict: &verdictDoc{Decision: "reject",
		Outcome: seam.DAGVerdictEscalating, ReviewedTaskID: work.ID, ReviewedAttemptID: "w2"}}
	sol := &taskDoc{ID: "codeview3_sol", State: "pending", Current: solAttempt.ID, Attempts: []*attemptDoc{solAttempt}}
	rev2 := &taskDoc{ID: "codeview3_rev2", State: "cancelled"}
	run := &runDoc{State: "running", Tasks: []*taskDoc{work, sol, rev2},
		Edges: []edgeDoc{{Parent: work.ID, Child: sol.ID}, {Parent: work.ID, Child: rev2.ID}}}
	if !settleImpossibleDependents(&transitions{}, run) {
		t.Fatal("escalating reviewer of a cancelled task did not settle")
	}
	refreshRunState(run)
	if sol.State != "cancelled" || sol.Reason != "reviewed_task_cancelled" || run.State != "cancelled" {
		t.Fatalf("reviewer=%s/%s run=%s, want cancelled/reviewed_task_cancelled/cancelled", sol.State, sol.Reason, run.State)
	}
}
