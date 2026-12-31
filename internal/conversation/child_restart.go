package conversation

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// childSourceRestart is the outcome source of a child that was unfinished when
// Gormlin stopped. Its durable fact is the child's assignment job, which boot
// has already marked interrupted with the cause.
const childSourceRestart = "restart_interrupted"

// restartSourceRefPrefix starts the inbox source reference of a child result
// published to its parent.
const restartSourceRefPrefix = "child result "

// ChildResultSettled reports whether this process owes the result no delivery
// to its parent (childPublicationSettled), or it was recorded without a wake.
func (s *Store) ChildResultSettled(id seam.OpaqueID) bool {
	st, err := s.children()
	if err != nil {
		return false
	}
	st.mu.Lock()
	_, known := st.results[id]
	settled := childPublicationSettled(st, id)
	quiet, exists := st.quiet[id]
	st.mu.Unlock()
	if !known {
		_, _, found, err := s.coldResult(id)
		if err != nil {
			childLog(s).Warn("conversation.child.settlement_read_failed", "module", "conversation", "result_id", id, "cause", err.Error())
			return false
		}
		return found
	}
	return settled || exists && !quiet.HookPending
}

// ChildOriginWaiting counts what a child origin still has to deliver to its parent: captured results that are
// not settled or quiet, plus one while its job is still running or held. Zero means nothing is waiting, so a
// parent that cannot be read costs the origin nothing.
func (s *Store) ChildOriginWaiting(origin seam.OpaqueID) int {
	st, err := s.children()
	if err != nil {
		return 1
	}
	waiting := 0
	st.mu.Lock()
	for _, obs := range st.results {
		if obs.ChildWorkOriginID != origin || obs.Source.Kind == childSourceNativeAbandon || obs.Source.Kind == childSourceOrdinaryAbandon {
			continue
		}
		if childPublicationSettled(st, obs.ResultID) {
			continue
		}
		if quiet, ok := st.quiet[obs.ResultID]; ok && !quiet.HookPending {
			continue
		}
		waiting++
	}
	st.mu.Unlock()
	if job, readErr := s.homes.Jobs.Read(string(origin)); readErr != nil || job.State == jobfiles.StateRunning || job.State == jobfiles.StateHeld {
		waiting++
	}
	return waiting
}

// RestartSource is the outcome source of an interrupted child.
func RestartSource(adm seam.ChildAdmission) seam.ChildResultSource {
	return seam.ChildResultSource{Kind: childSourceRestart, OperationID: adm.OperationID, ReceiptID: adm.WorkOriginID}
}

func resolveRestartInterrupted(_ context.Context, producer *WorkProducer, out *seam.ChildResultObservation) error {
	job, err := producer.store.homes.Jobs.Read(string(out.ChildWorkOriginID))
	if err != nil {
		return fmt.Errorf("conversation: reading child assignment job %s: %w", out.ChildWorkOriginID, err)
	}
	if job.State != jobfiles.StateInterrupted {
		return admissionProtocol("child_restart_not_interrupted", "The child's assignment job is not interrupted, so there is no restart outcome to capture.")
	}
	out.Outcome, out.SourceObservedAt = seam.OutcomeInterrupted, job.UpdatedAt
	out.Error = &seam.TypedError{Code: seam.CodeUnsafeRetry, Phase: seam.PhaseProvider,
		Retryability: seam.RetryExplicitPolicyOnly, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionManual, Presentation: seam.PresentationUserAction,
		Message:         "Gormlin stopped before this child finished and did not resume it. " + job.Cause + " Anything it did before the stop stays done; start it again as a new task if the work is still wanted.",
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/conversation.child_restart", Type: "gormlin_restarted_child_unfinished"}}
	return nil
}
