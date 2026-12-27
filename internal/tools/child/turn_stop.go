package child

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/message"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// registerTurnChildStopper ties the admitted subagent to the turn that spawned
// it. The turn's stop leaves the subagent running; the stopper runs only when
// the subagent was admitted after that stop began, and the observer reads its
// saved state for the stopped turn's closing line.
func registerTurnChildStopper(cfg Config, execution tools.ExecutionContext, admission seam.ChildAdmission) error {
	parent, origin := execution.OperationID, admission.WorkOriginID
	return cfg.Messages.RegisterTurnChildStopper(parent, origin,
		func(ctx context.Context, cause message.CancellationCause) (message.ChildStopDisposition, error) {
			return stopTurnChild(ctx, cfg, parent, origin, cause)
		},
		func(ctx context.Context) (bool, error) {
			return observeTurnChildFinished(ctx, cfg, parent, origin)
		})
}

// observeTurnChildFinished reads one subagent's saved execution without
// changing it. A subagent whose admission is still settling is running.
func observeTurnChildFinished(ctx context.Context, cfg Config, parentOperationID, originID seam.OpaqueID) (bool, error) {
	if ctx == nil || cfg.Store == nil || cfg.Lifetime == nil {
		return false, errors.New("child state authority unavailable")
	}
	producer, _, err := cfg.Store.OpenChildMessageProducer(ctx, cfg.Lifetime, parentOperationID, originID)
	if err != nil {
		return false, err
	}
	snapshot, err := cfg.Store.ReadWorkExecution(ctx, producer, originID)
	if err != nil {
		var pending *seam.WorkAdmissionUnsettledError
		if errors.As(err, &pending) {
			return false, nil
		}
		return false, err
	}
	return childWorkFinished(snapshot), nil
}

// childWorkFinished classifies a saved execution the way the stop path does:
// a terminal latest invocation, a stop before admission, or a refused
// admission has finished; queued, running and continuing work has not.
func childWorkFinished(snapshot seam.WorkExecutionSnapshot) bool {
	if snapshot.RolloverPending {
		return false
	}
	if inv := snapshot.Invocation; inv != nil {
		if snapshot.RolloverCommandID != "" && snapshot.CurrentTarget.ConversationID != inv.Command.Target.ConversationID {
			return false
		}
		return inv.Result != nil
	}
	return snapshot.Stop != nil || snapshot.Decision != nil
}

func stopTurnChild(ctx context.Context, cfg Config, parentOperationID, originID seam.OpaqueID, cause message.CancellationCause) (message.ChildStopDisposition, error) {
	if ctx == nil || cfg.Store == nil || cfg.Messages == nil || cfg.Lifetime == nil {
		return "", errors.New("child stop authority unavailable")
	}
	producer, _, err := cfg.Store.OpenChildMessageProducer(ctx, cfg.Lifetime, parentOperationID, originID)
	if err != nil {
		return "", err
	}
	return stopTurnChildByOrigin(ctx, cfg, producer, parentOperationID, originID, cause)
}

func stopTurnChildByOrigin(ctx context.Context, cfg Config, producer *conversation.WorkProducer, parentOperationID, originID seam.OpaqueID, cause message.CancellationCause) (message.ChildStopDisposition, error) {
	key, _ := json.Marshal([]string{"gormlin.parent-turn-child-stop.v1", string(parentOperationID), string(originID)})
	sum := sha256.Sum256(key)
	stopped, err := cfg.Store.StopChildWorkForOrigin(ctx, producer, seam.OpaqueID(hex.EncodeToString(sum[:])), originID, seam.WorkStopCause(cause))
	if err != nil {
		return "", err
	}
	return observeTurnChildStop(ctx, cfg, stopped, cause)
}

func observeTurnChildStop(ctx context.Context, cfg Config, stopped seam.WorkerRosterStopReply, cause message.CancellationCause) (message.ChildStopDisposition, error) {
	switch stopped.Disposition {
	case "stop_requested":
		return message.ChildStopCancelRequested, nil
	case "stopped":
		return message.ChildStopStopped, nil
	case "already_finished":
		return message.ChildStopAlreadyTerminal, nil
	case "cancel_requested":
		return cancelTurnChildInvocation(ctx, cfg, stopped.Invocation.Accepted.OperationID, cause)
	default:
		return "", errors.New("child stop returned an unrecognized disposition")
	}
}

func cancelTurnChildInvocation(ctx context.Context, cfg Config, operationID seam.OpaqueID, cause message.CancellationCause) (message.ChildStopDisposition, error) {
	outcome, err := cfg.Messages.CancelWithCause(ctx, operationID, cause)
	if err != nil {
		return "", err
	}
	switch outcome {
	case seam.CancelledBeforeStart:
		return message.ChildStopStopped, nil
	case seam.CancelEffectUnobserved:
		return message.ChildStopCancelRequested, nil
	case seam.CompletedBeforeCancel:
		return message.ChildStopAlreadyTerminal, nil
	case seam.CancelNotFound:
		return "", errors.New("child cancellation was not confirmed; the exact operation was not found")
	default:
		return "", errors.New("child cancellation returned an unrecognized outcome")
	}
}
