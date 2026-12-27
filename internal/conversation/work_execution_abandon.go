package conversation

import (
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// RecordWorkExecutionAbandoned stores the terminal "abandoned" state of enrolled work whose reconcile kept
// failing. The first record of an origin wins (false when one already exists). Once recorded, the origin
// leaves ListWorkExecutions, and ReadWorkExecution and the worker roster show it.
func (s *Store) RecordWorkExecutionAbandoned(rec seam.WorkExecutionAbandoned) bool {
	work.mu.Lock()
	defer work.mu.Unlock()
	if _, exists := work.abandoned[rec.WorkOriginID]; exists {
		return false
	}
	work.abandoned[rec.WorkOriginID] = rec
	return true
}

// WorkExecutionAbandonedOf returns the abandoned record of an origin, if it has one.
func WorkExecutionAbandonedOf(origin seam.OpaqueID) (seam.WorkExecutionAbandoned, bool) {
	work.mu.Lock()
	defer work.mu.Unlock()
	rec, ok := work.abandoned[origin]
	return rec, ok
}

// WorkSequence adds up an origin's invocations and the newest frame sequence of the chat each ran in. It
// changes when the child runs again, by an invocation or by a later turn in its chat, and then a settled
// origin is read again.
func (s *Store) WorkSequence(origin seam.OpaqueID) int64 {
	work.mu.Lock()
	defer work.mu.Unlock()
	var sum int64
	for _, inv := range work.invocations[origin] {
		sum += 1 + journalLatestSequence(string(inv.Invocation.Accepted.ConversationID))
	}
	return sum
}

// applyRosterAbandoned marks a roster row whose enrollment was abandoned. The row keeps the child's own state
// (an abandoned enrollment is not the child's outcome), but its reason and error say the executor gave up.
func applyRosterAbandoned(row *seam.WorkerRosterRow) {
	rec, ok := WorkExecutionAbandonedOf(row.WorkOriginID)
	if !ok {
		return
	}
	row.Reason = "enrollment_abandoned"
	if row.Error == nil {
		row.Error = &seam.TypedError{Code: seam.CodeProtocolUnqualified, Phase: seam.PhaseValidation,
			Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
			Presentation:    seam.PresentationPolicyHold,
			Message:         fmt.Sprintf("Gormlin stopped retrying this worker's status check after %d failed attempts; last cause: %s", rec.Attempts, rec.LastCause),
			UnderlyingCause: seam.UnderlyingCause{Source: "internal/workexecution", Type: "enrollment_abandoned"}}
	}
}
