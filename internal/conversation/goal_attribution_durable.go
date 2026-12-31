package conversation

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// readGoalChildAttributionDurable reads a child's attribution source from its
// saved admission (jobs/<origin>.json: producer, parent work origin, child
// conversation) and the child's operation from that conversation's read
// window. Nothing here needs the in-process dispatch or enrollment.
func (s *Store) readGoalChildAttributionDurable(ctx context.Context, parentOperation, childOrigin seam.OpaqueID) (seam.GoalChildWorkSource, error) {
	var out seam.GoalChildWorkSource
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if s == nil || s.homes == nil || s.homes.Jobs == nil {
		return out, producerUnavailable("goal_child_store_unavailable")
	}
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return out, err
	}
	if err = checkPendingChildCaptureOrigin(root, childOrigin); err != nil {
		return out, err
	}
	// Finished assignments need not be resident. Check the exact active,
	// flat archive and monthly archive locations, never the worker roster.
	job, archived, err := s.homes.Jobs.ReadRetainedKindExact(childJobKind, string(childOrigin))
	if errors.Is(err, jobfiles.ErrRetainedEnvelopeMissing) {
		return out, producerUnavailable("goal_child_admission_missing")
	}
	if err != nil {
		return out, err
	}
	if err = checkPendingChildCaptureOrigin(root, childOrigin); err != nil {
		return out, err
	}
	var rec struct {
		Admission seam.ChildAdmission `json:"admission"`
	}
	if err := json.Unmarshal(job.Body, &rec); err != nil {
		return out, err
	}
	adm := rec.Admission
	if adm.WorkOriginID != childOrigin || adm.Child.ConversationID == "" || adm.Producer.Kind == MessageWorkProducerKind && adm.Producer.ResourceID != parentOperation {
		return out, producerUnavailable("goal_child_admission_mismatch")
	}
	files, err := s.archiveTranscriptView(adm.Child.ConversationID)
	if err != nil {
		return out, err
	}
	op, err := files.goalChildInvocation(ctx, adm)
	if err != nil {
		return out, err
	}
	parentOrigin := seam.OpaqueID("")
	if adm.ParentWorkOriginID != nil {
		parentOrigin = *adm.ParentWorkOriginID
	}
	s.log.Debug("conversation.goal.child_source_from_files", "module", "conversation", "work_origin_id", childOrigin,
		"parent_operation_id", parentOperation, "operation_id", op, "archived", archived)
	return seam.GoalChildWorkSource{WorkOriginID: childOrigin, ParentOperationID: parentOperation, ParentWorkOriginID: parentOrigin,
		OperationID: op, PrincipalID: adm.Producer.PrincipalID, ProducerStandingAgentID: adm.Producer.StandingAgentID,
		ConversationID: adm.Child.ConversationID, Target: adm.Child, OriginKind: "child"}, nil
}

// SetDAGRunCallerReader lets the Store ask the Jobs store which operation
// submitted a run. Composition sets it once.
func (s *Store) SetDAGRunCallerReader(read func(context.Context, seam.OpaqueID) (seam.OpaqueID, error)) {
	if s != nil {
		s.dagRunCaller = read
	}
}
