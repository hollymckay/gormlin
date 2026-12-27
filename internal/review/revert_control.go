package review

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (h *Host) admitRevert(ctx context.Context, endpoint seam.SurfaceEndpoint, command seam.ReviewCommand) (seam.ReviewActionReceipt, error) {
	reply := seam.ReviewActionReceipt{CommandID: command.CommandID, ProposalID: command.ProposalID, Action: command.Action}
	if command.CommandID == "" || command.ProposalID == "" || command.Revision < 1 || command.Digest == "" || command.Feedback != "" || command.Path != "" {
		return reply, errors.New("review: invalid revert command")
	}
	raw, err := json.Marshal(command)
	if err != nil {
		return reply, err
	}
	var proposal Proposal
	var landed LandingReceipt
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
		if proposal.Worktree != nil {
			return errors.New("review: a worktree changeset landed as a merge commit on the base branch; revert that merge with git")
		}
		if proposal.RunSet != nil {
			return nil
		}
		if proposal.State != "landed" || proposal.Revision != command.Revision || proposal.reviewDigest() != command.Digest {
			return errors.New("review: revert requires the exact current landed proposal")
		}
		last, e := h.book.latestAction(string(command.ProposalID), "", "approve")
		if e != nil {
			return e
		}
		return json.Unmarshal([]byte(last.Receipt), &landed)
	})
	if replayed || err != nil {
		return reply, err
	}
	if proposal.RunSet != nil {
		return h.admitRunRevert(ctx, endpoint, command, proposal)
	}
	inverse, err := CaptureInverse(ctx, proposal, landed)
	if err != nil {
		return reply, err
	}
	receipt := RevertReceipt{Snapshot: inverse, OriginalCommit: landed.Commit, LandingReceipt: LandingReceipt{Ref: landed.Ref}}
	receiptRaw, err := json.Marshal(receipt)
	if err != nil {
		return reply, err
	}
	err = h.book.admit(func() error {
		var e error
		// Recheck replay after the filesystem read: two identical callers may have
		// reached capture, but only one command may become queued work.
		if reply, replayed, e = h.book.replayLocked(endpoint, command); replayed || e != nil {
			return e
		}
		row, e := h.book.proposal(string(command.ProposalID), string(endpoint.PrincipalID))
		if e != nil {
			return e
		}
		if row.Proposal.State != "landed" || row.Proposal.Revision != command.Revision {
			return errors.New("review: landed proposal changed during inverse capture")
		}
		reply.TaskID, reply.State = seam.NewOpaqueID(), "queued"
		if _, e = h.book.addAction(actionRow{Task: string(reply.TaskID), Command: string(command.CommandID), Principal: string(endpoint.PrincipalID),
			ProposalID: string(command.ProposalID), Action: "revert", Request: string(raw), State: "queued", Receipt: string(receiptRaw)}); e != nil {
			return e
		}
		h.book.move(row, "revert_queued")
		return nil
	})
	if err == nil && !replayed {
		h.log.InfoContext(ctx, "review revert admitted", "module", "review", "proposal_id", proposal.ID, "task_id", reply.TaskID, "original_commit", landed.Commit, "inverse_base", inverse.BaseCommit, "inverse_digest", inverse.Digest)
		h.notify()
	}
	return reply, err
}
