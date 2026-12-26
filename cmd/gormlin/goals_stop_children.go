package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/goalruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func goalChildStopper(lifetime context.Context, store *conversation.Store, messages goalruntime.Canceler, runtime *goalruntime.Runtime) func(context.Context, seam.OpaqueID, []seam.GoalChildOriginReference) error {
	if runtime != nil {
		runtime.SetStopEffectsContextFactory(goalStopEffectsContextFactory(lifetime))
	}
	return func(ctx context.Context, goal seam.OpaqueID, children []seam.GoalChildOriginReference) error {
		var failures error
		for _, child := range children {
			if child.State != "outstanding" {
				continue
			}
			origin, parent := child.WorkOriginID, child.ParentOperationID
			if origin == "" || parent == "" {
				failures = errors.Join(failures, fmt.Errorf("goal child origin lacks exact retained parent operation: %s", origin))
				continue
			}
			key, _ := json.Marshal([]string{"goal-child-stop-v1", string(goal), string(origin)})
			sum := sha256.Sum256(key)
			stopped, stopErr := store.StopGoalChild(ctx, lifetime, parent, origin, seam.OpaqueID(hex.EncodeToString(sum[:])))
			if stopErr != nil {
				failures = errors.Join(failures, stopErr, recordGoalChildStopUncertainty(ctx, runtime, goal, origin, stopErr))
				continue
			}
			switch stopped.Disposition {
			case "stop_requested":
				// Admission owns the accepted stop request and will report its outcome.
				continue
			case "stopped", "interrupted":
				state := "canceled"
				if stopped.Disposition == "interrupted" {
					state = "interrupted"
				}
				if runtime == nil {
					failures = errors.Join(failures, fmt.Errorf("goal child %s has no outcome observer", origin))
					continue
				}
				failures = errors.Join(failures, runtime.RecordGoalChildOriginOutcome(ctx, goal, origin, state, time.Now().UTC()))
			case "already_finished":
				// Nothing is running for this origin; nothing to stop.
			case conversation.GoalChildStopsWithRun:
				// endOutstandingWork stops the goal's runs right after its children.
			case "cancel_requested":
				// The operation to cancel must be the invocation's latest one.
				if stopped.Invocation == nil || stopped.WorkStop == nil || stopped.WorkStop.LatestOperationID != stopped.Invocation.Accepted.OperationID || stopped.WorkStop.InvocationSequence != stopped.Invocation.Sequence {
					failures = errors.Join(failures, fmt.Errorf("goal child %s has no matching latest-operation stop receipt", origin))
					continue
				}
				failures = errors.Join(failures, cancelGoalChild(ctx, goal, stopped.Invocation.Accepted.OperationID, messages, runtime))
			default:
				failures = errors.Join(failures, fmt.Errorf("goal child %s stop returned %q", origin, stopped.Disposition))
			}
		}
		return failures
	}
}

func recordGoalChildStopUncertainty(ctx context.Context, runtime *goalruntime.Runtime, goal, origin seam.OpaqueID, stopErr error) error {
	var unsettled *seam.WorkAdmissionUnsettledError
	if !errors.As(stopErr, &unsettled) || unsettled.OperationID == "" {
		return nil
	}
	if runtime == nil {
		return fmt.Errorf("goal child %s has no cancellation observer for its unsettled operation", origin)
	}
	return runtime.RecordGoalCancellation(ctx, seam.GoalCancellationObservation{
		GoalID: goal, OperationID: unsettled.OperationID, State: "dispatch_pending",
		Cause: "A child was still being started when Stop arrived; it may still start. Check the child jobs and stop it there if it did.", ObservedAt: time.Now().UTC(),
	})
}

func cancelGoalChild(ctx context.Context, goal, op seam.OpaqueID, messages goalruntime.Canceler, runtime *goalruntime.Runtime) error {
	if op == "" {
		return fmt.Errorf("goal child has no accepted operation identity")
	}
	if messages == nil {
		return fmt.Errorf("goal child cancellation authority is unavailable")
	}
	outcome, cancelErr := messages.Cancel(seam.WithCancelActor(ctx, "goal:"+string(goal), "goal.stop"), op)
	obs := seam.GoalCancellationObservation{GoalID: goal, OperationID: op, State: string(outcome), ObservedAt: time.Now().UTC()}
	if cancelErr != nil {
		obs.State = "dispatch_pending"
		obs.Cause = cancelErr.Error()
	} else if outcome == seam.CancelNotFound {
		obs.State = "dispatch_pending"
		slog.Warn("goal conversation child stop handling incomplete", "module", "goals", "receipt", true,
			"goal_id", goal, "operation_id", op, "cause", "message_cancel_not_found", "outcome", "dispatch_pending",
			"effect", "cancellation outcome remains pending")
	}
	if runtime == nil {
		return errors.Join(cancelErr, fmt.Errorf("goal child cancellation observer is unavailable"))
	}
	return errors.Join(cancelErr, runtime.RecordGoalCancellation(ctx, obs))
}
