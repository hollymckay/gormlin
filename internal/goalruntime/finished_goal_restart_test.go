package goalruntime

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/homes/homestest"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A start used to append another 22 MB of requests when even one price was missing.
func TestTwoStartsLeaveFinishedGoalUsageAlone(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	open := func() *goals.Store {
		t.Helper()
		h, err := homestest.Open(t, root, nil)
		if err != nil {
			t.Fatal(err)
		}
		return goals.NewStore(h, nil, nil)
	}
	store := open()
	apply := func(c seam.GoalCommand) seam.GoalReceipt {
		t.Helper()
		c.SchemaVersion = seam.SchemaGoalsApply
		r, err := store.ApplyGoal(ctx, c, seam.GoalCommandContext{Actor: seam.GoalActorOperator, PrincipalID: "p1", DirectHumanRequest: true})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	created := apply(seam.GoalCommand{CommandID: "k1", Action: seam.GoalCreate, Spec: &seam.GoalSpec{Objective: "ship",
		Target: seam.GoalTarget{StandingAgentID: "a1", Original: seam.ConversationCoordinate{ConversationID: "c1", StandingAgentID: "a1", HeadID: "h1"}}}})
	done := apply(seam.GoalCommand{CommandID: "k2", Action: seam.GoalComplete, GoalID: created.GoalID, GoalRevision: created.Revision,
		Completion: &seam.GoalCompletion{Summary: "shipped"}})
	// Even a provisional record with no requests, prices or elapsed time counts.
	if _, err := store.AppendGoalAccountingSnapshot(ctx, seam.GoalAccountingSnapshot{GoalID: done.GoalID, CompletionReceiptID: done.ReceiptID,
		GoalRevision: done.Revision, State: "provisional", EvidenceFingerprint: "incomplete"}); err != nil {
		t.Fatal(err)
	}
	read := func(ext string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, "jobs", "goal", string(done.GoalID)+ext))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	body, history := read(".json"), read(".history")
	for start := 1; start <= 2; start++ {
		if next, err := New(open(), nil).ReconcileCompletionAccountingPage(ctx, "", 25); err != nil || next != "" {
			t.Fatalf("start %d: next %q, %v", start, next, err)
		}
		if !bytes.Equal(history, read(".history")) || !bytes.Equal(body, read(".json")) {
			t.Fatalf("start %d changed the finished goal", start)
		}
	}
}
