package dag

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	holdOpen      = "open"
	holdRuled     = "ruled"
	holdReleased  = "released"
	holdCancel    = "cancel_requested"
	holdWithdrawn = "withdrawn" // a steer closed it unanswered
)

func validateHoldRequest(r seam.DAGHoldRequest) error {
	if !validHoldText(r.Question, 4096, true) || !validHoldText(r.Evidence, 8192, false) {
		return invalid("hold_request_bounds", "The operator question or evidence is invalid.")
	}
	if r.Proposal != nil {
		if r.Proposal.ProposalID != "" || !validHoldText(r.Proposal.Summary, 512, true) || !validHoldText(r.Proposal.Resolution, 8192, true) {
			return invalid("hold_proposal_bounds", "The operator proposal is invalid.")
		}
	}
	return nil
}
func validHoldText(v string, max int, required bool) bool {
	return (!required || strings.TrimSpace(v) != "") && utf8.ValidString(v) && len([]byte(v)) <= max
}
func validHoldID(v seam.OpaqueID) bool {
	return v != "" && utf8.ValidString(string(v)) && len(string(v)) <= 512
}

func workerWaiting(s *Store, op seam.OpaqueID, call string) bool {
	return s != nil && s.workerWaiting != nil && s.workerWaiting(op, call)
}

func terminalAttempt(s string) bool {
	return s == "completed" || s == "failed" || s == "cancelled" || s == "interrupted"
}

// BeginHold records a worker's question to the operator. A repeat of the same
// parked call returns the hold it already opened.
func (s *Store) BeginHold(ctx context.Context, id seam.DAGWorkerIdentity, request seam.DAGHoldRequest) (seam.DAGHoldSnapshot, error) {
	if err := validateHoldRequest(request); err != nil {
		return seam.DAGHoldSnapshot{}, err
	}
	if id.ToolCallID == "" {
		return seam.DAGHoldSnapshot{}, invalid("worker_identity", "The parked worker identity is incomplete.")
	}
	if existing, found, err := s.holdForCall(id); err != nil || found {
		if err != nil {
			return existing, err
		}
		return s.ReadWorkerHold(ctx, id, existing.HoldID)
	}
	if !workerWaiting(s, id.OperationID, id.ToolCallID) {
		return seam.DAGHoldSnapshot{}, held("worker_not_waiting", "The operator wait is not active for this call.")
	}
	target, err := s.qualifyWorkerTarget(ctx, id)
	if err != nil {
		return seam.DAGHoldSnapshot{}, err
	}
	if request.Proposal != nil {
		proposal := *request.Proposal
		proposal.ProposalID = seam.NewOpaqueID()
		request.Proposal = &proposal
	}
	holdID := seam.NewOpaqueID()
	err = s.mutate(target.RunID, func(r *runDoc) error {
		for _, h := range r.Holds {
			if h.Operation == string(id.OperationID) && h.ToolCallID == id.ToolCallID {
				holdID = h.ID
				return errNoChange
			}
		}
		sequence, err := s.nextSequence()
		if err != nil {
			return err
		}
		created := now()
		r.Holds = append(r.Holds, &holdDoc{ID: holdID, Sequence: sequence, TaskID: target.TaskID, AttemptID: target.AttemptID,
			OriginID: target.WorkOriginID, Operation: string(target.OperationID), ToolCallID: id.ToolCallID, Standing: string(target.StandingAgentID),
			Config: target.ConfigRevision, Child: target.Child, Question: request.Question, Evidence: request.Evidence, Proposal: request.Proposal,
			State: holdOpen, Generation: 1, CreatedAt: created, UpdatedAt: created})
		r.touch()
		r.appendLog("worker_hold_open", string(target.TaskID), string(target.AttemptID), "operator_wait", "")
		r.HoldWakes = append(r.HoldWakes, holdWake{
			Meta:     seam.InboxDAGHold{RunID: r.RunID, TaskID: target.TaskID, AttemptID: target.AttemptID, HoldID: holdID, Kind: seam.DAGNoticeHold, Generation: 1, OwnerID: r.Parent.StandingAgentID},
			Question: request.Question, Evidence: request.Evidence, Proposal: request.Proposal,
		})
		return nil
	})
	if err != nil {
		return seam.DAGHoldSnapshot{}, err
	}
	s.log.Info("worker hold opened", "module", "dag", "run_id", target.RunID, "task_id", target.TaskID, "attempt_id", target.AttemptID, "hold_id", holdID)
	return s.readHold(target.RunID, holdID)
}

// holdForCall finds the hold a parked call already opened.
func (s *Store) holdForCall(id seam.DAGWorkerIdentity) (seam.DAGHoldSnapshot, bool, error) {
	if id.Origin.Work == nil || id.Origin.Work.Producer.ResourceID == "" {
		return seam.DAGHoldSnapshot{}, false, nil
	}
	run, _, err := s.exactRun(id.Origin.Work.Producer.ResourceID)
	if err != nil {
		return seam.DAGHoldSnapshot{}, false, err
	}
	for _, h := range run.Holds {
		if h.Operation == string(id.OperationID) && h.ToolCallID == id.ToolCallID {
			snap, err := s.readHold(run.RunID, h.ID)
			return snap, true, err
		}
	}
	return seam.DAGHoldSnapshot{}, false, nil
}
