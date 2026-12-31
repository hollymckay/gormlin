package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/alerts"
	"github.com/jeffpierce/gormlin/internal/goalruntime"
	"github.com/jeffpierce/gormlin/internal/provider/codex"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	toolgoals "github.com/jeffpierce/gormlin/internal/tools/goals"
)

// registerGoalTools mounts the goal tool family, routes Codex's native plan
// updates into the conversation's active goal, and makes each blocked goal an
// alert event (badge, in-app notice and toast). It runs before the alert
// deliveries start, so a block that existed before this start is primed and not
// toasted again.
func registerGoalTools(registry *tools.Registry, runtime *goalruntime.Runtime, coords coordinateReader, alertStore *alerts.Store, endpoint seam.SurfaceEndpoint, log *slog.Logger) {
	toolgoals.Register(registry)
	if alertStore != nil {
		alertStore.AddDerivedEvents(runtime.BlockedGoalAlerts)
	}
	codex.SetPlanObserver(func(ctx context.Context, conversationID string, steps []codex.PlanStep) (bool, error) {
		return applyCodexPlan(ctx, runtime, coords, endpoint, log.With("module", "goals"), conversationID, steps)
	})
}

type coordinateReader interface {
	ReadConversationCoordinate(context.Context, seam.OpaqueID) (seam.ConversationCoordinate, error)
}

// applyCodexPlan turns one Codex plan update into progress on the conversation's
// newest goal that is not completed or stopped. It returns false when there is
// no such goal. Unchanged step lists with changed statuses become step updates;
// a changed list replaces the goal's steps. Either way the goal owner issues a
// receipt, and the INFO line names the Codex source.
func applyCodexPlan(ctx context.Context, runtime *goalruntime.Runtime, coords coordinateReader, endpoint seam.SurfaceEndpoint,
	log *slog.Logger, conversationID string, steps []codex.PlanStep) (bool, error) {
	coordinate, err := coords.ReadConversationCoordinate(ctx, seam.OpaqueID(conversationID))
	if err != nil {
		return false, fmt.Errorf("read conversation coordinate: %w", err)
	}
	page, err := runtime.ReadBoundaryGoal(ctx, seam.GoalReadQuery{UnfinishedOnly: true, PrincipalID: endpoint.PrincipalID, StandingAgentID: coordinate.StandingAgentID,
		ConversationID: seam.OpaqueID(conversationID), ExcludeCompleted: true, Projection: seam.GoalReadCurrent, Limit: 50})
	if err != nil {
		return false, fmt.Errorf("read goals: %w", err)
	}
	var goal *seam.GoalView
	for i := range page.Goals {
		if page.Goals[i].State == seam.GoalStopped || page.Goals[i].State == seam.GoalCompleted {
			continue
		}
		if goal == nil || page.Goals[i].CreatedAt.After(goal.CreatedAt) {
			goal = &page.Goals[i]
		}
	}
	if goal == nil {
		return false, nil
	}
	progress := seam.GoalProgress{Source: "codex_native"}
	next := make([]seam.GoalStep, len(steps))
	done := 0
	for i, step := range steps {
		next[i] = seam.GoalStep{Text: step.Text, Status: seam.GoalStepStatus(step.Status)}
		if step.Status == "done" {
			done++
		}
	}
	mode := "step_updates"
	if sameStepTexts(goal.Spec.Steps, next) {
		for i := range next {
			if goal.Spec.Steps[i].Status != next[i].Status {
				progress.StepUpdates = append(progress.StepUpdates, seam.GoalStepUpdate{Step: i + 1, Status: next[i].Status})
			}
		}
		if len(progress.StepUpdates) == 0 {
			log.Debug("codex plan update changes nothing on the goal", "goal_id", goal.GoalID, "conversation_id", conversationID)
			return true, nil
		}
	} else {
		mode, progress.Steps = "steps_replaced", next
		if progress.Steps == nil {
			progress.Steps = []seam.GoalStep{}
		}
	}
	progress.Summary = fmt.Sprintf("Codex plan update: %d of %d steps done.", done, len(next))
	command := seam.GoalCommand{SchemaVersion: seam.SchemaGoalsApply, CommandID: seam.NewOpaqueID(), Action: seam.GoalProgressAction,
		GoalID: goal.GoalID, GoalRevision: goal.Revision, Progress: &progress}
	receipt, err := runtime.ApplyGoal(ctx, command, seam.GoalCommandContext{Actor: seam.GoalActorPrimaryAgent,
		PrincipalID: endpoint.PrincipalID, SourceConversationID: seam.OpaqueID(conversationID)})
	if err != nil && receipt.ReceiptID == "" {
		return false, err
	}
	log.Info("codex plan update applied to goal", "source", "codex_native", "goal_id", goal.GoalID, "receipt_id", receipt.ReceiptID,
		"revision", receipt.Revision, "mode", mode, "steps", len(next), "done", done, "conversation_id", conversationID)
	return true, nil
}

func sameStepTexts(a, b []seam.GoalStep) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Text != b[i].Text {
			return false
		}
	}
	return true
}
