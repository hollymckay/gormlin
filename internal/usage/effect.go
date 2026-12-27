package usage

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

func (s *Store) MarkEffect(ctx context.Context, id seam.OpaqueID, e seam.UsageEffect) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	st, err := s.load(id)
	if err != nil {
		return err
	}
	v := st.view
	if err := s.guardPolicyEffect(ctx, v); err != nil {
		return refusedBeforeEffect(v, err)
	}
	if v.EffectAt != nil {
		return errors.New("usage attempt effect already reserved")
	}
	if v.FinishedAt != nil {
		return errors.New("usage attempt is already terminal")
	}
	if v.PolicyDecision != nil {
		unconfirmedReservation := v.PolicyDecision.Outcome == policyUnavailable && v.Outcome == "admitted" && v.FinishedAt == nil && !v.NoEffectQualified
		if v.PolicyDecision.Outcome == policyHeld || (v.PolicyDecision.Outcome == policyUnavailable && !unconfirmedReservation) || v.NoEffectQualified {
			return errors.New("usage attempt policy does not permit provider effect")
		}
		outcome := v.PolicyDecision.Outcome
		active := !st.effectMarked && !st.released &&
			(outcome != policyHeld && outcome != policyUnavailable || (outcome == policyUnavailable && st.reserved))
		if !active {
			return errors.New("usage attempt policy reservation is no longer active")
		}
		st.effectMarked = true
	}
	if e.ObservedAt.IsZero() {
		e.ObservedAt = time.Now().UTC()
	}
	v.EffectAt = &e.ObservedAt
	v.Outcome = "effect_attempted"
	v.ObservedDestination = e.ObservedDestination
	if e.ProviderSession != nil {
		v.ProviderSession = e.ProviderSession
	}
	if e.NativeContinuation != nil {
		if err := validateNativeContinuation(v.Attribution, *e.NativeContinuation, e.ProviderSession); err != nil {
			return err
		}
		decision := *e.NativeContinuation
		v.NativeContinuation = &decision
	}
	if baseline := s.nativeBaseline(v); baseline != nil {
		st.baseline = baseline
	}
	st.view = v
	s.attempts.put(st)
	return nil
}

// nativeBaseline is the thread's lifetime counters before this request: zero
// for a new or imported thread, and for a resumed one the end counters of the
// latest completed request of the same thread, account, route and credential,
// whatever model it ran (a model change continues the same thread).
func (s *Store) nativeBaseline(v seam.UsageAttemptView) *seam.UsageCounters {
	a := v.Attribution
	mode, sourceReceipt := a.NativeContextMode, a.SourceReceiptID
	if v.NativeContinuation != nil {
		mode, sourceReceipt = v.NativeContinuation.Mode, v.NativeContinuation.SourceReceipt
	}
	if mode == "" {
		return nil
	}
	if mode == seam.ContinuationEmpty || mode == seam.ContinuationImport {
		return zeroCounters()
	}
	if sourceReceipt == "" || v.ProviderSession == nil {
		return nil
	}
	prior := s.attempts.matching(func(p *attemptState) bool {
		pv := p.view
		return p.cumulative != nil && pv.Attribution.AttemptID != a.AttemptID && pv.Coverage == "complete" &&
			pv.Outcome == "completed" && pv.FinishedAt != nil && pv.ProviderSession != nil &&
			pv.ProviderSession.ProviderSessionID == v.ProviderSession.ProviderSessionID &&
			pv.Attribution.CredentialSource == a.CredentialSource &&
			seam.SameNativeThreadOwner(pv.Attribution.SelectedBinding, a.SelectedBinding)
	})
	if len(prior) == 0 {
		return nil
	}
	total := *prior[0].cumulative
	return &total
}

// FinishAttempt publishes settlement even if the usage line could not be saved.
func (s *Store) FinishAttempt(ctx context.Context, id seam.OpaqueID, result seam.UsageAttemptResult) (err error) {
	ctx, unit := s.startSettleUnit(ctx, id)
	defer unit.End(&err)
	s.opMu.Lock()
	err = s.finish(ctx, id, result)
	s.opMu.Unlock()
	var gap *usagelog.StagingError
	if err == nil || errors.As(err, &gap) {
		s.notifyAttemptChange(ctx, id)
	}
	return err
}

func (s *Store) finish(ctx context.Context, id seam.OpaqueID, result seam.UsageAttemptResult) error {
	st, err := s.load(id)
	if err != nil {
		return err
	}
	v := st.view
	unit := diag.UnitFrom(ctx)
	recordRetained(unit, st)
	if v.FinishedAt != nil {
		if v.Outcome != result.Outcome || v.NoEffectQualified != result.NoEffectQualified {
			return errors.New("usage terminal result conflicts with retained outcome")
		}
		unit.SetOutcome(seam.UnitOutcomeNoop) // already settled with the same result
		return nil
	}
	if result.NoEffectQualified && v.EffectAt != nil {
		return errors.New("usage no-effect qualification conflicts with reserved effect")
	}
	if result.NoEffectQualified && v.EffectAt == nil {
		if err := releasePolicy(&st); err != nil {
			return err
		}
		v.NoEffectQualified = true
	}
	if result.FinishedAt.IsZero() {
		result.FinishedAt = time.Now().UTC()
	}
	v.FinishedAt = &result.FinishedAt
	v.Outcome = result.Outcome
	v.StopReason = result.StopReason
	if result.Reason != "" {
		v.Reason = result.Reason
	}
	known := hasCounters(v.Counters) || (v.LastObservation != nil && (hasCounters(v.LastObservation.Counters) || (v.LastObservation.Last != nil && hasCounters(*v.LastObservation.Last))))
	finalCounts := v.LastObservation != nil && v.LastObservation.Complete && v.Counters.InputTokens != nil && v.Counters.OutputTokens != nil && v.Counters.TotalTokens != nil && v.Reason != "native_baseline_unavailable" && v.Reason != "native_counter_reset"
	providerFinal := false
	if !known && v.EffectAt != nil && result.HostEstimate != nil {
		s.applyHostEstimate(&v, *result.HostEstimate)
	} else if !known {
		v.Coverage = "unavailable" // the provider reported no usage counters
		if v.EffectAt == nil {
			if v.NoEffectQualified {
				v.Reason = "adapter_preflight_no_effect"
			} else {
				v.Reason = "no_effect_unconfirmed"
			}
		}
	} else if result.Outcome == "completed" && finalCounts {
		v.Coverage = "complete"
		v.Reason = ""
	} else if finalCounts && result.Reason == "" && providerFinalObservation(v.LastObservation) {
		// The provider's own final count for a turn that failed or that
		// Gormlin rejected: the billed tokens are known, so cost and limits
		// are whole. The attempt keeps its outcome and named reason.
		v.Coverage, providerFinal = "complete", true
	} else {
		v.Coverage = "partial"
	}
	st.view = v
	written := false
	recordSettlement(unit, st, providerFinal)
	effect := seam.EffectNone // a no-effect request writes no usage-log line
	if !v.NoEffectQualified {
		stop := unit.Stage("valuation")
		cost := s.costOf(ctx, v)
		stop()
		unit.Set("cost_known", cost != nil)
		unit.Set("ledger_path", usagelog.Path(*v.FinishedAt))
		stop = unit.Stage("ledger_append")
		written, err = s.usageLog.Append(lineFor(st, cost))
		stop()
		// The provider has already billed the request, so a staging gap still counts against the budget.
		var gap *usagelog.StagingError
		if err != nil && !errors.As(err, &gap) {
			return err
		}
		s.budgetFinished(ctx, v)
		if written {
			effect = seam.EffectCommitted
		} else {
			effect = seam.EffectUnknown
		}
	}
	s.attempts.put(st)
	unit.Set("line_written", written)
	unit.SetEffect(effect)
	unit.SetOutcome(seam.UnitOutcomeCompleted)
	return err
}

// providerFinalObservation reports an adapter's assertion that a request's
// counters are the provider's final count even though the turn did not
// complete. Only the OpenAI Responses adapter emits the provider_final reason
// (internal/provider/openai/responses_usage.go); Anthropic and Chat
// Completions reasons never carry that prefix.
func providerFinalObservation(o *seam.UsageObservation) bool {
	return o != nil && o.Scope == "request_cumulative" && strings.HasPrefix(o.Reason, "provider_final;")
}

// releasePolicy frees the request-count slot of a request that never reached
// the provider.
func releasePolicy(st *attemptState) error {
	v := st.view
	if v.PolicyDecision == nil {
		return nil
	}
	unconfirmedReservation := v.PolicyDecision.Outcome == policyUnavailable && v.Outcome == "admitted" && v.FinishedAt == nil && !v.NoEffectQualified
	if v.PolicyDecision.Outcome != policyAllowed && !unconfirmedReservation {
		return nil
	}
	if st.effectMarked {
		return errors.New("usage attempt effect was already reserved")
	}
	if st.released || !st.reserved {
		return nil
	}
	st.reserved, st.released = false, true
	return nil
}
