package goalruntime

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/statewatch"
)

// HoldGoalChildConversation reports whether automatic work queued in a goal's
// child conversation waits for that goal (goals/child_conversation.go).
func (r *Runtime) HoldGoalChildConversation(ctx context.Context, conversation seam.OpaqueID) (seam.OpaqueID, seam.GoalState, bool, error) {
	if r == nil || r.store == nil {
		return "", "", false, nil
	}
	if err := r.recoverChildConversation(ctx, conversation); err != nil {
		return "", "", true, err
	}
	return r.store.GoalChildConversationHold(ctx, conversation)
}

func (r *Runtime) recoverChildConversation(ctx context.Context, conversation seam.OpaqueID) error {
	reader, ok := r.childAttributionReader.(interface {
		ReadGoalChildAdmissions(context.Context, seam.OpaqueID) ([]seam.ChildAdmission, []seam.OpaqueID, error)
	})
	if !ok {
		return nil
	}
	admissions, chain, err := reader.ReadGoalChildAdmissions(ctx, conversation)
	if err != nil {
		return err
	}
	for _, admission := range admissions {
		found, err := r.store.RecoverGoalChildConversation(conversation, admission)
		if err != nil {
			return err
		}
		if found || admission.Upstream == nil {
			continue
		}
		if err := r.recoverDAGChild(ctx, conversation, admission); err != nil {
			return err
		}
	}
	if err := r.store.ChildRecoveryError(chain); err != nil {
		return err
	}
	if len(chain) > 1 {
		return r.store.RecoverGoalChildPredecessors(conversation, chain[1:])
	}
	return nil
}

func (r *Runtime) recoverDAGChild(ctx context.Context, conversation seam.OpaqueID, admission seam.ChildAdmission) error {
	reader, ok := r.dagRunReader.(interface {
		ReadRetainedGoalChild(context.Context, seam.ChildAdmission) (seam.DAGGoalSource, bool, error)
	})
	if !ok {
		return nil
	}
	if _, checked := r.nonGoalDAGChildren.Load(admission.ReceiptID); checked {
		return nil
	}
	source, settled, err := reader.ReadRetainedGoalChild(ctx, admission)
	if err != nil {
		return err
	}
	if source.RunGoalID != "" {
		return r.store.RecoverDAGChildConversation(ctx, conversation, source, settled)
	}
	if source.RunID != "" { // A missing or unlaunched attempt can appear later.
		r.nonGoalDAGChildren.Store(admission.ReceiptID, true)
	}
	return nil
}

// SubscribeGoalWrites wakes after goal file writes and when an in-flight Stop
// clears. Either event can change whether a goal holds automatic child input.
func (r *Runtime) SubscribeGoalWrites() *statewatch.Signal {
	if r == nil || r.store == nil {
		return statewatch.NewSignal()
	}
	return r.store.Subscribe()
}
