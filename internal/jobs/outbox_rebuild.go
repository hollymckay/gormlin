package jobs

import (
	"context"
	"reflect"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// maxRebuildQueued bounds pending/held work, not the number eventually read.
const maxRebuildQueued = 500
const maxRebuildExamined = 64

// JobResultSourceRef labels a job's result in the conversation inbox.
func JobResultSourceRef(job seam.OpaqueID) string { return "job " + string(job) }

func (s *Store) refillOutbox(ctx context.Context) (int, error) {
	n, _, _, err := s.refillOutboxBounded(ctx, maxRebuildExamined)
	return n, err
}

// refillStats counts what one recovery pass did, for the pass's completion line. finalParents are the
// results it left waiting on the operator.
type refillStats struct {
	retained, examined int
	finalParents       []seam.JobParent
}

// refillOutboxBounded examines at most bound retained jobs (every one when bound is 0) from the rotating
// cursor. full reports that it stopped because the bounded queue was full.
func (s *Store) refillOutboxBounded(ctx context.Context, bound int) (n, unreadable int, full bool, err error) {
	return s.refillOutboxCounted(ctx, bound, &refillStats{})
}

func (s *Store) refillOutboxCounted(ctx context.Context, bound int, st *refillStats) (n, unreadable int, full bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var notices []func()
	defer func() {
		flushMutationNotices(notices)
	}()
	all, err := s.commandRows()
	s.mu.Lock()
	active := 0
	for _, row := range s.outbox {
		if row.State == seam.JobResultPending || row.State == seam.JobResultHeld {
			active++
		}
	}
	s.mu.Unlock()
	if err != nil {
		return 0, 0, false, err
	}
	st.retained = len(all)
	if len(all) == 0 || active >= maxRebuildQueued {
		return 0, 0, active >= maxRebuildQueued, nil
	}
	if bound <= 0 || bound > len(all) {
		bound = len(all)
	}
	examined := 0
	for examined < len(all) && examined < bound && active < maxRebuildQueued {
		if err := ctx.Err(); err != nil {
			return n, unreadable, false, err
		}
		s.rebuildMu.Lock()
		if s.rebuildAt >= len(all) {
			s.rebuildAt = 0
		}
		row := all[s.rebuildAt]
		s.rebuildAt = (s.rebuildAt + 1) % len(all)
		s.rebuildMu.Unlock()
		examined++
		st.examined = examined
		if !row.recovery {
			continue
		}
		b, readErr := s.load(seam.JobTarget{JobID: row.key.id})
		if readErr != nil {
			s.skipUnreadable(string(row.key.id), readErr)
			unreadable++
			continue
		}
		w, r := b.Waiter, b.Record
		if r.State != seam.JobTerminal || w == nil || w.State != seam.JobWaiterTerminal || w.TransferCommandID == "" {
			continue
		}
		if deliverySettled(b.Delivery) {
			if d := b.Delivery; legacyJobWake(d) {
				if err := s.importLegacyJobWake(ctx, *d); err != nil {
					unreadable++
					s.log.Warn("legacy job wake migration failed", "module", "jobs", "job_id", r.JobID, "item_id", d.Publication.Wake.WorkOriginID,
						"cause", err.Error(), "effect", "the saved publication is retained for the next recovery pass")
				}
			}
			continue
		}
		if b.Delivery != nil && b.Delivery.State == seam.JobResultHeld && JobResultHoldIsFinal(b.Delivery.ReasonCode) {
			// Retrying cannot change this outcome: it waits for the operator, and is settled when its
			// parent work ends.
			st.finalParents = append(st.finalParents, b.Delivery.Result.Parent)
			s.log.Debug("job result not re-queued: its held outcome is final and not retried", "module", "jobs",
				"job_id", r.JobID, "result_id", b.Delivery.ResultID, "reason", b.Delivery.ReasonCode)
			continue
		}
		s.mu.Lock()
		_, queued := s.outboxByJob[r.JobTarget]
		s.mu.Unlock()
		if queued {
			continue
		}
		releaseClaim := s.claimRebuild(r.JobID)
		if releaseClaim == nil {
			continue
		}
		func() {
			defer releaseClaim()
			parent := w.Parent.Conversation.ConversationID
			// A deleted chat never comes back: settle once instead of queueing a wake for it. An archived
			// parent still exists (the status reader reads the archive too) and is queued normally; the
			// publisher's conversation miss holds it without a timer until the chat returns.
			if status := s.parentStatusFor(ctx, w.Parent); status.State == seam.JobResultParentConversationGone {
				if settleErr := s.settleParentDeleted(ctx, b, parent, "conversation_gone", &notices); settleErr != nil {
					cause := settleErr.Error()
					notices = append(notices, func() {
						s.log.Warn("job result for a deleted conversation not settled", "module", "jobs", "job_id", r.JobID,
							"conversation_id", parent, "cause", cause, "effect", "result remains retained; the next recovery pass settles it")
					})
				}
				return
			}
			result := seam.JobTerminalResult{
				SchemaVersion: seam.JobTerminalResultSchema, Source: r.JobTarget, SourceReceiptID: r.ReceiptID,
				WaiterID: w.WaiterID, Parent: w.Parent, Outcome: r.Outcome, ReasonCode: r.ReasonCode,
				Exit: cloneExit(r.Exit), ObservedAt: r.UpdatedAt,
			}
			finish, acquireErr := s.beginMutation(ctx, r.JobID)
			if acquireErr != nil {
				if ctx.Err() != nil {
					return
				}
				cause := acquireErr.Error()
				notices = append(notices, func() {
					s.log.Warn("job result refill could not acquire owner", "job_id", r.JobID, "cause", cause, "effect", "retry on a later scan")
				})
				return
			}
			s.mu.Lock()
			var loadErr error
			enqueued := false
			func() {
				defer func() { notices = append(notices, s.detachMutation(finish)...) }()
				// The callback ran unlocked. Re-read the exact retained job so a
				// deletion, replacement or simultaneous delivery cannot be revived.
				fresh, err := s.load(r.JobTarget)
				loadErr = err
				_, queued = s.outboxByJob[r.JobTarget]
				active = 0
				for _, row := range s.outbox {
					if row.State == seam.JobResultPending || row.State == seam.JobResultHeld {
						active++
					}
				}
				heldFinal := fresh.Delivery != nil && fresh.Delivery.State == seam.JobResultHeld && JobResultHoldIsFinal(fresh.Delivery.ReasonCode)
				if active < maxRebuildQueued && loadErr == nil && !queued && fresh.Record.State == seam.JobTerminal && fresh.Record.ReceiptID == r.ReceiptID &&
					fresh.Waiter != nil && fresh.Waiter.WaiterID == w.WaiterID && fresh.Waiter.TransferCommandID == w.TransferCommandID &&
					fresh.Waiter.TransferReceiptID == w.TransferReceiptID && reflect.DeepEqual(fresh.Waiter.Parent, w.Parent) &&
					!deliverySettled(fresh.Delivery) && !heldFinal {
					if fresh.Delivery == nil {
						result.Outcome, result.ReasonCode, result.Exit, result.ObservedAt = fresh.Record.Outcome, fresh.Record.ReasonCode, cloneExit(fresh.Record.Exit), fresh.Record.UpdatedAt
						fresh.Delivery = &seam.JobResultOutboxRecord{ResultID: resultIdentity(result), Result: result,
							State: seam.JobResultPending, CreatedAt: r.UpdatedAt, UpdatedAt: r.UpdatedAt}
						loadErr = s.saveMutation(fresh)
					}
					if loadErr == nil {
						row := *fresh.Delivery
						// An enrolled row reaching here has no saved publication, so
						// there is no receipt to keep: it is published again under the
						// same result identity.
						if row.State == seam.JobResultEnrolled {
							row.State = seam.JobResultPending
						}
						s.outbox[row.ResultID] = &row
						s.outboxByJob[r.JobTarget] = row.ResultID
						s.noteOutboxQueuedLocked(row.ResultID)
						active++
						n++
						enqueued = true
					}
				}
			}()
			if loadErr != nil {
				cause := loadErr.Error()
				notices = append(notices, func() {
					s.log.Warn("job result refill could not retain evidence", "job_id", r.JobID, "cause", cause, "effect", "retry on a later scan")
				})
				return
			}
			if enqueued {
				notices = append(notices, func() {
					s.log.Info("job result re-queued: its delivery is not enrolled with a saved publication", "receipt", true,
						"job_id", r.JobTarget.JobID, "conversation_id", parent)
				})
			}
		}()
		if err := ctx.Err(); err != nil {
			return n, unreadable, false, err
		}
	}
	s.rebuildMu.Lock()
	cursor := s.rebuildAt
	s.rebuildMu.Unlock()
	s.log.Debug("job result recovery pass", "module", "jobs", "examined", examined, "retained", len(all), "queued", n,
		"queue_depth", active, "cursor", cursor, "effect", "remaining sources are revisited on later scans")
	return n, unreadable, active >= maxRebuildQueued, nil
}
