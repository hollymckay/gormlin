package conversation

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const workExecutionEnrollAction = "work-execution-enroll"

// canonicalExecutionEnroll validates an enrollment request and returns the
// canonical command body.
func canonicalExecutionEnroll(c seam.WorkExecutionEnroll) ([]byte, error) {
	if !boundedIdentity(string(c.WorkOriginID), 512) || c.ProducerRevision <= 0 || c.ExpectedConfigRevision == 0 || c.ExpectedConfigRevision > uint64(^uint64(0)>>1) {
		return nil, admissionProtocol("execution_shape", "The enrollment coordinates are invalid.")
	}
	body, err := json.Marshal(struct {
		Action  string                   `json:"action"`
		Command seam.WorkExecutionEnroll `json:"command"`
	}{workExecutionEnrollAction, c})
	if err != nil || len(body) > seam.MaxWorkCommandBytes {
		return nil, admissionProtocol("execution_bounds", "The enrollment exceeds its bound.")
	}
	return body, nil
}

// validateExecutionPlanShape rejects a plan with unusable identities or coordinates.
func validateExecutionPlanShape(c seam.WorkDispatchCommand) error {
	for _, id := range []seam.OpaqueID{c.CommandID, c.WorkOriginID, c.Target.ConversationID, c.Target.StandingAgentID, c.Target.HeadID} {
		if !boundedIdentity(string(id), 512) {
			return admissionProtocol("execution_plan_identity", "The plan identity is invalid.")
		}
	}
	if c.ProducerRevision <= 0 || c.ExpectedConfigRevision == 0 || c.ExpectedConfigRevision > uint64(^uint64(0)>>1) || c.Target.Generation < 0 {
		return admissionProtocol("execution_plan_shape", "The plan coordinates are invalid.")
	}
	return nil
}

func isWorkInvocationMissing(err error) bool {
	var t seam.TypedError
	return errors.As(err, &t) && t.UnderlyingCause.Type == "work_invocation_missing"
}

func (s *Store) readExecutionEnrollment(origin seam.OpaqueID) (out seam.WorkExecutionEnrollment, err error) {
	if _, err := s.workOriginForRead(origin); err != nil {
		return out, err
	}
	work.mu.Lock()
	entry, ok := work.enrollments[origin]
	work.mu.Unlock()
	if !ok {
		return out, conversationMissing("execution_enrollment_missing")
	}
	return entry.enrollment, nil
}

// readExecutionPlan returns the newest plan of an origin and its sequence.
func readExecutionPlan(_ context.Context, origin seam.OpaqueID) (*seam.WorkDispatchCommand, int64, error) {
	work.mu.Lock()
	defer work.mu.Unlock()
	plans := work.plans[origin]
	if len(plans) == 0 {
		return nil, 0, nil
	}
	cmd := plans[len(plans)-1]
	return &cmd, int64(len(plans)), nil
}

func (s *Store) checkedExecutionDecision(ctx context.Context, p *WorkProducer, plan *seam.WorkDispatchCommand) (*seam.WorkAdmissionDecision, error) {
	if plan == nil {
		return nil, nil
	}
	return (&WorkDispatch{store: s, producer: p, command: *plan}).checkedDecision(ctx)
}
