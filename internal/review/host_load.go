package review

import (
	"time"
)

// Load reads only pending review runs, settles what the last stop left
// running, and starts the landing executor. It is safe to call from several
// places: one attempt runs at a time, a loaded host answers at once, and a
// failed attempt can be repeated (a request does so every loadRetryEvery).
// The sweep that marks interrupted landings runs inside the first successful
// attempt only, because after it the host is loaded for good.
func (h *Host) Load() error {
	return h.book.gate.run(h.loadOnce)
}

func (h *Host) loadOnce() error {
	started := time.Now()
	b := h.book
	err := h.ctx.Err()
	if err == nil {
		err = b.locked(func() error {
			if e := h.Store.interruptFeedbackLocked(); e != nil {
				return e
			}
			if e := b.settleInterrupted(b.actions); e != nil {
				return e
			}
			// A reader that kept rows from a refused read (run artifacts keeps a
			// run's review as it last read it) reads again when this count moves.
			b.notify = h.notify
			b.changes.Add(1)
			return nil
		})
	}
	if err != nil {
		h.log.Warn("review load failed", "module", "review", "cause", err.Error(), "elapsed_ms", time.Since(started).Milliseconds(),
			"runs", b.stats.loaded, "pending_ids", b.stats.listed, "source", pendingPath,
			"effect", "review reads and writes answer with this cause; the load is tried again by a request after "+loadRetryEvery.String())
		return err
	}
	if err = h.startExecutor(); err != nil {
		h.log.Warn("review load stopped", "module", "review", "cause", err.Error(), "effect", "the host is closing; no landing executor was started")
		return err
	}
	h.log.Info("review load complete", "module", "review", "runs", b.stats.loaded, "bytes", b.stats.bytes,
		"pending_ids", b.stats.listed, "source", pendingPath, "elapsed_ms", time.Since(started).Milliseconds())
	return nil
}

// startExecutor runs the landing queue once, unless the host is closing.
func (h *Host) startExecutor() error {
	h.lifeMu.Lock()
	defer h.lifeMu.Unlock()
	if err := h.ctx.Err(); err != nil {
		return err
	}
	if !h.started {
		h.started = true
		h.done.Add(1)
		go h.run()
	}
	h.notify()
	return nil
}

// settleInterrupted marks what was running when the last host stopped. An
// effect that was running then has no retained outcome: its proposal becomes
// interrupted and says so. The book is locked and just read.
func (b *book) settleInterrupted(actions []*actionRow) error {
	moved := map[string]bool{}
	for _, a := range actions {
		if a.State != "running" && a.State != "ref_pending" && a.State != "repairing_revert" && a.State != "cancel_requested" || moved[a.ProposalID] {
			continue
		}
		moved[a.ProposalID] = true
		row, e := b.proposal(a.ProposalID, "")
		if e != nil {
			return e
		}
		next := "interrupted"
		if row.Proposal.State == "reverting" || row.Proposal.State == "revert_interrupted" {
			next = "revert_interrupted"
		}
		b.move(row, next)
		b.log.Info("review effect interrupted by host stop", "module", "review", "receipt", true, "proposal_id", a.ProposalID, "task_id", a.Task, "action_state", a.State, "state", next)
	}
	for _, a := range actions {
		if interruptedState(a.State) {
			b.setAction(a, "interrupted", "", "Host stopped before the effect outcome was retained; inspect its exact receipt before another effect.")
		}
	}
	return nil
}
