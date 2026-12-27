package usage

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

// ObserveLate retains a qualified native thread snapshot after terminal
// publication without reopening the attempt's accounting projection.
func (s *Store) ObserveLate(ctx context.Context, id seam.OpaqueID, o seam.UsageObservation) error {
	return s.observe(ctx, id, o, true)
}

func validateLateObservation(v seam.UsageAttemptView, o seam.UsageObservation) error {
	if o.Scope != "thread_cumulative" {
		return errors.New("late usage scope is not native cumulative")
	}
	if v.NoEffectQualified {
		return errors.New("late usage cannot attach to no-effect attempt")
	}
	if o.ProviderSession == nil || o.ProviderSession.ProviderSessionID == "" || o.ProviderSession.ProviderTurnID == "" {
		return errors.New("late usage provider session/turn incomplete")
	}
	if v.ProviderSession == nil || v.ProviderSession.ProviderSessionID == "" || v.ProviderSession.ProviderTurnID == "" {
		return errors.New("late usage stored session/turn incomplete")
	}
	if o.ProviderSession.ProviderSessionID != v.ProviderSession.ProviderSessionID || o.ProviderSession.ProviderTurnID != v.ProviderSession.ProviderTurnID {
		return errors.New("late usage provider session/turn mismatch")
	}
	return nil
}

// Keep late evidence in the settlement month so clock changes cannot replay it before its request.
func (s *Store) retainLate(st attemptState, o seam.UsageObservation) error {
	v := st.view
	event := seam.NewOpaqueID()
	late := &usagelog.LateObservation{Attempt: v.Attribution.AttemptID, Operation: v.Attribution.OperationID, Event: event, Observation: o}
	if _, err := s.usageLog.Append(usagelog.Line{Kind: usagelog.KindObservation, At: *v.FinishedAt, Late: late}); err != nil {
		return err
	}
	promoted, cause := applyLate(&v, late)
	st.view = v
	s.attempts.put(st)
	s.log.Info("usage: late native evidence retained", "module", "usage", "operation_id", v.Attribution.OperationID, "attempt_id", v.Attribution.AttemptID, "event_id", event, "source", o.Source, "scope", o.Scope, "coverage", v.Coverage, "reason", v.Reason,
		"promoted", promoted, "not_promoted_cause", cause)
	return nil
}

func applyLate(v *seam.UsageAttemptView, late *usagelog.LateObservation) (bool, string) {
	event, o := late.Event, late.Observation
	v.EvidenceCount++
	if v.FirstEvidenceID == "" {
		v.FirstEvidenceID = event
	}
	v.LatestEvidenceID = event
	promoted, cause := promoteLateObservation(*v, o)
	if promoted {
		v.LastObservationID = event
		v.LastSource = o.Source
		v.LastObservedAt = &o.ObservedAt
		v.UsageEvidenceClass = o.EvidenceClass
		v.LastObservation = &o
		if v.Coverage != "complete" {
			v.Coverage = "partial"
		}
	}
	v.Reason = "late_native_usage_retained"
	return promoted, cause
}

// A late event remains evidence even if it cannot become the latest request
// observation. The projection advances only for a complete snapshot of the
// same native turn with nondecreasing thread counters. Newer means arrived
// later: events are applied one at a time in arrival order (Store.opMu), so a
// clock step back between two snapshots does not drop the later one; the
// counters, not the timestamps, catch a stale snapshot.
func promoteLateObservation(v seam.UsageAttemptView, next seam.UsageObservation) (bool, string) {
	if !next.Complete || next.ProviderSession == nil || next.ProviderSession.ProviderSessionID == "" ||
		next.ProviderSession.ProviderTurnID == "" || next.ObservedAt.IsZero() {
		return false, "late_snapshot_incomplete"
	}
	previous := v.LastObservation
	if previous == nil {
		return true, ""
	}
	if previous.Scope != next.Scope || previous.Source != next.Source ||
		previous.ProviderSession == nil ||
		previous.ProviderSession.ProviderSessionID != next.ProviderSession.ProviderSessionID ||
		previous.ProviderSession.ProviderTurnID != next.ProviderSession.ProviderTurnID {
		return false, "late_snapshot_other_turn"
	}
	if !monotonic(previous.Counters, next.Counters) {
		return false, "late_snapshot_counters_decreased"
	}
	return true, ""
}

var _ seam.LateUsageWriter = (*Store)(nil)
