package dag

import (
	"context"
	"reflect"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// holdSnapshot projects one hold of run r onto the wire snapshot.
func (s *Store) holdSnapshot(r *runDoc, h *holdDoc) seam.DAGHoldSnapshot {
	snap := seam.DAGHoldSnapshot{HoldID: h.ID, Sequence: h.Sequence, Generation: h.Generation, RunID: r.RunID, TaskID: h.TaskID, AttemptID: h.AttemptID,
		WorkOriginID: h.OriginID, OperationID: seam.OpaqueID(h.Operation), ToolCallID: h.ToolCallID, Child: h.Child, State: h.State,
		Question: h.Question, Evidence: h.Evidence, Proposal: h.Proposal, CreatedAt: parseTime(h.CreatedAt), UpdatedAt: parseTime(h.UpdatedAt)}
	if h.Proposal != nil {
		proposal := *h.Proposal
		snap.Proposal = &proposal
	}
	task := r.task(h.TaskID)
	var attemptState string
	var current seam.OpaqueID
	cancelling := r.StopRequested
	if task != nil {
		snap.Order = task.Spec.Instructions
		current = task.Current
		if a := r.currentAttempt(task); a != nil {
			attemptState = a.State
			cancelling = cancelling || a.CancelRequested
		}
	}
	if h.Ruling != nil {
		rl := &seam.DAGHoldRuling{RulingID: h.Ruling.ID, ReceiptID: h.Ruling.ReceiptID, CommandID: h.Ruling.CommandID, Action: seam.DAGHoldAction(h.Ruling.Action),
			Reply: h.Ruling.Reply, ProposalID: h.Ruling.ProposalID, CreatedAt: parseTime(h.Ruling.CreatedAt)}
		if h.Ruling.ReceivedAt != "" {
			v := parseTime(h.Ruling.ReceivedAt)
			rl.ReceivedAt = &v
		}
		snap.Ruling = rl
	}
	// An attempt already cancelling (its own cancel or the run's Stop) takes no
	// ruling: RuleHold refuses every action on it, so none is offered.
	live := snap.AttemptID == current && !terminalAttempt(attemptState) && !cancelling
	snap.CanCancel = (h.State == holdOpen || h.State == holdRuled) && live
	return snap
}

// Worker liveness is an external, ephemeral observation. Sample it without the
// registry lock, then ensure the durable hold and attempt did not change while
// the callback ran before exposing controls derived from the observation.
func (s *Store) qualifyHoldSnapshots(rows []seam.DAGHoldSnapshot) error {
	if len(rows) == 0 {
		return nil
	}
	available := make([]bool, len(rows))
	for i := range rows {
		available[i] = workerWaiting(s, rows[i].OperationID, rows[i].ToolCallID)
	}
	err := s.readAll(func(all []*runDoc) error {
		for _, expected := range rows {
			matches := 0
			for _, run := range all {
				if run.RunID != expected.RunID {
					continue
				}
				if hold := run.hold(expected.HoldID); hold != nil {
					matches++
					if !reflect.DeepEqual(s.holdSnapshot(run, hold), expected) {
						return conflict("hold_changed", "The worker hold changed while availability was checked. Refresh it.")
					}
				}
			}
			if matches != 1 {
				return conflict("hold_changed", "The worker hold changed while availability was checked. Refresh it.")
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := range rows {
		row := &rows[i]
		row.WorkerAvailable = available[i]
		// A worker whose turn ended gets the answer in its next turn (NextTaskTurn).
		row.CanReply = row.State == holdOpen && row.CanCancel
		row.CanApprove = row.CanReply && row.Proposal != nil
		if !row.WorkerAvailable && (row.State == holdOpen || row.State == holdRuled) {
			row.UnavailableReason = "worker_not_available"
		}
		if row.Proposal != nil && !row.CanApprove {
			row.ApprovalUnavailableReason = "worker_not_available"
		}
	}
	return nil
}

// holdPage lists holds of a principal in ascending sequence. It is called
// under the registry mutex from a readAll callback.
func (s *Store) holdPage(all []*runDoc, principal string, runID seam.OpaqueID, after int64, limit int, settled bool) ([]seam.DAGHoldSnapshot, bool, int64) {
	var rows []seam.DAGHoldSnapshot
	for _, r := range all {
		if runID != "" && r.RunID != runID {
			continue
		}
		// A stopped run asks nothing of the operator: its open holds end with
		// the run's cancel, so they are not listed as waiting on a ruling.
		if !settled && r.StopRequested {
			continue
		}
		for _, h := range r.Holds {
			if h.Sequence <= after || (!settled && h.State != holdOpen && h.State != holdRuled && h.State != holdCancel) {
				continue
			}
			rows = append(rows, s.holdSnapshot(r, h))
		}
	}
	sortHolds(rows)
	out := []seam.DAGHoldSnapshot{}
	var next int64
	for _, h := range rows {
		if len(out) == limit {
			return out, true, next
		}
		out = append(out, h)
		next = h.Sequence
	}
	return out, false, next
}

func sortHolds(rows []seam.DAGHoldSnapshot) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && rows[j].Sequence < rows[j-1].Sequence; j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

// readHold returns one hold by id from whichever run owns it.
func (s *Store) readHold(id seam.OpaqueID) (seam.DAGHoldSnapshot, error) {
	var out seam.DAGHoldSnapshot
	found := false
	err := s.readAll(func(all []*runDoc) error {
		for _, r := range all {
			if h := r.hold(id); h != nil {
				out, found = s.holdSnapshot(r, h), true
			}
		}
		return nil
	})
	if err == nil && !found {
		err = invalid("hold_missing", "The worker hold is unavailable.")
	}
	if err == nil {
		rows := []seam.DAGHoldSnapshot{out}
		if err = s.qualifyHoldSnapshots(rows); err == nil {
			out = rows[0]
		}
	}
	return out, err
}

func (s *Store) ReadWorkerHold(_ context.Context, id seam.DAGWorkerIdentity, holdID seam.OpaqueID) (seam.DAGHoldSnapshot, error) {
	if !validHoldID(holdID) || id.OperationID == "" || id.ToolCallID == "" {
		return seam.DAGHoldSnapshot{}, invalid("hold_identity", "The worker hold identity is incomplete.")
	}
	matched := false
	if err := s.readAll(func(all []*runDoc) error {
		for _, r := range all {
			if h := r.hold(holdID); h != nil {
				if matched || !holdActorMatches(r, h, id) {
					return invalid("hold_worker_identity", "The worker hold does not belong to this exact worker.")
				}
				matched = true
			}
		}
		return nil
	}); err != nil {
		return seam.DAGHoldSnapshot{}, err
	}
	if !matched {
		return seam.DAGHoldSnapshot{}, invalid("hold_worker_identity", "The worker hold does not belong to this exact worker.")
	}
	snap, err := s.readHold(holdID)
	if err != nil {
		return seam.DAGHoldSnapshot{}, err
	}
	if err = s.read(snap.RunID, func(r *runDoc) error {
		h := r.hold(holdID)
		if h == nil || !holdActorMatches(r, h, id) || !reflect.DeepEqual(s.holdSnapshot(r, h), undecoratedHold(snap)) {
			return invalid("hold_worker_identity", "The worker hold does not belong to this exact worker.")
		}
		return nil
	}); err != nil {
		return seam.DAGHoldSnapshot{}, err
	}
	return snap, nil
}

func undecoratedHold(snap seam.DAGHoldSnapshot) seam.DAGHoldSnapshot {
	snap.WorkerAvailable, snap.CanReply, snap.CanApprove = false, false, false
	snap.UnavailableReason, snap.ApprovalUnavailableReason = "", ""
	return snap
}

// Match every immutable actor field retained by this hold. Invocation identity
// is not retained in holdDoc and must not be inferred from these fields.
func holdActorMatches(r *runDoc, h *holdDoc, id seam.DAGWorkerIdentity) bool {
	if id.Origin.Kind != "work" || id.Origin.Work == nil || id.Origin.Work.InvocationID == "" || id.ConfigRevision.IsZero() {
		return false
	}
	w := id.Origin.Work
	revision, err := strconv.ParseUint(id.ConfigRevision.String(), 10, 64)
	if err != nil || h.Config == 0 || revision != h.Config {
		return false
	}
	producer := seam.WorkProducerIdentity{Kind: producerKind, ResourceID: r.RunID, PrincipalID: seam.OpaqueID(r.Principal), StandingAgentID: r.Parent.StandingAgentID, ConversationID: r.Parent.ConversationID}
	return h.Operation == string(id.OperationID) && h.ToolCallID == id.ToolCallID && h.Standing == string(id.StandingAgentID) && h.OriginID == w.WorkOriginID && w.Producer == producer
}
