package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/goalruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Canonical usage is the durable source. This coalesced notification set only
// wakes its accounting consumer; startup reconciliation repairs a missed wake.
type goalUsageObserver struct {
	ctx       context.Context
	cancel    context.CancelFunc
	runtime   *goalruntime.Runtime
	principal seam.OpaqueID
	log       *slog.Logger
	mu        sync.Mutex
	pending   map[seam.OpaqueID]struct{}
	goals     map[seam.OpaqueID]struct{}
	signal    chan struct{}
	done      chan struct{}
	start     sync.Once
	ran       bool
}

func newGoalUsageObserver(parent context.Context, runtime *goalruntime.Runtime, principal seam.OpaqueID, log *slog.Logger) *goalUsageObserver {
	ctx, cancel := context.WithCancel(parent)
	o := &goalUsageObserver{ctx: ctx, cancel: cancel, runtime: runtime, principal: principal, log: log,
		pending: map[seam.OpaqueID]struct{}{}, goals: map[seam.OpaqueID]struct{}{}, signal: make(chan struct{}, 1), done: make(chan struct{})}
	return o
}

// Start begins the observer: boot recovery, then the accounting loop. Composition
// calls it once every reader that recovery asks (the Jobs run reader among them) is
// wired, so recovery never runs against a half-composed host.
func (o *goalUsageObserver) Start() {
	o.start.Do(func() {
		o.mu.Lock()
		o.ran = true
		o.mu.Unlock()
		o.log.Info("goal usage observer starting", "module", "goals", "receipt", true, "after", "jobs run reader wired")
		go o.run()
	})
}

func (o *goalUsageObserver) Notify(_ context.Context, attempt seam.OpaqueID) error {
	if o.ctx.Err() != nil {
		return o.ctx.Err()
	}
	o.mu.Lock()
	o.pending[attempt] = struct{}{}
	o.mu.Unlock()
	select {
	case o.signal <- struct{}{}:
	default:
	}
	return nil
}

// Child-origin settlement can follow the last usage observation. Revisit the
// exact goal after that durable transition instead of waiting for another token.
func (o *goalUsageObserver) NotifyGoal(_ context.Context, goal seam.OpaqueID) {
	if goal == "" || o.ctx.Err() != nil {
		return
	}
	o.mu.Lock()
	o.goals[goal] = struct{}{}
	o.mu.Unlock()
	select {
	case o.signal <- struct{}{}:
	default:
	}
}

func (o *goalUsageObserver) Close() {
	o.cancel()
	o.mu.Lock()
	ran := o.ran
	o.mu.Unlock()
	if ran {
		<-o.done
	}
}

func (o *goalUsageObserver) run() {
	defer close(o.done)
	o.settleStaleCancellations()
	o.reconcileChildAttribution()
	// Only queued work, never a walk of finished goals.
	for cursor := ""; o.ctx.Err() == nil; {
		next, err := o.runtime.ReconcileCompletionAccountingPage(o.ctx, cursor, 25)
		if err != nil {
			if o.ctx.Err() == nil {
				o.log.Warn("goal accounting startup recovery failed", "module", "goals", "cause_type", "completion_accounting_recovery_failed", "cause", err.Error(), "effect", "goal_usage_not_settled_until_next_recovery")
			}
		}
		if next == "" {
			break
		}
		if next == cursor {
			o.log.Error("goal accounting recovery cursor repeated", "module", "goals", "cause_type", "recovery_cursor_repeated", "effect", "completion_accounting_recovery_stopped_early")
			break
		}
		cursor = next
	}
	for {
		select {
		case <-o.ctx.Done():
			return
		case <-o.signal:
			o.mu.Lock()
			batch := o.pending
			goals := o.goals
			o.pending = map[seam.OpaqueID]struct{}{}
			o.goals = map[seam.OpaqueID]struct{}{}
			o.mu.Unlock()
			for attempt := range batch {
				if o.ctx.Err() != nil {
					return
				}
				if err := o.runtime.ObserveUsageAttemptChange(o.ctx, attempt); err != nil && o.ctx.Err() == nil {
					o.log.Warn("goal accounting usage settlement failed", "module", "goals", "attempt_id", attempt, "cause_type", "completion_accounting_observation_failed", "cause", err.Error(), "effect", "goal_usage_not_settled_until_next_change")
				}
			}
			for goal := range goals {
				if o.ctx.Err() != nil {
					return
				}
				if err := o.runtime.ObserveGoalAccountingChange(o.ctx, o.principal, goal); err != nil && o.ctx.Err() == nil {
					o.log.Warn("goal accounting scope settlement failed", "module", "goals", "goal_id", goal, "cause_type", "completion_accounting_observation_failed", "cause", err.Error(), "effect", "goal_usage_not_settled_until_next_change")
				}
			}
		}
	}
}

// settleStaleCancellations gives stop cancellations that an earlier process
// left pending their result; see goalruntime.SettleStaleCancellations.
func (o *goalUsageObserver) settleStaleCancellations() {
	if err := o.runtime.SettleStaleCancellations(o.ctx, o.principal, o.log); err != nil && o.ctx.Err() == nil {
		o.log.Warn("goal stop cancellation settlement failed", "module", "goals", "cause_type", "cancellation_settlement_failed", "cause", err.Error(), "effect", "stopped_goal_cancellation_left_pending")
	}
}

func (o *goalUsageObserver) reconcileChildAttribution() {
	err := o.runtime.ReconcileUsageAttribution(o.ctx, 25)
	counts := o.runtime.LastAttributionRecovery()
	if err != nil {
		if o.ctx.Err() == nil {
			o.log.Warn("goal child usage attribution recovery failed", "module", "goals", "cause_type", "usage_attribution_recovery_failed", "cause", err.Error(), "effect", "child_usage_not_attributed_until_next_recovery",
				"candidates", counts.Candidates, "newly_attributed", counts.NewlyAttributed, "incomplete", counts.Incomplete, "not_attributable", counts.NotAttributable)
		}
		return
	}
	o.log.Info("goal child usage attribution recovery finished", "module", "goals", "receipt", true, "candidates", counts.Candidates, "newly_attributed", counts.NewlyAttributed,
		"already_attributed", counts.AlreadyAttributed, "no_usage_attempts", counts.NoUsageAttempts, "incomplete", counts.Incomplete, "conflict", counts.Conflict, "not_attributable", counts.NotAttributable)
}
