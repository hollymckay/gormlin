package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A possible transcript write keeps the original decision and producer until
// its exact deterministic entry has been verified and synced.
type pendingWorkDecision struct {
	producer  seam.WorkProducerIdentity
	decision  seam.WorkAdmissionDecision
	claimKind string
	active    bool
}

const maxPendingWorkDecisions = 64

func (w *WorkDispatch) reconcilePendingDecision(ctx context.Context) (*seam.Accepted, error) {
	requested, err := json.Marshal(w.command)
	if err != nil {
		return nil, err
	}
	work.mu.Lock()
	pending := work.pendingDecisions[w.command.CommandID]
	if pending == nil {
		work.mu.Unlock()
		return nil, nil
	}
	retained, marshalErr := json.Marshal(pending.decision.Command)
	if marshalErr != nil || pending.producer != w.producer.identity || string(retained) != string(requested) {
		work.mu.Unlock()
		return nil, admissionConflict("work_decision_replay_changed", "The pending work decision belongs to another request or producer.")
	}
	if pending.active {
		work.mu.Unlock()
		return nil, journalError(seam.CodeRouteUnavailable, "work_decision_pending", "The original work decision is still settling.")
	}
	pending.active = true
	work.mu.Unlock()
	defer func() {
		work.mu.Lock()
		if work.pendingDecisions[w.command.CommandID] == pending {
			pending.active = false
		}
		work.mu.Unlock()
	}()
	claim, err := resumeOwnedCommand(pending.claimKind, w.command.CommandID, workCommandReservationIdentity(w.command, w.producer.identity), pending.decision.Observation.OperationID)
	if err != nil {
		return nil, typedAdmissionError(err, seam.CodeRouteUnavailable, seam.PhaseRouting, "work_decision_pending", "Gormlin could not confirm the saved decision for this work.")
	}
	completed := false
	defer func() { claim.Finish(completed) }()
	if err = w.persistWorkDecision(ctx, pending.decision); err != nil {
		return nil, typedAdmissionError(err, seam.CodeRouteUnavailable, seam.PhaseRouting, "work_decision_pending", "The original work decision could not be verified.")
	}
	work.mu.Lock()
	if work.pendingDecisions[w.command.CommandID] != pending {
		work.mu.Unlock()
		return nil, journalError(seam.CodeRouteUnavailable, "work_decision_owner_changed", "The original work decision owner changed.")
	}
	d := pending.decision
	work.decisions[workDecisionKey{d.WorkOriginID, d.Command.CommandID}] = d
	work.decided[d.Command.CommandID] = d.WorkOriginID
	delete(work.pendingDecisions, d.Command.CommandID)
	work.mu.Unlock()
	signalWork(WorkChangeDecision)
	claim.markCommitted()
	completed = true
	// This call, not the one that left it pending, put the decision in the
	// transcript; its caller's event says so instead of "no effect".
	seam.NoteWorkDecisionSaved(ctx, d)
	return &d.Observation, nil
}

// persistWorkDecision appends the decision to its active conversation under
// that conversation's lifecycle lease. It never reopens an archived one.
func (w *WorkDispatch) persistWorkDecision(ctx context.Context, decision seam.WorkAdmissionDecision) error {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	files, err := w.store.archiveFiles()
	if err != nil {
		return err
	}
	lease, err := w.store.homes.ConversationLifecycle().Acquire(ctx, string(w.command.Target.ConversationID))
	if err != nil {
		return err
	}
	defer lease.Release()
	active, _, err := files.path(string(w.command.Target.ConversationID))
	if err != nil {
		return err
	}
	if _, err := os.Stat(active); err != nil {
		return fmt.Errorf("the work conversation is not active: %w", err)
	}
	return files.appendWorkDecision(ctx, string(w.command.Target.ConversationID), w.producer.identity, decision)
}
