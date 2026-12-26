package goalruntime

import (
	"context"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// reportChildWakeProgress is the agent's goal_progress: it moves the goal to its next revision.
func reportChildWakeProgress(t *testing.T, r *Runtime, goal seam.GoalReceipt) {
	t.Helper()
	if _, err := r.store.ApplyGoal(context.Background(), seam.GoalCommand{SchemaVersion: seam.SchemaGoalsApply, CommandID: seam.NewOpaqueID(),
		Action: seam.GoalProgressAction, GoalID: goal.GoalID, GoalRevision: goal.Revision, Progress: &seam.GoalProgress{Summary: "step"}},
		seam.GoalCommandContext{Actor: seam.GoalActorPrimaryAgent, PrincipalID: "p", SourceOperationID: "parent"}); err != nil {
		t.Fatalf("progress: %v", err)
	}
}

// prepareChildWake ends the job and leaves its wake in the named phase, as a host that ended there does:
// "pending" (the end is saved), "started" (no decision yet) or "prepared" (decided, its message saved but not queued;
// "decided after progress" is the same with a progress report between the job's end and the decision).
func prepareChildWake(t *testing.T, r *Runtime, c *conversation.Store, goal seam.GoalReceipt, job seam.JobTarget, coord seam.ConversationCoordinate, phase string) seam.GoalContinuationDecision {
	t.Helper()
	ctx := context.Background()
	if out, found, err := r.store.RecordGoalChildJobOutcome(ctx, job, "completed", time.Now()); err != nil || !found || !out.Continue {
		t.Fatalf("job end: %+v %v %v", out, found, err)
	}
	if phase == "pending" {
		return seam.GoalContinuationDecision{}
	}
	if phase == "decided after progress" {
		reportChildWakeProgress(t, r, goal)
	}
	if err := r.store.StartChildJobWake(ctx, goal.GoalID, job); err != nil {
		t.Fatal(err)
	}
	if phase == "started" {
		return seam.GoalContinuationDecision{}
	}
	d, err := r.store.EvaluateGoalBoundary(ctx, seam.GoalContinuationObservation{GoalID: goal.GoalID, BoundaryCommandID: job.JobID})
	if err != nil || d.Outcome != seam.GoalBoundaryContinueReady {
		t.Fatalf("decision: %+v %v", d, err)
	}
	route, revision, _ := syntheticChildRoute(ctx, seam.GoalTarget{})
	producer, _, err := c.OpenGoalCommandWorkProducer(ctx, ctx, "p", coord, job.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.AdmitWake(ctx, producer, seam.WakeCreateCommand{InboxOrigin: "goal", InboxSourceRef: string(goal.GoalID), CommandID: d.ContinuationCommand,
		ProducerRevision: 1, Source: coord, Destination: coord, RouteModel: &route, ExpectedConfigRevision: revision, Input: seam.TextContent("continue")},
		func(context.Context, seam.WakeAdmission) error { return context.Canceled }); err == nil {
		t.Fatal("the wake was queued, not only prepared")
	}
	return d
}

// restartChildWake is the next process's boot: fresh stores over the same home, and the goals settled at boot.
func restartChildWake(t *testing.T, h *homes.Homes, exit goals.PreviousExit) *Runtime {
	t.Helper()
	store := goals.NewStore(h, originalTarget{}, nil)
	if _, err := store.MarkInterruptedAtBoot(exit); err != nil {
		t.Fatal(err)
	}
	return New(store, nil)
}

// The goal's child job ends, the agent reports progress before the wake was delivered, and Gormlin restarts: the
// agent is told once that its job ended, not never (gormlin_bugs:221).
func TestChildWakeSurvivesProgressAndRestart(t *testing.T) {
	clean, crash := goals.PreviousExit{Known: true, Clean: true}, goals.PreviousExit{Known: true}
	for _, tc := range []struct {
		name, phase string
		exit        goals.PreviousExit
	}{{"pending clean", "pending", clean}, {"pending crash", "pending", crash}, {"started clean", "started", clean}, {"started crash", "started", crash},
		{"prepared clean", "prepared", clean}, {"prepared crash", "prepared", crash}, {"decided after progress", "decided after progress", crash}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			r, c, h, goal, job, coord := childWakeRetryFixture(t)
			prepareChildWake(t, r, c, goal, job.JobTarget, coord, tc.phase)
			reportChildWakeProgress(t, r, goal)
			r = restartChildWake(t, h, tc.exit)
			for pass := 1; pass <= 2; pass++ {
				if err := r.RetryChildJobWakes(ctx, ctx, c, syntheticChildRoute); err != nil {
					t.Fatalf("pass %d: %v", pass, err)
				}
			}
			// A clean boot already continues a goal whose wake was decided (host_restart.go); every other wake is recovery's.
			if n := pendingWakes(t, c, coord); n != 1 && tc.name != "prepared clean" {
				t.Fatalf("recovery delivered %d wakes, want 1", n)
			}
			if _, err := r.CheckInOnParkedGoals(ctx, ctx, c, time.Hour, syntheticChildRoute); err != nil {
				t.Fatal(err)
			}
			if n := pendingWakes(t, c, coord); n != 1 {
				t.Fatalf("the agent has %d wakes, want 1", n)
			}
		})
	}
}
