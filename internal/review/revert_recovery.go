package review

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (h *Host) latestRevert(ctx context.Context, endpoint seam.SurfaceEndpoint, proposalID seam.OpaqueID) (RevertReceipt, error) {
	var receipt RevertReceipt
	raw, err := h.latestReceipt(string(proposalID), string(endpoint.PrincipalID), "revert")
	if err != nil {
		return receipt, err
	}
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		return receipt, err
	}
	return receipt, receipt.Snapshot.Verify()
}

func (h *Host) inspectRevert(ctx context.Context, endpoint seam.SurfaceEndpoint, query seam.ReviewQuery) (seam.ReviewReply, error) {
	proposal, err := h.Store.Read(ctx, endpoint, query.ProposalID)
	if err != nil {
		return seam.ReviewReply{}, err
	}
	if proposal.RunSet != nil {
		return h.inspectRunRecovery(ctx, proposal, true)
	}
	receipt, err := h.latestRevert(ctx, endpoint, query.ProposalID)
	if err != nil {
		return seam.ReviewReply{}, err
	}
	observation, err := ObserveRevert(ctx, proposal, receipt)
	view := project(proposal)
	return seam.ReviewReply{Proposal: &view, Recovery: &observation}, err
}

func (h *Host) reconcileRevert(ctx context.Context, endpoint seam.SurfaceEndpoint, command seam.ReviewCommand) (seam.ReviewActionReceipt, error) {
	reply := seam.ReviewActionReceipt{CommandID: command.CommandID, ProposalID: command.ProposalID, Action: command.Action}
	if command.CommandID == "" || command.ProposalID == "" || command.Revision < 1 || command.Digest == "" || command.Feedback != "" || command.Path != "" {
		return reply, errors.New("review: invalid revert recovery command")
	}
	h.recoveryMu.Lock()
	defer h.recoveryMu.Unlock()
	raw, err := json.Marshal(command)
	if err != nil {
		return reply, err
	}
	var proposal Proposal
	var receipt RevertReceipt
	var replayed bool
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
		if proposal.RunSet != nil {
			return nil
		}
		if proposal.State != "revert_interrupted" || proposal.Revision != command.Revision || proposal.reviewDigest() != command.Digest {
			return errors.New("review: revert recovery target changed")
		}
		if h.book.countActions(string(command.ProposalID), "repairing_revert") != 0 {
			return errors.New("review: a revert recovery is already active")
		}
		last, e := h.book.latestAction(string(command.ProposalID), "", "revert")
		if e != nil {
			return e
		}
		if e = json.Unmarshal([]byte(last.Receipt), &receipt); e != nil {
			return e
		}
		if e = receipt.Snapshot.Verify(); e != nil {
			return e
		}
		reply.TaskID, reply.State = seam.NewOpaqueID(), "repairing_revert"
		_, e = h.book.addAction(actionRow{Task: string(reply.TaskID), Command: string(command.CommandID), Principal: string(endpoint.PrincipalID),
			ProposalID: string(command.ProposalID), Action: string(command.Action), Request: string(raw), State: "repairing_revert"})
		return e
	})
	if replayed || err != nil {
		return reply, err
	}
	if proposal.RunSet != nil {
		return h.reconcileRunEffects(ctx, endpoint, command, proposal, true)
	}
	observation, effectErr := ObserveRevert(ctx, proposal, receipt)
	if effectErr == nil && command.Action == "repair_revert" {
		observation, effectErr = FinishRevert(ctx, proposal, receipt)
	}
	next := "revert_interrupted"
	reply.State, reply.Commit = "reconciled", receipt.Commit
	if effectErr != nil {
		reply.State, reply.Error = "interrupted", effectErr.Error()
	} else {
		switch observation.State {
		case "not_applied":
			next = "landed"
		case "reverted":
			next = "reverted"
		default:
			reply.State, reply.Error = "interrupted", observation.Reason
		}
	}
	observed, _ := json.Marshal(observation)
	err = h.book.with(func() error {
		a, e := h.book.actionByTask(string(reply.TaskID))
		if e != nil {
			return e
		}
		row, e := h.book.proposal(string(proposal.ID), "")
		if e != nil {
			return e
		}
		if row.Proposal.State != "revert_interrupted" || row.Proposal.Revision != command.Revision {
			return errors.New("review: proposal changed during revert recovery")
		}
		h.book.setAction(a, string(reply.State), string(observed), reply.Error)
		h.book.move(row, next)
		return nil
	})
	h.log.InfoContext(ctx, "review revert reconciled", "module", "review", "proposal_id", proposal.ID, "task_id", reply.TaskID, "state", next, "observation", observation.State, "commit", receipt.Commit, "cause", reply.Error, "receipt_error", err)
	return reply, err
}
