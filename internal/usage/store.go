// Package usage accounts for provider requests. Finished requests are lines of
// the usage log (usage/<YYYY-MM>.jsonl); everything else (running requests,
// admission holds, totals, ceilings, graphs) is computed in memory from that
// log and ends with the process.
package usage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

type Store struct {
	usageLog *usagelog.Log
	log      *slog.Logger
	// opMu serializes every mutation, so there is one writer.
	opMu             *sync.Mutex
	attempts         *book
	budget           *budgetTotals
	requirePolicy    bool
	attemptObserver  seam.UsageAttemptChangeObserver
	usageSink        atomic.Pointer[usageSinkBox]
	timeActivity     seam.UsageAttemptActivity
	policyParkWriter func(context.Context, seam.UsageAttemptView, seam.PolicyParkPreparation) error
	policyAdmission  *PolicyAdmissionAuthority
	policyConfig     func(context.Context, uint64) (config.Snapshot, error)
	priceBasis       func() (uint64, bool)
	priceChanged     func(uint64, seam.UsageBindingMetadata, seam.OpaqueID, seam.OpaqueID) bool
	sumsMu           sync.Mutex
	spend            map[seam.MoneyPolicyQuery]priorSpend
	plans            map[seam.OpaqueID]priorPlan
	moneyValuator    func(context.Context, []seam.UsageAttemptView) (seam.UsageValuationReply, error)
	moneyQuoter      func(context.Context, seam.UsageAttemptView) (seam.PricingEstimate, string)
	// unpricedWarned: the models and lanes already warned as held without a
	// price (noteMoneyPrice). Guarded by opMu.
	unpricedWarned map[unpricedLane]bool
}

// RequirePolicy enables opted-in limit checks. Isolated callers stay
// explicitly ungoverned until the host opts in.
func (s *Store) RequirePolicy() { s.requirePolicy = true }

// NewStore loads usage sums and line positions. A missing or unreadable file is
// logged with its cause and skipped; the store always starts. l
// supplies the data root's usage log.
func NewStore(l *homes.Homes, log *slog.Logger) *Store {
	if log == nil {
		log = slog.Default()
	}
	usageLog := l.Usage
	s := &Store{usageLog: usageLog, opMu: &usageLog.RequestMu, log: log}
	replayStarted := time.Now()
	lines, coverage := s.replay(l.Files)
	seedStarted := time.Now()
	s.seedBudget(coverage)
	log.Info("usage: log loaded", "module", "usage", "path", "usage", "requests", lines,
		"replay_ms", seedStarted.Sub(replayStarted).Milliseconds(), "budget_seed_ms", time.Since(seedStarted).Milliseconds())
	return s
}

func (s *Store) BeginAttempt(ctx context.Context, a seam.UsageAttribution) error {
	return s.beginAttempt(ctx, a, nil)
}

func (s *Store) beginAttempt(ctx context.Context, a seam.UsageAttribution, preparation *seam.PolicyParkPreparation) (err error) {
	a = cloneUsageData(a)
	ctx, unit := s.startAdmitUnit(ctx, a)
	defer unit.End(&err)
	unit.Set("prepared", preparation != nil)
	if a.AttemptID == "" || a.OperationID == "" || a.SelectedBinding.AccountID == "" || a.AdmittedAt.IsZero() {
		return errors.New("usage attribution identity incomplete")
	}
	if a.Metadata.VendorID == "" || a.Metadata.BillingLaneID == "" || a.Metadata.IntendedClass == "" {
		return errors.New("usage requires exact accepted vendor and billing intent")
	}
	// Only the last pass's policy fields reach the event (unit_admit_eval.go).
	// This defer runs before unit.End.
	var pass *admitEval
	defer func() { pass.apply(unit) }()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		passCtx, eval := withAdmitEval(ctx)
		pass = eval
		moneyObservation, err := s.preflightMoneyAdmission(passCtx, a, preparation)
		if err != nil {
			return err
		}
		s.opMu.Lock()
		err = s.admitCapturedAttempt(passCtx, a, preparation, moneyObservation)
		s.opMu.Unlock()
		if !errors.Is(err, errMoneyAdmissionChanged) {
			return err
		}
		unit.Count("money_recaptures", 1)
		// Relevant evidence, rules or authorization changed while pricing.
		// Recapture without holding the writer; no grant/slot was consumed.
	}
}

// admitCapturedAttempt runs under opMu. Prepare qualifies but does not consume
// consent; Finalize is reached only after money evidence requalification.
func (s *Store) admitCapturedAttempt(ctx context.Context, a seam.UsageAttribution, preparation *seam.PolicyParkPreparation, moneyObservation *moneyAdmissionObservation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	unit := diag.UnitFrom(ctx)
	if exists, err := s.existingAttempt(ctx, a, preparation); exists {
		return err
	}
	authorization, err := s.preparePolicyAdmission(ctx, a, preparation)
	if err != nil {
		return err
	}
	continuing := s.attempts.operationAdmitted(a.OperationID)
	decision, requestHeld, reason, policyErr := s.policyDecisionWithAuthorization(ctx, a, authorization, continuing)
	timeDecision, timeHeld, timeErr := s.timePolicyDecisionWithAuthorization(ctx, a, authorization, continuing)
	if timeErr != nil && !timeHeld {
		return timeErr
	}
	moneyDecision, moneyHeld, moneyErr := s.moneyPolicyDecision(ctx, a, authorization, moneyObservation, continuing)
	if moneyErr != nil && !moneyHeld {
		return moneyErr
	}
	held := requestHeld || timeHeld || moneyHeld
	countReason := reason
	admissionReason := countReason
	if timeHeld {
		admissionReason = "elapsed_time_limit_reached"
	}
	if moneyHeld {
		admissionReason = "estimated_money_limit_reached"
		if moneyReason(moneyDecision) == reasonModelPriceUnavailable {
			admissionReason = reasonModelPriceUnavailable
		}
	}
	rec := admitRecorderFrom(ctx)
	recordRequestAdmission(rec, a, decision, countReason, admissionReason, requestHeld, held, continuing,
		admissionCeilingRule(continuing, requestHeld, timeHeld, moneyHeld, countReason, timeReason(timeDecision), moneyReason(moneyDecision)), policyErr)
	recordMoneySummary(rec, moneyDecision)
	if timeDecision == nil {
		rec.Set("time_policy_outcome", "not_evaluated")
	}
	v := seam.UsageAttemptView{Attribution: a, Outcome: "admitted", Coverage: "pending", Reason: "no_provider_usage_observed", UsageEvidenceClass: "pending", ProviderSession: a.ProviderSession, PolicyDecision: &decision, TimePolicyDecision: timeDecision}
	v.PolicyAuthorization = authorization
	v.MoneyPolicyDecision = moneyDecision
	if held {
		finished := a.AdmittedAt
		v.FinishedAt = &finished
		v.NoEffectQualified = true
		v.Outcome = "held"
		v.Reason = admissionReason
	}
	st := attemptState{view: v, reserved: !held && (decision.Outcome == policyAllowed || decision.Outcome == policyUnavailable)}
	if err := ctx.Err(); err != nil {
		return err
	}
	if preparation != nil && s.policyAdmission != nil {
		if err := s.finalizePolicyAdmission(ctx, v, *preparation); err != nil {
			return err
		}
	} else if held && preparation != nil {
		if err := s.retainPolicyPark(ctx, v, *preparation); err != nil {
			return err
		}
	}
	s.attempts.put(st)
	if held && preparation != nil {
		rec.Set("park_checkpoint_phase", preparation.Checkpoint.Phase)
	}
	if !held {
		s.warnPolicyUnavailableContinued(a, decision, countReason, policyErr, timeDecision, moneyDecision)
	}
	admitted(unit, held)
	if held {
		holdErr := policyErr
		if timeHeld {
			holdErr = timeErr
		}
		if moneyHeld {
			holdErr = moneyErr
		}
		if holdErr != nil {
			return newAdmissionError(holdErr, &v, true)
		}
	}
	return nil
}

// load returns the attempt or an error naming it.
func (s *Store) load(id seam.OpaqueID) (attemptState, error) {
	st, ok, err := s.attempts.lookup(id)
	if err != nil {
		return attemptState{}, err
	}
	if !ok {
		return attemptState{}, fmt.Errorf("usage attempt %s is not known to this process", id)
	}
	return st, nil
}

var _ seam.UsageWriter = (*Store)(nil)
var _ seam.UsageReader = (*Store)(nil)
