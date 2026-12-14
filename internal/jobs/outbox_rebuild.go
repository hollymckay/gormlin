package jobs

import (
	"context"
	"reflect"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// maxRebuildQueued bounds pending/held work, not the number eventually read.
const maxRebuildQueued = 500
const maxRebuildExamined = 64

// ResultCommitted says whether the parent conversation's transcript holds a
// committed inbox item with sourceRef. The transcript is the only record that
// a job result reached its parent. The item cannot predate notBefore, so the
// read stops there rather than at the context floor: a result committed before
// a compaction is still found and is not delivered twice.
type ResultCommitted func(ctx context.Context, conversation seam.OpaqueID, sourceRef string, notBefore time.Time) (bool, error)

// resultCommittedSince is the earliest time the inbox item of b's result can
// have been committed: when its delivery record was made. Without a record it
// is zero and the read stops at the context floor.
func resultCommittedSince(b body) time.Time {
	if b.Delivery == nil {
		return time.Time{}
	}
	return b.Delivery.CreatedAt
}

// JobResultSourceRef is the source reference the inbox item of a job's result
// carries; the conversation publisher writes it and the rebuild looks for it.
func JobResultSourceRef(job seam.OpaqueID) string { return "job " + string(job) }

func (s *Store) refillOutbox(ctx context.Context) (int, error) {
	n, _, _, err := s.refillOutboxBounded(ctx, maxRebuildExamined)
	return n, err
}

// refillStats counts what one recovery pass did, for the pass's completion line. finalParents and archived are
// the results it left waiting on something other than time (RecoverJobResults).
type refillStats struct {
	retained, examined, transcripts, archived int
	finalParents                              []seam.JobParent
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
	s.observerMu.RLock()
	committed := s.committed
	s.observerMu.RUnlock()
	if committed == nil {
		return 0, 0, false, nil
	}
	all, err := s.all()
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
		b := all[s.rebuildAt]
		s.rebuildAt = (s.rebuildAt + 1) % len(all)
		s.rebuildMu.Unlock()
		examined++
		st.examined = examined
		w, r := b.Waiter, b.Record
		if r.State != seam.JobTerminal || w == nil || w.State != seam.JobWaiterTerminal || w.TransferCommandID == "" ||
			(b.Delivery != nil && b.Delivery.State == seam.JobResultEnrolled && b.DeliveryEpoch == s.deliveryEpoch) {
			continue
		}
		if b.Delivery != nil && b.Delivery.State == seam.JobResultHeld && JobResultHoldIsFinal(b.Delivery.ReasonCode) {
			// Retrying cannot change this outcome and would read the parent transcript each pass;
			// it was logged with its cause when it was held and waits for review.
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
			st.transcripts++
			done, err := committed(ctx, parent, JobResultSourceRef(r.JobTarget.JobID), resultCommittedSince(b))
			if err != nil {
				cause := err.Error()
				if parentDeleted(err) {
					// A deleted chat never comes back: settle once, never look again (outbox_parent_deleted.go).
					if settleErr := s.settleParentDeleted(ctx, b, parent, cause, &notices); settleErr != nil {
						settleCause := settleErr.Error()
						notices = append(notices, func() {
							s.log.Warn("job result for a deleted conversation not settled", "module", "jobs", "job_id", r.JobID,
								"conversation_id", parent, "cause", settleCause, "effect", "result remains retained; the next recovery pass settles it")
						})
					}
					return
				}
				if !parentGone(err) {
					unreadable++ // an archived parent is not retried on a timer; unarchive starts a recovery pass
				}
				if retainErr := s.retainUnreadableParent(ctx, b, &notices); retainErr != nil {
					retainCause := retainErr.Error()
					notices = append(notices, func() {
						s.log.Warn("job result recovery cause could not be retained", "job_id", r.JobID, "cause", retainCause)
					})
				}
				if parentArchived(err) {
					st.archived++
					notices = append(notices, func() {
						s.log.Debug("job result waits: its parent conversation is archived", "module", "jobs", "job_id", r.JobTarget.JobID,
							"conversation_id", parent, "effect", "result remains retained; delivered when the chat comes back from the archive")
					})
					return
				}
				notices = append(notices, func() {
					s.log.Debug("job result not queued: parent transcript unreadable", "module", "jobs", "job_id", r.JobTarget.JobID,
						"conversation_id", parent, "cause", cause, "effect", "result remains retained; a later scan retries")
				})
				return
			}
			if done {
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
				if active < maxRebuildQueued && loadErr == nil && !queued && fresh.Record.State == seam.JobTerminal && fresh.Record.ReceiptID == r.ReceiptID &&
					fresh.Waiter != nil && fresh.Waiter.WaiterID == w.WaiterID && fresh.Waiter.TransferCommandID == w.TransferCommandID &&
					fresh.Waiter.TransferReceiptID == w.TransferReceiptID && reflect.DeepEqual(fresh.Waiter.Parent, w.Parent) &&
					!(fresh.Delivery != nil && fresh.Delivery.State == seam.JobResultEnrolled && fresh.DeliveryEpoch == s.deliveryEpoch) {
					if fresh.Delivery == nil {
						result.Outcome, result.ReasonCode, result.Exit, result.ObservedAt = fresh.Record.Outcome, fresh.Record.ReasonCode, cloneExit(fresh.Record.Exit), fresh.Record.UpdatedAt
						fresh.Delivery = &seam.JobResultOutboxRecord{ResultID: resultIdentity(result), Result: result,
							State: seam.JobResultPending, CreatedAt: r.UpdatedAt, UpdatedAt: r.UpdatedAt}
						loadErr = s.saveMutation(fresh)
					}
					if loadErr == nil {
						row := *fresh.Delivery
						// A prior host's enrolled wake must be reconciled before this
						// host treats it as delivered; the publisher owns that proof.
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
					s.log.Info("job result re-queued: parent transcript has no committed item", "receipt", true,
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
	s.log.Debug("job result recovery pass", "module", "jobs", "examined", examined, "retained", len(all), "queued", n, "unreadable", unreadable,
		"queue_depth", active, "cursor", cursor, "effect", "remaining sources are revisited on later scans")
	return n, unreadable, active >= maxRebuildQueued, nil
}
