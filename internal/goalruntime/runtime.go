package goalruntime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type Canceler interface {
	Cancel(context.Context, seam.OpaqueID) (seam.CancelOutcome, error)
}

type UsageAttemptReader interface {
	AttemptsByID(context.Context, []seam.OpaqueID) ([]seam.UsageAttemptView, error)
}

type UsageOperationAttemptReader interface {
	AttemptsByOperation(context.Context, seam.OpaqueID) ([]seam.UsageAttemptView, error)
}

type Runtime struct {
	store                    *goals.Store
	tally                    attributionTally
	cancel                   Canceler
	usage                    UsageAttemptReader
	usageOperations          UsageOperationAttemptReader
	childAttributionReader   seam.GoalChildAttributionSourceReader
	dagRunReader             seam.GoalDAGRunReader
	valuator                 seam.UsageValuator
	operationStateReader     seam.GoalOperationStateReader
	accountingChangeObserver func(context.Context, seam.OpaqueID)
	stopChildren             func(context.Context, seam.OpaqueID, []seam.GoalChildOriginReference) error
	cancelJob                ChildJobCanceller
	stopRun                  DAGRunStopper
	stopEffectsContext       func(context.Context) (context.Context, func())
	kickoff                  func(context.Context, seam.GoalReceipt, seam.GoalCommandContext) error
	runs                     seam.GoalRunLister
	tag                      jobTagDeps
	retryChildJobs           func()
	counterFaults            sync.Map // request ids whose cache-read count fault was reported
	nonGoalDAGChildren       sync.Map // exact worker admissions whose run had no submission goal
}

// SetRunLister connects the Jobs run list shown on goal views.
func (r *Runtime) SetRunLister(lister seam.GoalRunLister) {
	if r != nil {
		r.runs = lister
	}
}

func New(store *goals.Store, cancel Canceler) *Runtime { return &Runtime{store: store, cancel: cancel} }
func (r *Runtime) SetCanceler(cancel Canceler) {
	if r != nil {
		r.cancel = cancel
	}
}

func (r *Runtime) SetUsageReader(reader UsageAttemptReader) {
	if r != nil {
		r.usage = reader
		r.usageOperations, _ = reader.(UsageOperationAttemptReader)
	}
}

func (r *Runtime) SetGoalChildAttributionSourceReader(reader seam.GoalChildAttributionSourceReader) {
	if r != nil {
		r.childAttributionReader = reader
	}
}

func (r *Runtime) SetGoalDAGRunReader(reader seam.GoalDAGRunReader) {
	if r != nil {
		r.dagRunReader = reader
		if lister, ok := reader.(seam.GoalRunLister); ok {
			r.runs = lister
		}
		r.tag.runs, _ = reader.(seam.GoalRunTagger)
	}
}

// SetValuator composes exact immutable price valuation for goal accounting.
func (r *Runtime) SetValuator(valuator seam.UsageValuator) {
	if r != nil {
		r.valuator = valuator
	}
}

func (r *Runtime) SetGoalOperationStateReader(reader seam.GoalOperationStateReader) {
	if r != nil {
		r.operationStateReader = reader
	}
}

// SetAccountingChangeObserver installs a post-commit enqueue hint. The
// observer should coalesce exact goal IDs and return immediately.
func (r *Runtime) SetAccountingChangeObserver(observer func(context.Context, seam.OpaqueID)) {
	if r != nil {
		r.accountingChangeObserver = observer
	}
}

func (r *Runtime) SetChildStopper(stop func(context.Context, seam.OpaqueID, []seam.GoalChildOriginReference) error) {
	if r != nil {
		r.stopChildren = stop
	}
}

// SetStopEffectsContextFactory gives post-commit cancellation effects a
// context that survives cancellation of the operation issuing Stop while
// remaining tied to the owning host lifetime.
func (r *Runtime) SetStopEffectsContextFactory(factory func(context.Context) (context.Context, func())) {
	if r != nil {
		r.stopEffectsContext = factory
	}
}

func (r *Runtime) SetCommandKickoff(kickoff func(context.Context, seam.GoalReceipt, seam.GoalCommandContext) error) {
	if r != nil {
		r.kickoff = kickoff
	}
}

func (r *Runtime) ReadGoal(ctx context.Context, q seam.GoalReadQuery) (seam.GoalReadReply, error) {
	page, err := r.ReadBoundaryGoal(ctx, q)
	if err != nil {
		return seam.GoalReadReply{}, err
	}
	if exactOpen(q, page) && r.reconcileOpenedGoal(ctx, q) {
		page, err = r.ReadBoundaryGoal(ctx, q)
		if err != nil {
			return seam.GoalReadReply{}, err
		}
	}
	r.attachRuns(ctx, &page)
	if page.Projection == seam.GoalReadCurrent || page.History != nil {
		return page, nil
	}
	for i := range page.Goals {
		at := time.Now().UTC()
		if page.Goals[i].State == seam.GoalCompleted {
			if page.Goals[i].Accounting != nil {
				continue
			}
			for j := len(page.Goals[i].Receipts) - 1; j >= 0; j-- {
				receipt := page.Goals[i].Receipts[j]
				if receipt.Action == seam.GoalComplete {
					at = receipt.CreatedAt
					break
				}
			}
		}
		page.Goals[i].Accounting = r.accountingView(ctx, page.Goals[i], at)
	}
	return page, nil
}

func (r *Runtime) ApplyGoal(ctx context.Context, command seam.GoalCommand, caller seam.GoalCommandContext) (seam.GoalReceipt, error) {
	receipt, _, err := r.applyGoal(ctx, command, caller)
	return receipt, err
}

// applyGoal is ApplyGoal that also says what the kickoff after a saved Create
// or Resume did (kickoff_effect.go); a goal move reports it (move.go).
func (r *Runtime) applyGoal(ctx context.Context, command seam.GoalCommand, caller seam.GoalCommandContext) (seam.GoalReceipt, kickoffEffect, error) {
	if r == nil || r.store == nil {
		return seam.GoalReceipt{}, kickoffEffect{}, fmt.Errorf("goal runtime is unavailable")
	}
	if command.Action == seam.GoalStop {
		receipt, err := r.stopGoal(ctx, command, caller)
		return receipt, kickoffEffect{Skipped: "stop starts no turn"}, err
	}
	arrived := time.Now()
	logControlArrived(command, caller)
	receipt, err := r.store.ApplyGoal(ctx, command, caller)
	if err != nil {
		return receipt, kickoffEffect{}, err
	}
	r.noteGoalState(receipt.GoalID, receipt.State, "goal_command_"+string(receipt.Action))
	if command.Action == seam.GoalResume && r.retryChildJobs != nil {
		defer r.retryChildJobs()
	}
	if command.Action == seam.GoalComplete {
		_, snapshotErr := r.RecordCompletionAccounting(ctx, caller.PrincipalID, receipt.GoalID, receipt.ReceiptID, false)
		err = errors.Join(err, snapshotErr)
		r.notifyAccountingChange(ctx, receipt.GoalID)
		if receipt.State == seam.GoalCompleted {
			effectsCtx, releaseEffects := r.stopEffectsContextFor(ctx)
			endErr := r.endCompletedGoalWork(effectsCtx, receipt.GoalID, caller.PrincipalID)
			releaseEffects()
			err = errors.Join(err, endErr)
		}
	}
	if receipt.Action == seam.GoalMove {
		return receipt, kickoffEffect{}, errors.Join(err, r.continueMovedGoal(ctx, receipt, caller))
	}
	if skipped := r.kickoffSkipped(ctx, receipt, caller); skipped != "" {
		return receipt, kickoffEffect{Skipped: skipped}, err
	}
	effect, kickoffErr := r.runKickoff(ctx, receipt, caller, arrived)
	if err == nil {
		return receipt, effect, kickoffErr
	}
	return receipt, effect, errors.Join(err, kickoffErr)
}

func (r *Runtime) stopEffectsContextFor(source context.Context) (context.Context, func()) {
	if r != nil && r.stopEffectsContext != nil {
		ctx, release := r.stopEffectsContext(source)
		if ctx != nil {
			if release == nil {
				release = func() {}
			}
			return ctx, release
		}
		if release != nil {
			release()
		}
	}
	return source, func() {}
}

func (r *Runtime) EvaluateGoalBoundary(ctx context.Context, obs seam.GoalContinuationObservation) (seam.GoalContinuationDecision, error) {
	return r.store.EvaluateGoalBoundary(ctx, obs)
}
func (r *Runtime) BindGoalContinuationInbox(ctx context.Context, b seam.GoalContinuationInboxBinding) error {
	return r.store.BindGoalContinuationInbox(ctx, b)
}
func (r *Runtime) GoalForContinuationInboxItem(ctx context.Context, id seam.OpaqueID) (seam.GoalInboxAttribution, bool, error) {
	return r.store.GoalForContinuationInboxItem(ctx, id)
}
func (r *Runtime) ListPendingGoalContinuationInboxes(ctx context.Context, p, a seam.OpaqueID, limit int) ([]seam.GoalContinuationInboxBinding, error) {
	return r.store.ListPendingGoalContinuationInboxes(ctx, p, a, limit)
}
func (r *Runtime) AdoptDeliveredGoal(goal, operation, conversation seam.OpaqueID) error {
	return r.store.AdoptDeliveredGoal(goal, operation, conversation)
}

func (r *Runtime) RecordGoalContinuationAdmission(ctx context.Context, a seam.GoalContinuationAdmission) error {
	return r.store.RecordGoalContinuationAdmission(ctx, a)
}
func (r *Runtime) GoalControlEventsForInboxItems(ctx context.Context, conversation seam.OpaqueID, ids []seam.OpaqueID) ([]seam.GoalControlEvent, error) {
	return r.store.GoalControlEventsForInboxItems(ctx, conversation, ids)
}
func (r *Runtime) GoalControlEventsForOperation(ctx context.Context, conversation seam.OpaqueID, id seam.OpaqueID) ([]seam.GoalControlEvent, error) {
	return r.store.GoalControlEventsForOperation(ctx, conversation, id)
}
func (r *Runtime) GoalControlEventsForOperations(ctx context.Context, conversation seam.OpaqueID, ids []seam.OpaqueID) (map[seam.OpaqueID][]seam.GoalControlEvent, error) {
	return r.store.GoalControlEventsForOperations(ctx, conversation, ids)
}
func (r *Runtime) CaptureGoalExecution(ctx context.Context, c seam.GoalExecutionCapture) (seam.GoalExecutionCaptureReply, error) {
	if c.WorkRole == "primary" {
		if err := r.recoverChildConversation(ctx, c.ConversationID); err != nil {
			return seam.GoalExecutionCaptureReply{}, err
		}
	}
	return r.store.CaptureGoalExecution(ctx, c)
}
func (r *Runtime) GoalExecutionForOperation(ctx context.Context, id seam.OpaqueID) (seam.GoalExecutionCaptureReply, error) {
	return r.store.GoalExecutionForOperation(ctx, id)
}
func (r *Runtime) AttributeUsageAttempt(ctx context.Context, goal seam.OpaqueID, rev uint64, attempt seam.OpaqueID, role string) error {
	return r.store.AttributeUsageAttempt(ctx, goal, rev, attempt, role)
}

// FlushUsageAttribution writes the usage memberships the store has staged in memory (goals/attribution_batch.go).
// The host calls it at shutdown, so a clean exit loses none.
func (r *Runtime) FlushUsageAttribution(trigger string) error {
	return r.store.FlushAttribution(trigger)
}

func (r *Runtime) LinkGoalChildOrigin(ctx context.Context, goal seam.OpaqueID, rev uint64, origin seam.OpaqueID) error {
	return r.store.LinkGoalChildOrigin(ctx, goal, rev, origin)
}
func (r *Runtime) RecordGoalChildOriginOutcome(ctx context.Context, goal, origin seam.OpaqueID, state string, at time.Time) error {
	if err := r.store.RecordGoalChildOriginOutcome(ctx, goal, origin, state, at); err != nil {
		return err
	}
	r.notifyAccountingChange(ctx, goal)
	return nil
}
func (r *Runtime) RecordGoalCancellation(ctx context.Context, o seam.GoalCancellationObservation) error {
	return r.store.RecordGoalCancellation(ctx, o)
}
func (r *Runtime) LinkGoalChildOriginToParentOperation(ctx context.Context, parent, origin seam.OpaqueID) (seam.GoalExecutionSnapshot, bool, error) {
	return r.store.LinkGoalChildOriginToParentOperation(ctx, parent, origin)
}

var _ seam.GoalAuthority = (*Runtime)(nil)
var _ seam.GoalExecutionSnapshotAuthority = (*Runtime)(nil)
var _ seam.GoalContinuationAuthority = (*Runtime)(nil)
var _ seam.GoalControlEventAuthority = (*Runtime)(nil)
var _ seam.GoalUsageMembershipWriter = (*Runtime)(nil)
