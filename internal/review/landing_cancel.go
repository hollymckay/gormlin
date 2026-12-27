package review

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// cancelLanding stops an approved change's landing at the one point where the
// repository is still as it was before the landing: before the landing records
// its commit and moves the branch ref (landWithCheckAttributed's record step).
// Up to that step the landing has only written unreferenced Git objects and
// temporary files it removes; no ref, index or working file has changed. A
// landing still queued, or running but not yet recorded, is asked to stop; it
// is reported cancelled only after the repository is read back at the approved
// base with its working and index preimages intact. A recorded landing is
// already being applied and the request is refused; the landing reports its
// own outcome. A whole-run landing is refused: its approval does not keep the
// review state it moved from, so a stop could not return the change exactly.
func (h *Host) cancelLanding(ctx context.Context, endpoint seam.SurfaceEndpoint, command seam.ReviewCommand) (seam.ReviewActionReceipt, error) {
	reply := seam.ReviewActionReceipt{CommandID: command.CommandID, ProposalID: command.ProposalID, Action: command.Action}
	if command.CommandID == "" || command.ProposalID == "" || command.Digest == "" || command.Feedback != "" || command.Path != "" || command.LocationID != "" || command.Reason != "" {
		return reply, errors.New("review: invalid cancel command")
	}
	var proposal Proposal
	var task, stage, refusal string
	err := h.book.admit(func() error {
		row, e := h.book.proposal(string(command.ProposalID), string(endpoint.PrincipalID))
		if e != nil {
			return e
		}
		proposal = row.Proposal
		landing, e := h.book.latestAction(string(proposal.ID), "", "approve")
		switch {
		case errors.Is(e, errNotFound):
			refusal = "This change has no landing to stop."
			return nil
		case e != nil:
			return e
		}
		task, stage = landing.Task, landing.State
		switch {
		case proposal.reviewDigest() != command.Digest:
			refusal = "This is not the change whose landing is running."
		case proposal.RunSet != nil && (stage == "queued" || stage == "running"):
			refusal = "A whole-run landing cannot be stopped. Its outcome is reported when it finishes."
		case stage == "queued" || stage == "running":
			if stage == "queued" { // settled below, against the reviewed content
				if proposal, e = h.book.wholeProposal(row); e != nil {
					return e
				}
			}
			h.book.setAction(landing, "cancel_requested", "", "")
		case stage == "cancel_requested" || stage == "cancelled":
		case stage == "ref_pending":
			refusal = "This change is already being applied. Its outcome is reported when it finishes."
		default:
			refusal = "This change's landing has already finished."
		}
		return nil
	})
	if err != nil {
		return reply, err
	}
	reply.TaskID = seam.OpaqueID(task)
	h.log.InfoContext(ctx, "review landing cancel decided", "module", "review", "run_id", proposal.RunID, "proposal_id", proposal.ID, "task_id", task,
		"command_id", command.CommandID, "stage", stage, "refused", refusal != "", "decision", refusal)
	if refusal != "" {
		return reply, errors.New(refusal)
	}
	reply.State = seam.ReviewActionCancelRequested
	switch stage {
	case "cancelled":
		reply.State = seam.ReviewActionCancelled
	case "queued":
		// A queued landing never started, so nothing else will settle it.
		reply.State, reply.Error = h.settleCancel(ctx, task, proposal, LandingReceipt{}, stage)
	}
	return reply, nil
}

// landUnlessCancelled runs the landing unless a stop was requested, and
// settles a requested stop after the landing returned short of its ref update.
func (h *Host) landUnlessCancelled(ctx context.Context, task string, proposal Proposal) (LandingReceipt, bool, error) {
	if h.cancelRequested(task) {
		h.settleCancel(ctx, task, proposal, LandingReceipt{}, "claimed")
		return LandingReceipt{}, true, nil
	}
	coAuthors := h.currentCoAuthors()
	h.logLandingAttribution(task, proposal, coAuthors)
	receipt, err := LandWithCoAuthors(ctx, proposal, coAuthors, func(receipt LandingReceipt) error {
		return h.saveReceipt(ctx, task, receipt)
	})
	if err != nil && h.cancelRequested(task) {
		h.settleCancel(ctx, task, proposal, receipt, "before_ref_update")
		return receipt, true, err
	}
	return receipt, false, err
}

func (h *Host) cancelRequested(task string) bool {
	requested := false
	_ = h.book.with(func() error {
		a, e := h.book.actionByTask(task)
		requested = e == nil && a.State == "cancel_requested"
		return nil
	})
	return requested
}

// settleCancel reads the repository after a stopped landing and settles it:
// cancelled, with the change back to proposed, only when the branch is at the
// approved base and the working and index preimages still match; otherwise the
// landing's failed or interrupted outcome with what the read found.
func (h *Host) settleCancel(ctx context.Context, task string, proposal Proposal, receipt LandingReceipt, stage string) (seam.ReviewActionState, string) {
	// The read is of the branch and preimages only: the stopped landing's
	// unreferenced commit is not offered as landed evidence.
	observed, readErr := ObserveLanding(ctx, proposal, LandingReceipt{Ref: receipt.Ref})
	state, proposalState, cause := "cancelled", "proposed", "Cancelled before the change was applied."
	if readErr != nil || observed.State != "not_applied" {
		reason := observed.Reason
		if readErr != nil {
			reason = readErr.Error()
		}
		state, proposalState = "failed", "failed"
		if receipt.Commit != "" {
			state, proposalState = "interrupted", "interrupted"
		}
		cause = "The landing stopped before the change was applied, but the repository does not match its state before the landing: " + reason
	}
	raw, _ := json.Marshal(receipt)
	err := h.book.with(func() error {
		a, e := h.book.actionByTask(task)
		if e != nil || a.State != "cancel_requested" {
			return e
		}
		row, e := h.book.proposal(string(proposal.ID), "")
		if e != nil {
			return e
		}
		h.book.setAction(a, state, string(raw), cause)
		h.book.move(row, proposalState)
		return nil
	})
	h.log.Info("review landing cancel settled", "module", "review", "run_id", proposal.RunID, "proposal_id", proposal.ID, "task_id", task, "stage", stage,
		"read_state", observed.State, "observed_head", observed.ObservedHead, "read_cause", readErr, "state", state, "proposal_state", proposalState, "retention_error", err)
	if err != nil {
		return seam.ReviewActionCancelRequested, ""
	}
	if state == "cancelled" {
		return seam.ReviewActionCancelled, ""
	}
	return seam.ReviewActionState(state), cause
}
