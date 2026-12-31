package review

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Host owns the landing queue and the window-lifetime executor. Accepted
// decisions survive page deadlines; shutdown cancels work and waits for exit.
type Host struct {
	*Store
	ctx        context.Context
	cancel     context.CancelFunc
	wake       chan struct{}
	editor     EditorReader
	feedback   *FeedbackAuthority
	done       sync.WaitGroup
	recoveryMu sync.Mutex
	lifeMu     sync.Mutex // guards starting the executor against Close
	started    bool
	coAuthors  func() []string
}

// NewHostWithCoAuthors builds the host and holds its store's gate shut. It
// reads nothing: Load reads pending runs, settles what the last stop left
// running and starts the executor. Composition calls Load in the background
// once the chat is up; reads that arrive first wait up to 15 seconds and
// commands wait 2 seconds (load_gate.go). A longer load returns review_loading.
func NewHostWithCoAuthors(ctx context.Context, store *Store, editor EditorReader, feedback *FeedbackAuthority, coAuthors func() []string) (*Host, error) {
	if store == nil || store.book == nil {
		return nil, errors.New("review: host needs a store with retained run files")
	}
	lifetime, cancel := context.WithCancel(ctx)
	h := &Host{Store: store, ctx: lifetime, cancel: cancel, wake: make(chan struct{}, 1), editor: editor, feedback: feedback, coAuthors: coAuthors}
	store.book.gate.arm(func() { _ = h.Load() })
	return h, nil
}
func (h *Host) Close() {
	if h != nil {
		h.cancel()
		h.lifeMu.Lock() // a Load that is starting the executor has finished doing so
		h.lifeMu.Unlock()
		h.done.Wait()
	}
}
func (h *Host) notify() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *Host) Command(ctx context.Context, endpoint seam.SurfaceEndpoint, command seam.ReviewCommand) (seam.ReviewActionReceipt, error) {
	if err := h.readyCommand(ctx, string(seam.SchemaReviewCommand)+" "+string(command.Action)); err != nil {
		return seam.ReviewActionReceipt{}, err
	}
	// Load before the admission snapshot: rollback must include these rows.
	if err := h.book.with(func() error { return h.book.loadCommand(command) }); err != nil {
		return seam.ReviewActionReceipt{}, err
	}
	if command.Action == "request_changes" {
		if h.feedback == nil {
			return seam.ReviewActionReceipt{}, errors.New("review: request-changes authority unavailable")
		}
		return h.feedback.RequestChanges(ctx, endpoint, command)
	}
	if command.Action == "reject" {
		return h.reject(ctx, endpoint, command)
	}
	if command.Action == "revert" {
		return h.admitRevert(ctx, endpoint, command)
	}
	if command.Action == "reconcile_revert" || command.Action == "repair_revert" {
		return h.reconcileRevert(ctx, endpoint, command)
	}
	if command.Action == "reconcile" || command.Action == "repair_index" {
		return h.reconcile(ctx, endpoint, command)
	}
	if command.Action == "open_editor" {
		return h.openEditor(ctx, endpoint, command)
	}
	if command.Action == "cancel_landing" {
		return h.cancelLanding(ctx, endpoint, command)
	}
	if command.Action != "approve" || command.CommandID == "" || command.ProposalID == "" || command.Revision < 1 || command.Digest == "" || command.Feedback != "" || command.Path != "" || command.LocationID != "" || command.Reason != "" {
		return seam.ReviewActionReceipt{}, errors.New("review: invalid approval command")
	}
	raw, err := json.Marshal(command)
	if err != nil {
		return seam.ReviewActionReceipt{}, err
	}
	if replay, found, err := h.replayAction(endpoint, command); found || err != nil {
		return replay, err
	}
	target, err := h.reviewTarget(ctx, endpoint, command, true)
	if err != nil {
		return seam.ReviewActionReceipt{}, err
	}
	if target.Proposal.RunSet != nil {
		return h.admitRunApproval(ctx, endpoint, command, raw, target.Proposal)
	}
	task := seam.NewOpaqueID()
	var replay seam.ReviewActionReceipt
	var replayed bool
	err = h.book.admit(func() error {
		var e error
		if replay, replayed, e = h.book.replayLocked(endpoint, command); replayed || e != nil {
			return e
		}
		row, _, e := h.reviewTargetLocked(endpoint, command, true)
		if e != nil {
			return e
		}
		if _, e = h.book.addAction(actionRow{Task: string(task), Command: string(command.CommandID), Principal: string(endpoint.PrincipalID),
			ProposalID: string(command.ProposalID), Action: string(command.Action), Request: string(raw), State: "queued"}); e != nil {
			return e
		}
		h.book.move(row, "approved")
		return nil
	})
	if replayed || err != nil {
		return replay, err
	}
	h.log.InfoContext(ctx, "review approval admitted", "module", "review", "task_id", task, "command_id", command.CommandID, "proposal_id", command.ProposalID, "digest", command.Digest)
	h.notify()
	return seam.ReviewActionReceipt{TaskID: task, CommandID: command.CommandID, ProposalID: command.ProposalID, Action: command.Action, State: "queued"}, nil
}

func (h *Host) run() {
	defer h.done.Done()
	var claimFailing diag.Transition // the current claim failure episode; this goroutine only
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-h.wake:
		}
		for h.ctx.Err() == nil {
			task, action, proposal, found, err := h.claim()
			if err != nil {
				cause := err.Error()
				claimFailing.Fail(h.log, slog.LevelError, "claim", cause, "review task claim failed", "module", "review", "cause", cause, "effect", "queued review effects wait; retried every 2s")
				select {
				case <-h.ctx.Done():
					return
				case <-time.After(2 * time.Second):
					h.notify()
				}
				break
			}
			claimFailing.Recover(h.log, "claim", "review task claim recovered", "module", "review")
			if !found {
				break
			}
			if action == "revert" {
				h.executeRevert(task, proposal)
			} else {
				h.execute(task, proposal)
			}
			h.interruptUnsettled(task)
		}
	}
}

// claim takes the oldest queued landing or revert and marks it running.
func (h *Host) claim() (string, string, Proposal, bool, error) {
	var task, action string
	var proposal Proposal
	var found bool
	err := h.book.admit(func() error {
		for _, a := range h.book.actions {
			if a.State != "queued" || (a.Action != "approve" && a.Action != "revert") {
				continue
			}
			row, e := h.book.proposal(a.ProposalID, "")
			if e != nil {
				return e
			}
			if proposal, e = h.book.wholeProposal(row); e != nil {
				return e
			}
			next := "landing"
			if a.Action == "revert" {
				next = "reverting"
			}
			task, action, found = a.Task, a.Action, true
			h.book.setAction(a, "running", "", "")
			h.book.move(row, next)
			proposal.State, proposal.Revision = row.Proposal.State, row.Proposal.Revision
			h.log.Debug("review task claimed", "module", "review", "task_id", task, "action", action, "proposal_id", proposal.ID, "state", next)
			return nil
		}
		return nil
	})
	return task, action, proposal, found && err == nil, err
}

func (h *Host) execute(task string, proposal Proposal) {
	if proposal.RunSet != nil {
		h.executeRunLanding(task, proposal)
		return
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(h.ctx, 2*time.Minute)
	defer cancel()
	receipt, cancelled, landingErr := h.landUnlessCancelled(ctx, task, proposal)
	if cancelled {
		return
	}
	state, proposalState, cause := "completed", "landed", ""
	if landingErr != nil {
		state, proposalState, cause = "failed", "failed", landingErr.Error()
		if receipt.Commit != "" {
			state, proposalState = "interrupted", "interrupted"
		}
	} else if proposal.Worktree != nil {
		state, proposalState, cause = settleWorktree(ctx, h.log, proposal, &receipt)
	}
	// Retain the result even if window shutdown cancelled the Git operation.
	raw, _ := json.Marshal(receipt)
	err := h.book.with(func() error {
		a, e := h.book.actionByTask(task)
		if e != nil {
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
	h.log.Info("review landing outcome", "module", "review", "task_id", task, "proposal_id", proposal.ID, "commit", receipt.Commit, "index_applied", receipt.IndexApplied, "state", state, "cause", cause, "receipt_error", err, "duration_ms", time.Since(started).Milliseconds())
}

func (h *Host) saveReceipt(ctx context.Context, task string, receipt LandingReceipt) error {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if err = h.book.with(func() error {
		a, e := h.book.actionByTask(task)
		if e != nil {
			return e
		}
		p, e := h.book.proposal(a.ProposalID, "")
		if e != nil {
			return e
		}
		if a.State != "running" || p.Proposal.State != "landing" {
			return errors.New("review: approved attempt changed before landing effect")
		}
		return nil
	}); err != nil {
		return err
	}
	return h.book.with(func() error {
		a, e := h.book.actionByTask(task)
		if e != nil {
			return e
		}
		if a.State != "running" {
			return errors.New("review: landing receipt lost its exact running task")
		}
		h.book.setAction(a, "ref_pending", string(raw), "")
		return nil
	})
}
