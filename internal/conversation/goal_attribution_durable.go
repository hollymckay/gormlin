package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// readGoalChildAttributionDurable reads a child's attribution source from its
// saved admission (jobs/<origin>.json: producer, parent work origin, child
// conversation) and the child's operation from that conversation's read
// window. Nothing here needs the in-process dispatch or enrollment.
func (s *Store) readGoalChildAttributionDurable(ctx context.Context, parentOperation, childOrigin seam.OpaqueID) (seam.GoalChildWorkSource, error) {
	var out seam.GoalChildWorkSource
	rec, ok, err := s.childOrigin(childOrigin)
	if err != nil {
		return out, err
	}
	adm := rec.Admission
	if !ok || adm.Child.ConversationID == "" {
		return out, producerUnavailable("goal_child_admission_missing")
	}
	files, err := settledFiles(s.transcriptFiles)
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
		"parent_operation_id", parentOperation, "operation_id", op)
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
