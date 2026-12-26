package goalruntime

import (
	"context"
	"encoding/json"

	"log/slog"
	"path/filepath"

	"testing"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/homes/homestest"
	"github.com/jeffpierce/gormlin/internal/jobfiles"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func childWakeRetryFixture(t *testing.T) (*Runtime, *conversation.Store, *homes.Homes, seam.GoalReceipt, seam.JobRecord, seam.ConversationCoordinate) {
	t.Helper()
	return childWakeRetryFixtureLogged(t, nil)
}

// childWakeRetryFixtureLogged is childWakeRetryFixture with the homes' logger (the jobs store's scan receipts go to it).
func childWakeRetryFixtureLogged(t *testing.T, log *slog.Logger) (*Runtime, *conversation.Store, *homes.Homes, seam.GoalReceipt, seam.JobRecord, seam.ConversationCoordinate) {
	t.Helper()
	ctx, root := context.Background(), t.TempDir()
	h, err := homestest.Open(t, root, log)
	if err != nil {
		t.Fatal(err)
	}
	c := conversation.NewStore(h, nil)
	if err = c.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	createdConversation, err := c.NewConversation(ctx, seam.NewConversationCommand{CatalogActionOwner: seam.CatalogActionOwner{CommandID: "new"}, Title: "Goal"})
	if err != nil {
		t.Fatal(err)
	}
	coord := createdConversation.Conversation
	g := goals.NewStore(h, originalTarget{}, log)
	spec := seam.GoalSpec{Objective: "wait", Target: seam.GoalTarget{StandingAgentID: coord.StandingAgentID, Original: coord}}
	created, err := g.ApplyGoal(ctx, seam.GoalCommand{SchemaVersion: seam.SchemaGoalsApply, CommandID: "create", Action: seam.GoalCreate, Spec: &spec}, seam.GoalCommandContext{Actor: seam.GoalActorOperator, PrincipalID: "p", DirectHumanRequest: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = g.CaptureGoalExecution(ctx, seam.GoalExecutionCapture{OperationID: "parent", PrincipalID: "p", StandingAgentID: coord.StandingAgentID, ConversationID: coord.ConversationID, WorkRole: "primary"}); err != nil {
		t.Fatal(err)
	}
	job := seam.JobRecord{JobTarget: seam.JobTarget{JobID: "job", JobAttemptID: "attempt"}, State: seam.JobTerminal, Outcome: seam.JobSucceeded}
	body, err := json.Marshal(struct {
		Record seam.JobRecord `json:"record"`
	}{Record: job})
	if err != nil {
		t.Fatal(err)
	}
	if err = h.Jobs.Write(jobfiles.Job{ID: "job", Kind: "command", State: jobfiles.StateDone, Body: body}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := g.LinkGoalChildJobToParentOperation(ctx, "parent", job.JobTarget); err != nil || !found {
		t.Fatalf("link: %v %v", found, err)
	}
	d, err := g.EvaluateGoalBoundary(ctx, seam.GoalContinuationObservation{GoalID: created.GoalID, BoundaryOperationID: "parent", OutstandingChildWork: []seam.OpaqueID{job.JobID}})
	if err != nil || d.Outcome != seam.GoalBoundaryAwaitChildren {
		t.Fatalf("await: %+v %v", d, err)
	}
	return New(g, nil), c, h, created, job, coord
}

func syntheticChildRoute(context.Context, seam.GoalTarget) (seam.RouteModelCoordinate, uint64, error) {
	return seam.RouteModelCoordinate{RouteModelIntent: seam.RouteModelIntent{AccountID: "account", RouteInstanceID: "route", RouteTypeID: "type", RouteGeneration: 1, CredentialReference: "credential", CredentialGeneration: 1, ConfigurationRevision: 1, BillingLaneID: "lane", VendorModelID: "model", ExecutionMode: seam.ExecutionModeOrdinary, ExplicitUnverified: true}, ObservationProvenance: seam.RouteModelObservationUnavailable}, 1, nil
}
