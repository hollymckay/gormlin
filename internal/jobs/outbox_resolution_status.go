package jobs

import (
	"context"
	"errors"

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

// resultByID is for explicit operator resolution, including a repeat of an
// already settled choice or a result in the archive. Never used by the pump.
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
	status, _ := s.readParentStatus(ctx, parent)
	return status
}

// Only a failed read arms the pump's retry, not an unknown parent with no
// evidence. Callers that don't schedule retries use the status and cause.
func (s *Store) readParentStatus(ctx context.Context, parent seam.JobParent) (seam.JobResultParentStatus, bool) {
	reader, _ := s.resolutionDependencies()
	if reader == nil {
		return seam.JobResultParentStatus{State: seam.JobResultParentUnreadable, Cause: "parent_status_reader_unavailable"}, false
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
	return status, err != nil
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

// EvaluateHeldJobResult runs just after the delivery pump recorded a final
// hold. It has the result id, not the job id; search only outstanding results.
func (s *Store) EvaluateHeldJobResult(ctx context.Context, resultID seam.OpaqueID) (seam.JobResultOutboxRecord, seam.JobResultParentStatus, error) {
	if resultID == "" {
		return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, jobErr(seam.CodeJobInvalid, "job result identity is invalid")
	}
	ids, err := s.resultRecoveryIDs()
	if err != nil {
		return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, err
		}
		row, err := s.readRecoveryResult(id)
		if err != nil {
			return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, err
		}
		if row.Delivery != nil && row.Delivery.ResultID == resultID {
			return s.evaluateResultParent(ctx, row)
		}
	}
	return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, jobErr(seam.CodeJobMissing, "held job result was not found")
}

// The saved resolution leaves the recovery set. Read it by its original job
// and attempt, and check the result identity again after the unlocked call.
func (s *Store) evaluateResultParent(ctx context.Context, row body) (seam.JobResultOutboxRecord, seam.JobResultParentStatus, error) {
	d := row.Delivery
	status := s.parentStatusFor(ctx, d.Result.Parent)
	if finalResultHold(d) && (status.State == seam.JobResultParentEnded || status.State == seam.JobResultParentConversationGone) {
		if err := s.settleParentEnded(ctx, row, status, nil); err != nil {
			return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, err
		}
		fresh, err := s.loadRetained(row.Record.JobTarget)
		if err != nil {
			return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, err
		}
		if fresh.Delivery == nil || fresh.Delivery.ResultID != d.ResultID {
			return seam.JobResultOutboxRecord{}, seam.JobResultParentStatus{}, jobErr(seam.CodeJobMissing, "held job result was not found")
		}
		d = fresh.Delivery
	}
	return *d, status, nil
}

var _ seam.HeldJobResultResolutionStore = (*Store)(nil)
