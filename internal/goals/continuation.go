package goals

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) EvaluateGoalBoundary(ctx context.Context, obs seam.GoalContinuationObservation) (seam.GoalContinuationDecision, error) {
	if obs.GoalID == "" || (obs.BoundaryOperationID == "") == (obs.BoundaryCommandID == "") {
		return seam.GoalContinuationDecision{}, fmt.Errorf("goals: exact goal and exactly one boundary operation or command are required")
	}
	if obs.ObservedAt.IsZero() {
		obs.ObservedAt = time.Now().UTC()
	}
	// One boundary decision per goal at a time: the claim a restart, check-in or Resume makes on a goal's
	// latest decision is taken and recorded under this lock, so it is made once. Other goals do not wait.
	defer s.lockGoal(obs.GoalID, "evaluate_boundary")()
	g, err := s.loadForUpdate(obs.GoalID)
	if err != nil {
		return seam.GoalContinuationDecision{}, err
	}
	// A boundary is one causal event even if progress or a user edit advanced
	// the goal revision before the terminal observer was retried: the first
	// decision for it stands.
	for _, d := range g.body.Decisions {
		if d.BoundaryOperationID == obs.BoundaryOperationID && d.BoundaryCommandID == obs.BoundaryCommandID {
			g.normalizeDecision(&d)
			return d, nil
		}
	}
	// A Stop cancels the goal's turns before it saves Stopped. Those turns ending must not start a
	// continuation or block the goal for being cancelled while the file still reads Active.
	if s.goalStopping(obs.GoalID) {
		s.logEvent("goal continuation boundary skipped", "goal_id", obs.GoalID, "boundary_operation_id", obs.BoundaryOperationID,
			"boundary_command_id", obs.BoundaryCommandID, "cause", "stop_in_flight", "effect", "no continuation; the Stop saves the goal as stopped")
		return stoppingDecision(obs), nil
	}
	if refused, err := s.refuseOvertakenChildWake(g, obs.BoundaryCommandID); err != nil {
		return seam.GoalContinuationDecision{}, err
	} else if refused {
		return seam.GoalContinuationDecision{}, ErrContinuationInactive
	}
	// An asynchronous Resume kickoff must not act on a newer lifecycle or
	// a newer decision. Exact decision replay above remains idempotent.
	if obs.BoundaryCommandID != "" {
		for _, receipt := range g.body.Receipts {
			if receipt.CommandID != obs.BoundaryCommandID || receipt.Action != seam.GoalResume {
				continue
			}
			if g.body.State != seam.GoalActive {
				s.logEvent("goal resume boundary skipped", append(resumeOrderAttrs(g, receipt, -1), "cause", "goal_not_active_after_resume")...)
				return seam.GoalContinuationDecision{}, ErrContinuationInactive
			}
			if receipt.Revision != g.revision() && g.body.StartupResumeReceipt != receipt.ReceiptID {
				// A goal edit moved the revision after Resume. Nothing else would start the goal, so the
				// continuation is decided at the current revision (recorded on the decision below).
				s.logEvent("goal resume boundary at current revision", append(resumeOrderAttrs(g, receipt, -1), "cause", "goal_changed_after_resume",
					"effect", "the continuation is decided at the goal's current revision")...)
			}
			// Ordered by goal revision, never wall time (resume_order.go).
			for i, prior := range g.body.Decisions {
				if decisionFollowsReceipt(prior, receipt) {
					s.logEvent("goal resume boundary skipped", append(resumeOrderAttrs(g, receipt, i), "cause", "later_decision_owns_next_step")...)
					return seam.GoalContinuationDecision{}, ErrContinuationInactive
				}
			}
			break
		}
	}
	// A check-in acts only on a goal that is still parked: a turn or a
	// child's end that got there first has already decided.
	_, _, retrying := providerRetryAt(g)
	if obs.CheckIn {
		if _, parked := parkedSince(g); !parked && !retrying {
			return seam.GoalContinuationDecision{}, ErrContinuationInactive
		}
	}
	// A post-restart continuation acts only on a goal whose latest decision is
	// the interruption a previous process's shutdown recorded: once any
	// decision follows it, the one continuation has been made. A crash's
	// resume (crash_resume.go) is claimed the same way.
	crashRestart := false
	if obs.HostRestart {
		claim, interrupted := hostInterrupted(g, s.epoch)
		s.logRestartClaim(g, claim, interrupted)
		if !interrupted {
			return seam.GoalContinuationDecision{}, ErrContinuationInactive
		}
		crashRestart = claim.Crash
	}
	// Lifecycle and specification come from the latest state. A caller's
	// revision remains an observation, never a stale-write barrier.
	rev := g.revision()
	obs.GoalRevision = rev
	var endedChildren int
	obs.OutstandingChildWork, endedChildren = stillOutstanding(g, obs.OutstandingChildWork)
	original := g.body.Original
	target := seam.GoalTarget{PrincipalID: g.body.PrincipalID, StandingAgentID: g.body.StandingAgentID, Original: original, Current: original,
		SuccessorLinks: []seam.GoalTargetSuccessor{}, ChainState: "original"}
	if s.resolver != nil {
		if resolved, e := s.resolver.ResolveGoalTarget(ctx, target.PrincipalID, target.StandingAgentID, original); e == nil && resolved.PrincipalID == target.PrincipalID && resolved.StandingAgentID == target.StandingAgentID && resolved.Original == original {
			target = resolved
		} else {
			target.ChainState = "unavailable"
			target.ChainReason = "conversation successor chain could not be observed exactly"
			if e != nil {
				target.ChainReason = "the goal's chat could not be read: " + e.Error()
			}
		}
	} else {
		target.ChainState = "unavailable"
		target.ChainReason = "conversation successor reader is not composed"
	}
	if target.SuccessorLinks == nil {
		target.SuccessorLinks = []seam.GoalTargetSuccessor{}
	}
	spec := g.body.Spec
	normalized, err := normalizeBudgetObservations(spec.Budgets, obs.Budgets, obs.ObservedAt.UTC())
	if err != nil {
		return seam.GoalContinuationDecision{}, err
	}
	obs.Budgets = normalized
	decision := seam.GoalContinuationDecision{DecisionID: seam.NewOpaqueID(), GoalID: obs.GoalID, GoalRevision: rev, BoundaryOperationID: obs.BoundaryOperationID,
		BoundaryCommandID: obs.BoundaryCommandID, Outcome: seam.GoalBoundaryContinueReady, Target: target, BudgetObservations: cloneBudgetObservations(obs.Budgets),
		OutstandingDAGRuns: append([]seam.GoalDAGRunObservation(nil), obs.OutstandingDAGRuns...), BootEpoch: s.epoch, RecordedAt: obs.ObservedAt.UTC()}
	if obs.TurnFailure != nil {
		copied := *obs.TurnFailure
		decision.TurnFailure = &copied
	}
	before := g.body.State
	state, blocker := before, g.body.Blocker
	var verdict budgetVerdict
	if blocker == nil {
		blocker = obs.Blocker
	}
	// A transient provider failure waits and retries instead of counting toward
	// repeated_primary_failure; only a run that outlasts the cap blocks.
	transient := blocker == nil && transientProviderFailure(obs.TurnFailure)
	waitFailures, waited := 0, time.Duration(0)
	if transient {
		var giveUp bool
		waitFailures, giveUp, waited = providerWaitPlan(g, obs.ObservedAt)
		if giveUp {
			blocker = providerUnavailableBlocker(obs.TurnFailure)
		}
	}
	if blocker == nil && !transient && obs.TurnFailure != nil && (obs.TurnFailure.Code == "" || obs.TurnFailure.Cause == "") {
		blocker = &seam.GoalBlocker{Kind: "primary_failure_cause_unavailable", Cause: "The goal turn failed, but its error code or cause was not available for comparison."}
	}
	if blocker == nil && !transient && repeatedTurnFailure(g, obs.TurnFailure) {
		blocker = &seam.GoalBlocker{Kind: "repeated_primary_failure", Cause: obs.TurnFailure.Cause}
	}
	switch {
	case state != seam.GoalActive:
		decision.Outcome, decision.Reason = seam.GoalBoundaryNotActive, string(state)
	case obs.OperatorStop:
		// Stop ended only this turn. Park without admitting a continuation;
		// the next chat message or regular idle check-in will continue the goal.
		decision.Outcome, decision.Reason = seam.GoalBoundaryAwaitOperator, "operator_stop"
	case target.ChainState == "unavailable":
		decision.Outcome, decision.Reason = seam.GoalBoundaryCoverageUnavailable, "target_chain_unavailable"
		blocker = &seam.GoalBlocker{Kind: "target_chain_unavailable", Cause: target.ChainReason, MissingCoverage: []string{"controlled compaction successor chain"}}
		state = seam.GoalBlocked
	case blocker != nil:
		decision.Outcome, decision.Reason = seam.GoalBoundaryCoverageUnavailable, blocker.Kind
		state = seam.GoalBlocked
	case transient:
		decision.Outcome, decision.Reason = seam.GoalBoundaryAwaitProvider, seam.GoalBoundaryReasonProviderWait
	case obs.HostShutdown:
		// The host's own shutdown ended the turn: nobody cancelled the goal,
		// so it stays active and the next boot continues it once.
		decision.Outcome, decision.Reason = seam.GoalBoundaryInterruptedByHostShutdown, seam.GoalBoundaryReasonHostShutdown
	default:
		verdict = judgeBudgets(spec.Budgets, obs.Budgets, latestBudgetObservations(g.body.Budgets))
		switch {
		case verdict.exhausted:
			decision.Outcome, decision.Reason = seam.GoalBoundaryNotActive, "budget_exhausted"
			state = seam.GoalBudgetExhausted
		case verdict.blocker != nil:
			decision.Outcome, decision.Reason = seam.GoalBoundaryCoverageUnavailable, verdict.blocker.Kind
			blocker = verdict.blocker
			state = seam.GoalBlocked
		case !obs.CheckIn && !obs.HostRestart && (len(obs.OutstandingChildWork) > 0 || len(obs.OutstandingDAGRuns) > 0):
			decision.Outcome = seam.GoalBoundaryAwaitChildren
		case len(obs.PendingInboxItemIDs) > 0:
			decision.Outcome = seam.GoalBoundaryJoinInbox
			decision.ExistingInboxItems = append([]seam.OpaqueID(nil), obs.PendingInboxItemIDs...)
		default:
			decision.ContinuationCommand = seam.NewOpaqueID()
			if obs.CheckIn {
				decision.Reason = seam.GoalBoundaryReasonCheckIn
				if retrying {
					decision.Reason = seam.GoalBoundaryReasonProviderRetry
				}
			}
			if obs.HostRestart {
				decision.Reason = seam.GoalBoundaryReasonHostRestart
				if crashRestart {
					decision.Reason = seam.GoalBoundaryReasonCrashRestart
				}
			}
		}
	}
	for _, b := range obs.Budgets {
		g.body.Budgets = appendBudgetObservation(g.body.Budgets, b)
	}
	if state != before {
		recordBoundaryState(g, obs, decision, state, blocker)
	}
	ended := s.settleEndedBindings(g, decision, obs.ObservedAt.UTC())
	g.body.Decisions = append(g.body.Decisions, decision)
	if err = s.save(g); err != nil {
		return decision, err
	}
	s.logEndedBindings(decision, ended)
	attrs := []any{"goal_id", obs.GoalID, "goal_revision", g.revision(), "observed_goal_revision", rev,
		"decision_id", decision.DecisionID, "boundary_operation_id", obs.BoundaryOperationID,
		"boundary_command_id", obs.BoundaryCommandID, "outcome", decision.Outcome, "reason", decision.Reason,
		"from_state", before, "state", state, "pending_inbox_count", len(obs.PendingInboxItemIDs),
		"outstanding_child_count", len(obs.OutstandingChildWork), "ended_child_dropped_count", endedChildren,
		"outstanding_dag_run_count", len(obs.OutstandingDAGRuns), "check_in", obs.CheckIn,
		"host_shutdown", obs.HostShutdown, "host_restart", obs.HostRestart}
	if state == seam.GoalBlocked && blocker != nil {
		attrs = append(attrs, "blocker_kind", blocker.Kind, "blocker_cause", blocker.Cause)
	}
	attrs = append(attrs, budgetLogAttrs(spec.Budgets, obs.Budgets, verdict.budget)...)
	logGoalLine(s.log, "goal continuation boundary observed", before, state, attrs...)
	logProviderWait(s.log, decision, obs.TurnFailure, waitFailures, waited)
	return decision, nil
}

// Only a prior primary operation is a previous turn; command boundaries do not reset it.
// Rate limits and server failures continue through the provider's route pacer.
func repeatedTurnFailure(g *goal, current *seam.GoalTurnFailure) bool {
	if current == nil || current.Code == "" || current.Cause == "" {
		return false
	}
	if pacedFailure(current) {
		return false
	}
	for i := len(g.body.Decisions) - 1; i >= 0; i-- {
		prior := g.body.Decisions[i]
		if prior.BoundaryOperationID == "" {
			continue
		}
		return prior.TurnFailure != nil && prior.TurnFailure.Code == current.Code && prior.TurnFailure.Cause == current.Cause
	}
	return false
}

func pacedFailure(f *seam.GoalTurnFailure) bool {
	status, _ := strconv.Atoi(f.ProviderStatus)
	return f.Paced || f.PacingRequired || f.Code == seam.CodeRateLimited || status == 429 || status >= 500 && status <= 599
}

func appendBudgetObservation(list []seam.GoalBudgetObservation, b seam.GoalBudgetObservation) []seam.GoalBudgetObservation {
	for _, old := range list {
		if old.BudgetID == b.BudgetID && old.ObservedAt.Equal(b.ObservedAt) {
			return list
		}
	}
	return append(list, b)
}

// recordBoundaryState commits a system-made lifecycle change as the goal's next
// revision, with a receipt that says the host, not a person, made it.
func recordBoundaryState(g *goal, obs seam.GoalContinuationObservation, d seam.GoalContinuationDecision, state seam.GoalState, blocker *seam.GoalBlocker) {
	g.body.State, g.body.Blocker = state, blocker
	revision := g.commitRevision(d.RecordedAt)
	g.body.Receipts = append(g.body.Receipts, seam.GoalReceipt{ReceiptID: seam.NewOpaqueID(), CommandID: seam.NewOpaqueID(), GoalID: g.id(),
		Revision: revision, State: state, Action: seam.GoalBoundaryAction, Actor: seam.GoalActorSystem, SourceOperation: obs.BoundaryOperationID,
		SourceCommand: obs.BoundaryCommandID, ObservedGoalRevision: obs.GoalRevision, CreatedAt: d.RecordedAt, Cancellation: "not_requested"})
}
