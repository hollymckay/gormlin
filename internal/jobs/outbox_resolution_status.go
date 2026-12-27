package jobs

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) SetJobResultResolutionDependencies(parent seam.JobResultParentStatusReader, inbox seam.JobResultManualInbox) {
	s.resolutionMu.Lock()
	s.parentStatus, s.manualInbox = parent, inbox
	s.resolutionMu.Unlock()
}

func (s *Store) resolutionDependencies() (seam.JobResultParentStatusReader, seam.JobResultManualInbox) {
	s.resolutionMu.RLock()
	defer s.resolutionMu.RUnlock()
	return s.parentStatus, s.manualInbox
}

func (s *Store) resultByID(ctx context.Context, id seam.OpaqueID) (body, error) {
	if id == "" {
		return body{}, jobErr(seam.CodeJobInvalid, "job result identity is invalid")
	}
	rows, err := s.jobs.ListRetainedStrict(Kind)
	if err != nil {
		return body{}, storeErr("list retained command jobs", err)
	}
	for _, file := range rows {
		if err := ctx.Err(); err != nil {
			return body{}, err
		}
		if file.Kind != Kind {
			continue
		}
		row, err := decodeBody(file, seam.JobTarget{})
		if err != nil {
			return body{}, err
		}
		if row.Delivery != nil && row.Delivery.ResultID == id {
			return row, nil
		}
	}
	return body{}, jobErr(seam.CodeJobMissing, "held job result was not found")
}

func (s *Store) parentStatusFor(ctx context.Context, parent seam.JobParent) seam.JobResultParentStatus {
	reader, _ := s.resolutionDependencies()
	if reader == nil {
		return seam.JobResultParentStatus{State: seam.JobResultParentUnreadable, Cause: "parent_status_reader_unavailable"}
	}
	status, err := reader.ReadJobResultParentStatus(ctx, parent)
	if err != nil {
		status.State = seam.JobResultParentUnreadable
		status.Cause = jobResultStatusCause(err)
		s.log.DebugContext(ctx, "job result parent status unreadable", "module", "jobs", "operation_id", parent.OperationID,
			"parent_conversation_id", parent.Conversation.ConversationID, "parent_work_origin_id", parent.ParentWorkOriginID,
			"cause", status.Cause, "effect", "held result remains unresolved")
	}
	if status.State == "" {
		status.State, status.Cause = seam.JobResultParentUnreadable, "parent_status_missing"
	}
	return status
}

func jobResultStatusCause(err error) string {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		if typed.UnderlyingCause.Type != "" {
			return typed.UnderlyingCause.Type
		}
		if typed.Code != "" {
			return string(typed.Code)
		}
	}
	return "parent_status_read_failed"
}

func (s *Store) EvaluateHeldJobResult(ctx context.Context, resultID seam.OpaqueID) (seam.JobResultOutboxRecord, seam.JobResultParentStatus, error) {
	row, err := s.resultByID(ctx, resultID)
	if err != nil {
		return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, err
	}
	if row.Delivery == nil {
		return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, jobErr(seam.CodeJobMissing, "held job result was not found")
	}
	status := s.parentStatusFor(ctx, row.Delivery.Result.Parent)
	if row.Delivery.State == seam.JobResultHeld &&
		(status.State == seam.JobResultParentEnded || status.State == seam.JobResultParentConversationGone) {
		if err := s.settleParentEnded(ctx, row, status, nil); err != nil {
			return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, err
		}
		row, err = s.resultByID(ctx, resultID)
		if err != nil {
			return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, err
		}
	}
	if row.Delivery == nil {
		return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, jobErr(seam.CodeJobMissing, "held job result was not found")
	}
	return *row.Delivery, status, nil
}

func (s *Store) SettleEndedHeldJobResults(ctx context.Context) (int, error) {
	settled, _, err := s.settleEndedHeldJobResults(ctx)
	return settled, err
}

// Keep the first failure for strict readers, but visit every sibling and count each retry.
func (s *Store) settleEndedHeldJobResults(ctx context.Context) (settled, unreadable int, first error) {
	failed := func(err error) {
		unreadable++
		if first == nil {
			first = err
		}
	}
	_, _, err := s.jobs.ScanRetainedKind(ctx, Kind, func(entry jobfiles.RetainedEntry) error {
		if entry.Problem != "" {
			failed(jobErr(seam.CodeJobInvalid, "retained job envelope is "+string(entry.Problem)))
			return nil
		}
		if entry.Job.Kind != Kind {
			return nil
		}
		row, err := decodeBody(entry.Job, seam.JobTarget{})
		if err != nil {
			failed(err)
			return nil
		}
		// Only a final hold can be settled here; a retryable one is still owed
		// a delivery attempt (held_review B2).
		if row.Delivery == nil || row.Delivery.State != seam.JobResultHeld || !JobResultHoldIsFinal(row.Delivery.ReasonCode) {
			return nil
		}
		status := s.parentStatusFor(ctx, row.Delivery.Result.Parent)
		if status.State != seam.JobResultParentEnded && status.State != seam.JobResultParentConversationGone {
			return nil
		}
		if err := s.settleParentEnded(ctx, row, status, nil); err != nil {
			failed(err)
			return ctx.Err()
		}
		settled++
		return nil
	})
	if ctx.Err() != nil {
		return settled, unreadable, ctx.Err()
	}
	if err != nil {
		failed(storeErr("list retained command jobs", err))
	}
	return settled, unreadable, first
}

var _ seam.HeldJobResultResolutionStore = (*Store)(nil)
