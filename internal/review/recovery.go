package review

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (h *Host) inspectRecovery(ctx context.Context, endpoint seam.SurfaceEndpoint, query seam.ReviewQuery) (seam.ReviewReply, error) {
	proposal, err := h.Store.Read(ctx, endpoint, query.ProposalID)
	if err != nil {
		return seam.ReviewReply{}, err
	}
	if proposal.RunSet != nil {
		return h.inspectRunRecovery(ctx, proposal, false)
	}
	raw, err := h.latestReceipt(string(query.ProposalID), string(endpoint.PrincipalID), "approve")
	if err != nil {
		return seam.ReviewReply{}, err
	}
	var receipt LandingReceipt
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		return seam.ReviewReply{}, err
	}
	observation, err := ObserveLanding(ctx, proposal, receipt)
	view := project(proposal)
	return seam.ReviewReply{Proposal: &view, Recovery: &observation}, err
}

// latestReceipt is the receipt of the newest action of the given kinds on a
// proposal; principal "" accepts any operator.
func (s *Store) latestReceipt(proposalID, principal string, kinds ...string) (string, error) {
	var raw string
	err := s.book.with(func() error {
		a, e := s.book.latestAction(proposalID, principal, kinds...)
		if e == nil {
			raw = a.Receipt
		}
		return e
	})
	return raw, err
}

func (h *Host) reconcile(ctx context.Context, endpoint seam.SurfaceEndpoint, command seam.ReviewCommand) (seam.ReviewActionReceipt, error) {
	if command.CommandID == "" || command.ProposalID == "" || command.Revision < 1 || command.Digest == "" || command.Path != "" || command.Feedback != "" {
		return seam.ReviewActionReceipt{}, errors.New("review: invalid recovery command")
	}
	// One explicit recovery effect at a time in this host; the retained active
	// action check also rejects overlapping distinct command IDs.
	h.recoveryMu.Lock()
	defer h.recoveryMu.Unlock()
	raw, err := json.Marshal(command)
	if err != nil {
		return seam.ReviewActionReceipt{}, err
	}
	reply := seam.ReviewActionReceipt{CommandID: command.CommandID, ProposalID: command.ProposalID, Action: command.Action}
	var proposal Proposal
	var receipt LandingReceipt
	var replayed, runSet bool
	err = h.book.admit(func() error {
		var e error
		if reply, replayed, e = h.book.replayLocked(endpoint, command); replayed || e != nil {
			return e
		}
		row, e := h.book.proposal(string(command.ProposalID), string(endpoint.PrincipalID))
		if e != nil {
			return e
		}
		if proposal, e = h.book.wholeProposal(row); e != nil {
			return e
		}
		if runSet = proposal.RunSet != nil; runSet {
			return nil
		}
		if proposal.Revision != command.Revision || proposal.reviewDigest() != command.Digest || (proposal.State != "interrupted" && proposal.State != "failed") {
			return errors.New("review: recovery target changed or no longer needs recovery")
		}
		if h.book.countActions(string(command.ProposalID), "reconciling", "repairing_index") != 0 {
			return errors.New("review: another recovery action is still active")
		}
		last, e := h.book.latestAction(string(command.ProposalID), string(endpoint.PrincipalID), "approve")
		if e != nil {
			return e
		}
		if e = json.Unmarshal([]byte(last.Receipt), &receipt); e != nil {
			return e
		}
		reply.TaskID, reply.State = seam.NewOpaqueID(), "reconciling"
		if command.Action == "repair_index" {
			reply.State = "repairing_index"
		}
		_, e = h.book.addAction(actionRow{Task: string(reply.TaskID), Command: string(command.CommandID), Principal: string(endpoint.PrincipalID),
			ProposalID: string(command.ProposalID), Action: string(command.Action), Request: string(raw), State: string(reply.State)})
		return e
	})
	if replayed || err != nil {
		return reply, err
	}
	if runSet {
		return h.reconcileRunEffects(ctx, endpoint, command, proposal, false)
	}
	observation, effectErr := ObserveLanding(ctx, proposal, receipt)
	if effectErr == nil && command.Action == "repair_index" {
		observation, effectErr = RepairLandingIndex(ctx, proposal, receipt)
	}
	if effectErr == nil && observation.State == "merge_available" && command.Action == "reconcile" {
		originErr := h.book.with(func() error {
			_, e := h.book.proposal(string(proposal.ID), string(endpoint.PrincipalID))
			return e
		})
		if originErr != nil {
			effectErr = originErr
		} else {
			state, _, cause := settleWorktree(ctx, h.log, proposal, &receipt)
			if state != "completed" {
				effectErr = errors.New(cause)
			}
			if effectErr == nil {
				observation, effectErr = ObserveLanding(ctx, proposal, receipt)
			}
		}
	}
	next := "interrupted"
	reply.State = "reconciled"
	if effectErr != nil {
		reply.State, reply.Error = "interrupted", effectErr.Error()
	} else {
		switch observation.State {
		case "landed":
			next = "landed"
		case "not_applied":
			next = "proposed"
		default:
			reply.State, reply.Error = "interrupted", observation.Reason
		}
	}
	reply.Commit = receipt.Commit
	result, _ := json.Marshal(observation)
	err = h.book.with(func() error {
		a, e := h.book.actionByTask(string(reply.TaskID))
		if e != nil {
			return e
		}
		row, e := h.book.proposal(string(command.ProposalID), "")
		if e != nil {
			return e
		}
		if row.Proposal.Revision != command.Revision {
			return errors.New("review: proposal changed during landing recovery")
		}
		h.book.setAction(a, string(reply.State), string(result), reply.Error)
		h.book.move(row, next)
		return nil
	})
	h.log.InfoContext(ctx, "review landing reconciled", "module", "review", "task_id", reply.TaskID, "proposal_id", proposal.ID, "action", command.Action, "observation", observation.State, "state", next, "commit", receipt.Commit, "cause", reply.Error, "receipt_error", err)
	return reply, err
}
