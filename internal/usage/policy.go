package usage

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	policyAllowed       = "allowed"
	policyHeld          = "held"
	policyUnavailable   = "unavailable"
	policyNotConfigured = "not_configured"
	policyOutsideWindow = "outside_window"
	policyUnguarded     = "ungoverned"
)

type occupancy struct {
	occupied, possibleEffect, reserved, held, released int64
}

// existingAttempt refuses a second admission of an attempt id this process
// already holds: provider dispatch must never repeat.
func (s *Store) existingAttempt(ctx context.Context, a seam.UsageAttribution, preparation *seam.PolicyParkPreparation) (bool, error) {
	st, ok, readErr := s.attempts.lookup(a.AttemptID)
	if readErr != nil {
		return true, readErr
	}
	if !ok {
		return false, nil
	}
	v := st.view
	if preparation != nil && v.Outcome == "held" {
		retained := *preparation
		retained.ExistingOnly = true
		if err := s.retainPolicyPark(ctx, v, retained); err != nil {
			return true, err
		}
	}
	// A retained hold answers again as held (a parked boundary replayed). Any
	// other repeat is refused because provider dispatch must never repeat; a
	// caller asking twice is a defect someone has to look at, so it is marked
	// operator-actionable.
	unit := diag.UnitFrom(ctx)
	unit.Set("existing_attempt_outcome", v.Outcome)
	if v.Outcome == "held" {
		unit.SetOutcome(seam.UnitOutcomeHeld)
	} else {
		unit.SetOutcome(seam.UnitOutcomeRefused)
		unit.MarkOperatorActionable()
	}
	if v.PolicyDecision != nil && v.PolicyDecision.Outcome == policyHeld {
		return true, newAdmissionError(typedPolicy(seam.CodeRequestLimit, "The request limit is reached for this connection and period.", "retained_request_limit"), &v, true)
	}
	if v.TimePolicyDecision != nil && v.TimePolicyDecision.Outcome == timePolicyHeld {
		return true, newAdmissionError(typedPolicy(seam.CodeTimeLimit, "The elapsed-time limit is reached for this connection and period.", "retained_elapsed_limit"), &v, true)
	}
	if v.MoneyPolicyDecision != nil && v.MoneyPolicyDecision.Outcome == "held" {
		message := "The estimated-money limit is reached for this connection and period."
		if v.MoneyPolicyDecision.Reason == reasonModelPriceUnavailable {
			message = requestModel(v.Attribution) + " has no published price, so its money ceiling cannot measure it."
		}
		return true, newAdmissionError(typedPolicy(seam.CodeMoneyLimit, message, "retained_money_limit"), &v, true)
	}
	if v.PolicyDecision != nil && v.PolicyDecision.Outcome == policyUnavailable {
		return true, newAdmissionError(typedPolicy(seam.CodePolicyUnavailable, "The request policy decision is retained and provider dispatch is not repeated.", "retained_policy_unavailable"), &v, true)
	}
	return true, newAdmissionError(errors.New("usage attempt already exists; provider dispatch refused"), &v, true)
}

func revisionNumber(r seam.ConfigRevision) (uint64, error) {
	if r.IsZero() {
		return 0, errors.New("configuration revision is missing")
	}
	n, err := strconv.ParseUint(r.String(), 10, 64)
	if err != nil || n == 0 {
		return 0, errors.New("configuration revision is not a positive integer")
	}
	return n, nil
}

func typedPolicy(code seam.Code, message, cause string) error {
	return seam.TypedError{Code: code, Phase: seam.PhaseValidation, Retryability: seam.RetryExplicitPolicyOnly, Fallback: seam.FallbackNever, Resumption: seam.ResumptionManual, Presentation: seam.PresentationUserAction, Message: message, UnderlyingCause: seam.UnderlyingCause{Source: "internal/usage", Type: cause}}
}

// policyCauseType preserves a bounded diagnostic category without logging the
// underlying database/configuration error text.
func policyCauseType(err error) string {
	if err == nil {
		return ""
	}
	for errors.Unwrap(err) != nil {
		err = errors.Unwrap(err)
	}
	if errors.Is(err, context.Canceled) {
		return "context_canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "context_deadline"
	}
	name := reflect.TypeOf(err).String()
	if len(name) > 96 {
		return "other_error"
	}
	return name
}

// continuing: the operation is already running (operationAdmitted), so a
// reached limit admits this request instead of holding it (reachedCeilingAdmits).
func (s *Store) policyDecisionWithAuthorization(ctx context.Context, a seam.UsageAttribution, auth *seam.PolicyAdmissionAuthorization, continuing bool) (seam.RequestPolicyDecision, bool, string, error) {
	now := a.AdmittedAt.UTC()
	d := seam.RequestPolicyDecision{DecisionID: seam.NewOpaqueID(), AttemptID: a.AttemptID, ConfigRevision: a.ConfigRevision, Outcome: policyUnguarded, CreatedAt: now}
	if !s.requirePolicy {
		return d, false, "", nil
	}
	revision, err := revisionNumber(a.ConfigRevision)
	if err != nil {
		d.Outcome = policyUnavailable
		return d, false, "policy_revision_missing", errors.New("configuration revision missing")
	}
	snapshot, err := s.policyConfigAt(ctx, revision)
	if err != nil {
		d.Outcome = policyUnavailable
		return d, false, "policy_snapshot_unavailable", err
	}
	if err := s.validatePolicyAttemptSelection(ctx, snapshot.Config, a, auth); err != nil {
		d.Outcome = policyUnavailable
		return d, false, "binding_scope_unqualified", err
	}
	countRules, _, _, overrideRevisions, authorizationReason := overlayPolicyAuthorization(a, snapshot.Config.RequestLimits, snapshot.Config.TimeLimits, snapshot.Config.MoneyLimits, auth)
	selected, configured, unavailable := selectCountPolicyRule(a, countRules, now)
	if unavailable != "" {
		d.Outcome = policyUnavailable
		if selected != nil {
			d.PolicyID, d.Rule = selected.PolicyID, selected
			d.ConfigRevision = authorizedRuleRevision(overrideRevisions, false, selected.PolicyID, a.ConfigRevision)
		}
		return d, false, unavailable, errors.New(unavailable)
	}
	if selected == nil {
		if authorizationReason != "" {
			d.Outcome = policyUnavailable
			return d, false, authorizationReason, errors.New(authorizationReason)
		}
		if configured {
			d.Outcome = policyOutsideWindow
		} else {
			d.Outcome = policyNotConfigured
		}
		return d, false, "", nil
	}
	d.PolicyID = selected.PolicyID
	d.Rule = selected
	d.ConfigRevision = authorizedRuleRevision(overrideRevisions, false, selected.PolicyID, a.ConfigRevision)
	// A recurring rule counts only its current period (seam.CeilingPeriodAt).
	period := selected.PeriodQuery(now)
	counts := s.countOccupancy(selected.Scope, period.WindowStart, period.WindowEnd)
	d.OccupiedBefore = counts.occupied
	if counts.occupied >= selected.RequestLimit {
		if validSendOnce(auth, authorizationReason) {
			d.Outcome = policyAllowed
			return d, false, "operator_send_once", nil
		}
		if reachedCeilingAdmits(measureRequests, continuing) && authorizationReason == "" {
			d.Outcome = policyAllowed
			return d, false, reasonInFlight, nil
		}
		d.Outcome = policyHeld
		return d, true, "request_limit_reached", typedPolicy(seam.CodeRequestLimit, "The request limit is reached for this connection and period.", "request_limit_reached")
	}
	if authorizationReason != "" {
		d.Outcome = policyUnavailable
		return d, false, authorizationReason, errors.New(authorizationReason)
	}
	d.Outcome = policyAllowed
	return d, false, "", nil
}

// countOccupancy counts, from memory, how the requests of one route (and
// model, for a legacy binding scope) occupy the policy window.
func (s *Store) countOccupancy(scope seam.RequestLimitScope, start, end time.Time) occupancy {
	var out occupancy
	book := s.attempts
	book.mu.RLock()
	defer book.mu.RUnlock()
	for key, d := range book.days {
		if !key.day.Before(end) || !key.day.Add(24*time.Hour).After(start) || !sameScope(d.entries[0].attribution(), scope) {
			continue
		}
		if !key.day.Before(start) && !key.day.Add(24*time.Hour).After(end) {
			out.occupied += int64(len(d.entries))
			out.possibleEffect += d.effects
			continue
		}
		for _, e := range d.entries {
			if !e.Admitted.Before(start) && e.Admitted.Before(end) {
				out.occupied++
				if e.Effect {
					out.possibleEffect++
				}
			}
		}
	}
	for _, st := range book.attempts {
		a := &st.view.Attribution
		if a.AdmittedAt.Before(start) || !a.AdmittedAt.Before(end) {
			continue
		}
		v := st.view
		if !sameScope(v.Attribution, scope) {
			continue
		}
		oldUnavailableHold := v.PolicyDecision != nil && v.PolicyDecision.Outcome == policyUnavailable && !st.reserved && v.Outcome == "held" && v.FinishedAt != nil && !v.NoEffectQualified
		requestHold := v.PolicyDecision != nil && (v.PolicyDecision.Outcome == policyHeld || oldUnavailableHold)
		timeHold := v.TimePolicyDecision != nil && v.TimePolicyDecision.Outcome == timePolicyHeld
		moneyHold := v.MoneyPolicyDecision != nil && v.MoneyPolicyDecision.Outcome == "held"
		if (requestHold || timeHold || moneyHold) && v.EffectAt == nil {
			out.held++
			continue
		}
		if v.EffectAt != nil {
			out.possibleEffect++
		}
		if v.NoEffectQualified && v.EffectAt == nil {
			out.released++
			continue
		}
		if v.EffectAt != nil || v.FinishedAt == nil || !v.NoEffectQualified {
			out.occupied++
		}
		if v.EffectAt == nil && v.FinishedAt == nil {
			out.reserved++
		}
	}
	return out
}
