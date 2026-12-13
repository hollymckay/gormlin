package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ChildStatus holds the exact assignment and the evidence available to its
// caller. Execution contains this process's observations. RetainedResult is
// the newest captured result, including results from an earlier process.
type ChildStatus struct {
	Admission      seam.ChildAdmission
	Execution      seam.WorkExecutionSnapshot
	Sources        seam.ChildOutcomeSourcePage
	RetainedResult *seam.ChildResultObservation
	JobState       string
	Archived       bool
}

// ReadScopedChildStatus qualifies the current caller against the child's
// saved owner. The read needs no mutation capability or live original turn.
func (s *Store) ReadScopedChildStatus(ctx context.Context, operation, standing, origin seam.OpaqueID) (out ChildStatus, err error) {
	started := time.Now()
	decision := "unresolved"
	defer func() {
		log := childLog(s)
		fields := []any{"module", "conversation", "receipt", true, "caller_operation_id", operation,
			"work_origin_id", safeLogID(origin), "decision", decision, "elapsed_ms", time.Since(started).Milliseconds()}
		if err != nil {
			refusalLog(log, err, "conversation.child.status_refused", append(fields, "cause_type", admissionErrorCause(err), "error", err)...)
			return
		}
		log.Info("conversation.child.status_observed", append(fields, "archived", out.Archived,
			"has_invocation", out.Execution.Invocation != nil, "has_retained_result", out.RetainedResult != nil, "job_state", out.JobState)...)
	}()
	if s == nil || s.homes == nil || s.homes.Jobs == nil {
		return out, journalError(seam.CodeRouteUnavailable, "child_status_store", "The child assignment store is unavailable.")
	}
	caller, err := childStatusCaller(ctx, operation, standing)
	if err != nil {
		return out, err
	}
	if !boundedIdentity(string(origin), 512) {
		return out, admissionProtocol("child_status_origin", "A child work origin is required.")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	job, archived, hasBody, err := s.homes.Jobs.ReadRetainedKind(string(origin), childJobKind)
	if jobfiles.IsMissing(err) || (err == nil && !hasBody) {
		decision = "target_missing"
		return out, childStatusOutsideScope()
	}
	if err != nil {
		return out, fmt.Errorf("read child assignment: %w", err)
	}
	var record childOriginRecord
	if err = json.Unmarshal(job.Body, &record); err != nil {
		return out, fmt.Errorf("decode child assignment: %w", err)
	}
	owner := record.Admission.Producer
	if owner.Kind != MessageWorkProducerKind || caller.PrincipalID != owner.PrincipalID || caller.StandingAgentID != owner.StandingAgentID {
		decision = "foreign_parent"
		return out, childStatusOutsideScope()
	}
	decision = "same_parent"
	if caller.ConversationID != owner.ConversationID {
		if _, scopeErr := s.stageChildSuccessorScope(ctx, caller, owner); scopeErr != nil {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			decision = "foreign_parent"
			return out, childStatusOutsideScope()
		}
		decision = "committed_successor"
	}

	out.Admission = record.Admission
	out.Archived, out.JobState = archived, job.State
	out.RetainedResult = latestStateResult(record.Results)
	out.Execution.CurrentTarget = record.Admission.Child
	if !archived && record.RestartSettled == nil {
		if err = s.observeCurrentChildStatus(ctx, &out); err != nil {
			return out, err
		}
	}
	if out.Execution.Invocation == nil {
		// The saved child assignment supplies the first target. A committed
		// child rollover names its successor even after the invocation is gone.
		_, chain, scopeErr := s.retainedDecisionScope(ctx, out.Execution.CurrentTarget)
		if scopeErr != nil {
			return out, scopeErr
		}
		if len(chain) != 0 {
			target := chain[len(chain)-1].Successor
			if target.StandingAgentID != record.Admission.Child.StandingAgentID {
				return out, admissionProtocol("child_status_successor", "The saved child successor belongs to another agent.")
			}
			out.Execution.CurrentTarget = *target
		}
	}

	candidates := make([]seam.ChildOutcomeSource, 0, len(record.Results))
	for _, result := range record.Results {
		source := result.Source
		candidates = append(candidates, seam.ChildOutcomeSource{Key: source.Kind + ":" + string(source.ReceiptID), Source: source})
	}
	if !archived && record.RestartSettled == nil {
		current, sourceErr := joinChildOutcomeCandidates(ctx, origin, "", 26)
		if sourceErr != nil {
			return out, sourceErr
		}
		candidates = append(candidates, current...)
	}
	if out.Execution.Stop != nil {
		candidates = append(candidates, childStopOutcomeSource(out.Execution.Stop))
	}
	out.Sources, err = projectChildOutcomeSources(origin, "", 25, candidates, record.CaptureRefusals)
	return out, err
}

func childStatusCaller(ctx context.Context, operation, standing seam.OpaqueID) (seam.WorkProducerIdentity, error) {
	accepted, origin, err := readAcceptedDispatch(ctx, operation)
	if err != nil {
		return seam.WorkProducerIdentity{}, err
	}
	principal := origin.Endpoint.PrincipalID
	if origin.Work != nil {
		principal = origin.Work.Producer.PrincipalID
		if origin.Endpoint.PrincipalID != "" && origin.Endpoint.PrincipalID != principal {
			return seam.WorkProducerIdentity{}, childStatusOutsideScope()
		}
	}
	process, err := conversationPrincipalID(ctx)
	if err != nil {
		return seam.WorkProducerIdentity{}, err
	}
	if principal == "" || principal != process || standing != accepted.StandingAgentID {
		return seam.WorkProducerIdentity{}, childStatusOutsideScope()
	}
	return seam.WorkProducerIdentity{Kind: MessageWorkProducerKind, ResourceID: operation,
		PrincipalID: principal, ConversationID: accepted.ConversationID, StandingAgentID: standing}, nil
}

func childStatusOutsideScope() error {
	return catalogError(seam.CodeConversationMissing, "child_status_scope", "This conversation has no child with that work origin.")
}

func (s *Store) observeCurrentChildStatus(ctx context.Context, status *ChildStatus) error {
	origin, owner := status.Admission.WorkOriginID, status.Admission.Producer
	work.mu.Lock()
	current, known := work.origins[origin]
	enrolled, hasEnrollment := work.enrollments[origin]
	work.mu.Unlock()
	if !known {
		return nil
	}
	if current.origin.kind != childJobKind || current.producer != owner || hasEnrollment && enrolled.enrollment.Producer != owner {
		return admissionProtocol("child_status_identity", "The current child identity differs from its saved assignment.")
	}
	out := &status.Execution
	out.Enrollment = enrolled.enrollment
	if err := s.readExecutionInvocation(ctx, origin, out); err != nil {
		return err
	}
	if out.Invocation != nil {
		if out.RolloverCommandID == "" || out.RolloverPending {
			target := out.Invocation.Command.Target
			if target.StandingAgentID != status.Admission.Child.StandingAgentID {
				return admissionProtocol("child_status_invocation_owner", "The current invocation belongs to another agent.")
			}
			out.CurrentTarget = target
		}
		return nil
	}

	// There is no invocation to observe yet. Read the exact pre-admission
	// stop or refusal, without waiting for every job's child state to load.
	children, err := s.childStateEntry()
	if err != nil {
		return err
	}
	children.mu.Lock()
	stop, stopped := children.stops[origin]
	children.mu.Unlock()
	if stopped {
		if stop.Producer != owner || stop.Command.ChildWorkOriginID != origin {
			return admissionProtocol("child_status_stop_identity", "The saved stop belongs to another child assignment.")
		}
		out.Stop = &stop
		return nil
	}
	plan, _, err := readExecutionPlan(ctx, origin)
	if err != nil || plan == nil {
		return err
	}
	stored, err := readWorkDecision(ctx, origin, plan.CommandID)
	if isWorkDecisionMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	out.Decision, err = matchWorkDecision(stored.Decision, *plan)
	return err
}
