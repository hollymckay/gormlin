package conversation

import (
	"context"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadPendingWorkAdmission returns the original request to its exact producer
// so the existing in-process message owner can retry the same admission.
// It does not create an invocation or authorize another provider effect.
func (s *Store) ReadPendingWorkAdmission(ctx context.Context, producer *WorkProducer, origin seam.OpaqueID) (seam.WorkDispatchCommand, error) {
	var out seam.WorkDispatchCommand
	if err := producer.validFor(s); err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if _, err := s.workOriginForRead(origin); err != nil {
		return out, err
	}
	b := workAdmissionBoundaryFor(origin)
	b.mu.Lock()
	if b.pending == nil {
		b.mu.Unlock()
		return out, conversationMissing("work_admission_missing")
	}
	raw := b.pending.entry.CommandJSON
	b.mu.Unlock()
	if len(raw) == 0 || len(raw) > seam.MaxWorkCommandBytes || json.Unmarshal([]byte(raw), &out) != nil || out.WorkOriginID != origin {
		return seam.WorkDispatchCommand{}, admissionProtocol("work_admission_snapshot", "The pending work request is unavailable or inconsistent.")
	}
	return out, nil
}

// sendSnapshot carries host-only fields that SendCommand deliberately omits
// from its public JSON. It is kept in process, never logged or persisted here.
type workSendSnapshot struct {
	Command            seam.SendCommand            `json:"command"`
	Origin             *seam.AcceptedOrigin        `json:"origin"`
	OperatorGrant      *seam.OperatorGrantSnapshot `json:"operator_grant,omitempty"`
	OriginEndpoint     seam.SurfaceEndpoint        `json:"origin_endpoint"`
	InboxItems         []seam.OpaqueID             `json:"inbox_items"`
	InboxBatch         []seam.InboxItem            `json:"inbox_batch"`
	InboxSends         []*workSendSnapshot         `json:"inbox_sends"`
	ExpectedCredential seam.CredentialReferenceID  `json:"expected_credential"`
	ChosenFromPool     *seam.RouteModelIntent      `json:"chosen_from_pool"`
}

func freezeWorkSend(cmd seam.SendCommand) (seam.SendCommand, string, error) {
	value, err := snapshotWorkSend(cmd, make(map[*seam.SendCommand]bool), 0)
	if err != nil {
		return seam.SendCommand{}, "", err
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > 2*maxJournalPayload {
		return seam.SendCommand{}, "", admissionProtocol("work_send_snapshot", "The work admission request could not be frozen within its bound.")
	}
	var frozen workSendSnapshot
	if err = json.Unmarshal(raw, &frozen); err != nil {
		return seam.SendCommand{}, "", admissionProtocol("work_send_snapshot", "The work admission request could not be frozen.")
	}
	return restoreWorkSend(frozen), string(raw), nil
}

func freezeWorkAccepted(accepted seam.Accepted) (seam.Accepted, string, error) {
	raw, err := json.Marshal(accepted)
	if err != nil || len(raw) > maxJournalPayload {
		return seam.Accepted{}, "", admissionProtocol("work_accepted_snapshot", "The work acceptance could not be frozen within its bound.")
	}
	var frozen seam.Accepted
	if err = json.Unmarshal(raw, &frozen); err != nil {
		return seam.Accepted{}, "", admissionProtocol("work_accepted_snapshot", "The work acceptance could not be frozen.")
	}
	frozen.OperatorGrant = accepted.OperatorGrant.Clone()
	return frozen, string(raw), nil
}

func (w *WorkDispatch) pendingWorkRequestError() error {
	requested, err := json.Marshal(w.command)
	if err != nil {
		return admissionProtocol("work_replay_request", "The requested work cannot be qualified for replay.")
	}
	b := workAdmissionBoundaryFor(w.command.WorkOriginID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		return nil
	}
	if b.pending.entry.CommandJSON != string(requested) {
		return admissionConflict("work_replay_changed", "The work origin has a different unsettled request.")
	}
	cause := b.pending.stopErr
	if cause == nil {
		cause = admissionProtocol("work_admission_unsettled", "Check whether the original work started.")
	}
	return unsettledWorkAdmission(b.pending.operation, cause)
}
