package conversation

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// refuseRetainedChildSourceDeletion refuses deleting a conversation a child
// job is still running or held in. Nothing else about a child job keeps a
// conversation: a finished child's history goes with the conversation it was
// written in.
func (s *Store) refuseRetainedChildSourceDeletion(ctx context.Context, target seam.OpaqueID) error {
	if s.homes == nil || s.homes.Jobs == nil {
		return nil
	}
	var busy bool
	_, _, err := s.homes.Jobs.ScanRetainedKind(ctx, childJobKind, func(e jobfiles.RetainedEntry) error {
		if e.Problem != "" {
			slog.Default().Warn("conversation delete: a child job file could not be read; it is passed over", "module", string(seam.ModuleConversation),
				"conversation_id", target, "job_id", e.ID, "problem", e.Problem, "cause", causeText(e.Err))
			return nil
		}
		if e.Job.State != jobfiles.StateRunning && e.Job.State != jobfiles.StateHeld {
			return nil
		}
		var rec childOriginRecord
		if json.Unmarshal(e.Job.Body, &rec) == nil && rec.Admission.Child.ConversationID == target {
			busy = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if busy {
		return catalogError(seam.CodeConversationBusy, "child_source_work_active", "A child job is still active in this conversation. Stop it or let it finish before deleting the conversation.")
	}
	return nil
}

func causeText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
