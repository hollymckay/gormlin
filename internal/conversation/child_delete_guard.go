package conversation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// VerifyChildJobDeletion is the child half of deleting a Jobs run: only a
// child that is still running a turn, or a record that cannot be read, stops
// it.
func (s *Store) VerifyChildJobDeletion(ctx context.Context, job jobfiles.Job) error {
	var rec childOriginRecord
	if err := json.Unmarshal(job.Body, &rec); err != nil {
		return fmt.Errorf("read retained child assignment: %w", err)
	}
	active, err := activeDispatchFor(ctx, rec.Admission.Child.ConversationID)
	if err != nil {
		return fmt.Errorf("check child activity: %w", err)
	}
	if active {
		return seam.TypedError{Code: seam.CodeJobDenied, CauseType: seam.RefusalBusy, Message: "The child still has an active turn."}
	}
	return nil
}

// JobDeleted invalidates refusal pages even when an archived child is absent
// from the process-local roster. Its failure facts lived in this envelope.
func (s *Store) JobDeleted(job jobfiles.Job) {
	var rec childOriginRecord
	if json.Unmarshal(job.Body, &rec) != nil {
		return // deletion verification already required a readable body
	}
	parents := make(map[seam.OpaqueID]int64)
	for _, refusal := range rec.CaptureRefusals {
		if refusal.ParentConversationID != "" && refusal.Sequence > parents[refusal.ParentConversationID] {
			parents[refusal.ParentConversationID] = refusal.Sequence
		}
	}
	for parent, sequence := range parents {
		notifyState(seam.StateTopicCaptureRefusals, string(parent), sequence)
	}
}
