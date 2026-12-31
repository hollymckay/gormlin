package jobs

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The queued row names a result the job file no longer holds.
var errStaleOutboxRow = jobErr(seam.CodeJobConflict, "the queued result is no longer the job's result; its delivery was not recorded")

var _ seam.JobResultOutbox = (*Store)(nil)

// The bounded in-process queue is refilled from retained job delivery records.

func (s *Store) outboxRecord(id seam.OpaqueID) (seam.JobResultOutboxRecord, error) {
	r, ok := s.outbox[id]
	if !ok {
		return seam.JobResultOutboxRecord{}, jobErr(seam.CodeJobMissing, "job result was not found")
	}
	return *r, nil
}

// deliverySettled is the one rule for a result that is done: its wake is
// enrolled with the saved publication (delivered, even across a restart), or
// the operator's resolution settled it as delivered or dismissed. A pending,
// held or incomplete (enrolled without a publication) result is not settled,
// and neither is a saved publication alone while its delivery is held.
func deliverySettled(d *seam.JobResultOutboxRecord) bool {
	if d == nil {
		return false
	}
	if d.State == seam.JobResultEnrolled && d.Publication != nil {
		return true
	}
	return d.Resolution != nil && d.Resolution.State == seam.JobResultResolutionSettled &&
		(d.State == seam.JobResultDelivered || d.State == seam.JobResultDismissed)
}

// dropQueuedResultLocked removes a result's stale in-process queue row. Caller holds s.mu.
func (s *Store) dropQueuedResultLocked(id seam.OpaqueID, target seam.JobTarget) {
	delete(s.outbox, id)
	delete(s.outboxOrder.seq, id)
	delete(s.outboxOrder.reads, id)
	if s.outboxByJob[target] == id {
		delete(s.outboxByJob, target)
	}
}

// retainedOutboxRow returns the job file's delivery for a queue row: the file
// is the record, the queue row only mirrors it. Caller holds s.mu.
func (s *Store) retainedOutboxRow(row seam.JobResultOutboxRecord) (body, seam.JobResultOutboxRecord, error) {
	b, err := s.loadRetained(row.Result.Source)
	if err != nil {
		return body{}, seam.JobResultOutboxRecord{}, err
	}
	if b.Delivery == nil || b.Delivery.ResultID != row.ResultID {
		return body{}, seam.JobResultOutboxRecord{}, errStaleOutboxRow
	}
	current := *b.Delivery
	if current.State == seam.JobResultEnrolled && current.Publication == nil {
		// Enrolled without its saved publication is an incomplete transfer: the wake never reached
		// the inbox queue, so the result is offered for publication again under the same identity.
		current.State = seam.JobResultPending
	}
	return b, current, nil
}

// ReadJobResultSource returns a pending result and the immutable producer of
// its job, for the conversation publisher.
func (s *Store) ReadJobResultSource(_ context.Context, resultID seam.OpaqueID) (seam.JobResultOutboxRecord, seam.JobProducer, error) {
	if resultID == "" {
		return seam.JobResultOutboxRecord{}, seam.JobProducer{}, jobErr(seam.CodeJobInvalid, "job result identity is invalid")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := s.outboxRecord(resultID)
	if err != nil {
		return record, seam.JobProducer{}, err
	}
	b, record, err := s.retainedOutboxRow(record)
	if err != nil {
		return seam.JobResultOutboxRecord{}, seam.JobProducer{}, err
	}
	*s.outbox[resultID] = record
	return record, b.Record.Producer, nil
}

func (s *Store) PendingJobResults(ctx context.Context, limit int) ([]seam.JobResultOutboxRecord, error) {
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return nil, jobErr(seam.CodeJobInvalid, "job result limit is outside the bounded range")
	}
	if _, err := s.refillOutbox(ctx); err != nil {
		return nil, err
	}
	rows, _, err := s.queuedRows(limit)
	return rows, err
}

func (s *Store) RecordJobResultDelivery(ctx context.Context, resultID seam.OpaqueID, expectedRevision int64, delivery seam.JobResultDelivery) (seam.JobResultOutboxRecord, error) {
	if resultID == "" || (delivery.State != seam.JobResultHeld && delivery.State != seam.JobResultEnrolled) || (delivery.State == seam.JobResultEnrolled && delivery.Publication == nil) {
		return seam.JobResultOutboxRecord{}, jobErr(seam.CodeJobInvalid, "job result delivery is invalid")
	}
	if len(delivery.ReasonCode) > 256 || !utf8.ValidString(delivery.ReasonCode) || strings.ContainsAny(delivery.ReasonCode, "\r\n") {
		return seam.JobResultOutboxRecord{}, jobErr(seam.CodeJobInvalid, "job result delivery reason is outside the bounded form")
	}
	if delivery.Publication != nil && delivery.Publication.ResultID != resultID {
		return seam.JobResultOutboxRecord{}, jobErr(seam.CodeJobConflict, "job result publication does not name this result")
	}
	s.mu.Lock()
	r, ok := s.outbox[resultID]
	if !ok {
		s.mu.Unlock()
		return seam.JobResultOutboxRecord{}, jobErr(seam.CodeJobMissing, "job result was not found")
	}
	snapshot := *r
	s.mu.Unlock()
	return s.recordDelivery(ctx, snapshot, expectedRevision, delivery)
}

// EnrollQueuedJobResult finishes the handoff from the durable inbox, including
// on restart before the outbox has been rebuilt. Deleting an already enrolled
// job does not remove the independently queued message.
func (s *Store) EnrollQueuedJobResult(ctx context.Context, source seam.JobTarget, pub seam.JobResultPublication) error {
	row := seam.JobResultOutboxRecord{InboxItemID: pub.Wake.WorkOriginID, ResultID: pub.ResultID, Result: seam.JobTerminalResult{Source: source}}
	_, err := s.recordDelivery(ctx, row, 0, seam.JobResultDelivery{State: seam.JobResultEnrolled, Publication: &pub})
	var missing *Error
	if errors.As(err, &missing) && missing.Code == seam.CodeJobMissing {
		return nil
	}
	return err
}

func (s *Store) recordDelivery(ctx context.Context, snapshot seam.JobResultOutboxRecord, expectedRevision int64, delivery seam.JobResultDelivery) (seam.JobResultOutboxRecord, error) {
	resultID := snapshot.ResultID
	finish, err := s.beginMutation(ctx, snapshot.Result.Source.JobID)
	if err != nil {
		return seam.JobResultOutboxRecord{}, err
	}
	s.mu.Lock()
	defer s.unlockMutation(finish)
	jobID := snapshot.Result.Source.JobID
	// Only the job owner can settle a transfer. A stale in-memory row
	// cannot replace the retained publication or undo an operator decision.
	b, current, err := s.retainedOutboxRow(snapshot)
	if err != nil {
		return seam.JobResultOutboxRecord{}, err
	}
	// A pre-queue enrollment still needs to remember the inbox item once.
	imported := current.State == seam.JobResultEnrolled && current.InboxItemID == "" && snapshot.InboxItemID != "" && delivery.State == seam.JobResultEnrolled
	if imported && (current.Publication.Wake.WorkOriginID != snapshot.InboxItemID ||
		delivery.Publication.Wake.WorkOriginID != snapshot.InboxItemID || current.Publication.ReceiptID != delivery.Publication.ReceiptID) {
		return seam.JobResultOutboxRecord{}, jobErr(seam.CodeJobConflict, "the inbox item does not match the saved job wake")
	}
	if deliverySettled(&current) && !imported {
		// A late publisher gets the saved outcome and retires its stale row.
		s.dropQueuedResultLocked(resultID, snapshot.Result.Source)
		return current, nil
	}
	if expectedRevision != 0 && current.Revision != expectedRevision {
		s.log.Info("job result delivery recorded against its latest state", "result_id", resultID, "job_id", jobID,
			"expected_revision", expectedRevision, "retained_revision", current.Revision, "state", delivery.State, "reason", delivery.ReasonCode)
	}
	// Keep the first publication through a retry after an interrupted save.
	if current.Publication != nil {
		delivery.Publication = current.Publication
	}
	next := current
	if sameHeldDelivery(current, delivery) {
		// The record already says exactly this: rewriting it would only move its revision and
		// time. Free the queue slot and leave the file alone.
		s.afterMutation(func() {
			s.log.Debug("job result delivery unchanged; not rewritten", "module", "jobs", "result_id", resultID, "job_id", jobID, "reason", delivery.ReasonCode)
		})
	} else {
		if delivery.State == seam.JobResultEnrolled && snapshot.InboxItemID != "" {
			next.InboxItemID = snapshot.InboxItemID
		}
		next.State, next.ReasonCode, next.Publication, next.UpdatedAt = delivery.State, delivery.ReasonCode, delivery.Publication, now()
		next.Revision++
		b.Delivery = &next
		if err := s.saveMutation(b); err != nil {
			return seam.JobResultOutboxRecord{}, err
		}
		s.afterMutation(func() {
			s.log.Info("job result delivery recorded", "result_id", resultID, "job_id", jobID,
				"state", delivery.State, "reason", delivery.ReasonCode, "legacy_import", imported,
				"archived", b.archivedHome, "item_id", next.InboxItemID)
		})
	}
	if delivery.State == seam.JobResultHeld || delivery.State == seam.JobResultEnrolled {
		// The durable job remains inspectable after its queue slot is freed.
		s.dropQueuedResultLocked(resultID, current.Result.Source)
		if s.queued.overflow.Load() {
			s.afterMutation(s.resultQueued) // a slot is free for a result that found the queue full
		}
	}
	return next, nil
}
