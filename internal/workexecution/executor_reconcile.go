// executor_reconcile.go owns one reconcile pass of the enrolled-work executor: the steps a change made owed,
// reading the enrollments, parking one whose parent is gone, and reconciling each (the Executor type, its
// construction and its loop are in executor.go and executor_wake.go).

package workexecution

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/message"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Run retained job scans last so they never delay a queued inbox item.
func (e *Executor) reconcile(ctx context.Context, steps owed) error {
	if steps.release {
		e.releaseHolds()
	}
	var failures []error
	var revision uint64
	configured := true
	if steps.work || steps.jobs || steps.recovery {
		snapshot, err := e.readConfig(ctx)
		e.retry.configRead(err)
		if err != nil {
			e.retry.arm(owed{work: steps.work, recovery: steps.jobs || steps.recovery})
			failures, configured = append(failures, at("read_live_config", err)), false
		}
		revision = snapshot.Revision
	}
	if configured && steps.jobs {
		e.deliverJobResults(ctx, revision)
	}
	if configured && steps.work {
		if err := e.sweepWork(ctx, revision); err != nil {
			if ctx.Err() == nil {
				e.retry.arm(owed{work: true})
			}
			failures = append(failures, err)
		} else {
			e.retry.disarm(owed{work: true})
		}
	}
	if steps.inbox {
		// Every producer shares the conversation inbox. Wake origins retain source
		// provenance; this executor never turns them into separate provider calls.
		failures = append(failures, e.resumeInbox(ctx))
	}
	if configured && steps.recovery && ctx.Err() == nil {
		e.recoverJobResults(ctx, revision)
	} else if steps.settle && ctx.Err() == nil {
		// Recovery already settles final holds when both steps are owed.
		if store, ok := e.jobResults.(interface {
			SettleEndedHeldJobResults(context.Context) (int, error)
		}); ok {
			if _, err := store.SettleEndedHeldJobResults(ctx); err != nil && ctx.Err() == nil {
				e.log.Warn("held job result settlement incomplete", "module", "workexecution",
					"cause", boundedError(err), "effect", "unsettled holds wait for the next lifecycle change or recovery")
			}
		}
	}
	return errors.Join(failures...)
}

// resumeInbox starts queued inbox items in conversations that are idle. A lost ownership race was already
// left to its owner by the message authority; any other failure is retried at its backoff.
func (e *Executor) resumeInbox(ctx context.Context) error {
	err := e.messages.ResumePendingInbox(ctx, e.endpoint)
	switch {
	case err == nil:
		e.retry.disarm(owed{inbox: true})
		return nil
	case ctx.Err() != nil:
		return err
	case message.OwnerRaceOnly(err):
		e.retry.disarm(owed{inbox: true})
		return err
	default:
		e.retry.arm(owed{inbox: true})
		return at("resume_pending_inbox", err)
	}
}

// sweepWork reconciles one page of the enrolled work. A sweep spans pages: a page that leaves more, or that
// reached the send bound, owes itself another pass at once; a sweep that ends after a change arrived during
// it starts a new one, since its earlier pages were read before the change.
func (e *Executor) sweepWork(ctx context.Context, revision uint64) error {
	e.mu.Lock()
	after := e.cursor
	if after == 0 {
		e.sweepGen = e.wake.generation()
	}
	e.mu.Unlock()
	page, err := e.store.ListWorkExecutions(ctx, after, pageSize)
	if err != nil {
		return at("list_enrolled_work", err)
	}
	sends, deferred := 0, false
	for _, enrollment := range page.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.skipSettled(enrollment.Command.WorkOriginID) || e.delayed(enrollment.Command.WorkOriginID) {
			continue
		}
		allow := sends < maxSendsPerTick
		deferred = deferred || !allow
		start := time.Now()
		n, err := e.reconcileOne(ctx, enrollment, revision, allow)
		if err != nil {
			if message.OwnerRaceOnly(err) {
				e.log.Debug("enrolled work left to its current owner", "work_origin_id", safeID(enrollment.Command.WorkOriginID), "cause", boundedError(err))
				continue
			}
			if e.parkMissingParent(ctx, enrollment, err) {
				continue
			}
			e.hold(enrollment.Command.WorkOriginID, err)
			e.enrollmentHeld(enrollment.Command.WorkOriginID, err, time.Since(start))
			e.abandonIfExhausted(enrollment.Command.WorkOriginID, err)
			continue
		}
		if n {
			sends++
		}
		e.clearHold(enrollment.Command.WorkOriginID)
		e.enrollmentAdvanced(enrollment.Command.WorkOriginID, time.Since(start))
		e.mu.Lock()
		delete(e.parked, string(enrollment.Command.WorkOriginID))
		e.mu.Unlock()
	}
	e.mu.Lock()
	ended := false
	switch {
	case deferred && sends >= maxSendsPerTick:
		e.cursor = after // the same page again: its later entries were not allowed to send
	case page.HasMore:
		e.cursor = page.ThroughSequence
	default:
		e.cursor, ended = 0, true
	}
	sweepGen := e.sweepGen
	e.mu.Unlock()
	switch {
	case !ended && deferred && sends >= maxSendsPerTick:
		e.owe(owed{work: true}, "send_bound", false)
	case !ended:
		e.owe(owed{work: true}, "next_page", false)
	case e.wake.generation() != sweepGen:
		e.owe(owed{work: true}, "changed_during_sweep", false)
	}
	return nil
}

// parkMissingParent settles enrolled work whose parent conversation cannot be read in the active
// folder (archived, or deleted) instead of holding it with a WARN every retry. The work waits quietly
// (one receipt per origin, no timer) and resumes when a conversation comes back from the archive.
func (e *Executor) parkMissingParent(ctx context.Context, enrollment seam.WorkExecutionEnrollment, err error) bool {
	if stage := errorStage(err); !conversationMissing(err) || (stage != "read_parent_coordinate" && stage != "open_producer") {
		return false
	}
	origin := enrollment.Command.WorkOriginID
	e.hold(origin, err)
	waiting := e.store.ChildOriginWaiting(origin)
	e.mu.Lock()
	logged := e.parked[string(origin)]
	if _, known := e.parked[string(origin)]; !known && len(e.parked) >= maxCacheEntries {
		e.parked = make(map[string]bool)
	}
	// Everything this child had to deliver may have reached its parent before the conversation left the
	// active folder: then nothing is owed, so nothing is logged.
	e.parked[string(origin)] = logged || waiting > 0
	e.mu.Unlock()
	if waiting == 0 || logged {
		return true
	}
	state, placeCause := "gone", ""
	switch placement, placeErr := e.store.PlaceConversation(ctx, enrollment.Producer.ConversationID); {
	case placeErr != nil:
		state, placeCause = "unreadable", boundedError(placeErr)
	case placement != conversation.ConversationPlacementMissing:
		state = "archived"
	}
	attrs := []any{"receipt", true, "work_origin_id", safeID(origin),
		"parent_conversation_id", safeID(enrollment.Producer.ConversationID), "parent_state", state, "waiting", waiting,
		"cause", boundedError(err),
		"effect", "nothing is delivered to it; it is tried again when a conversation comes back from the archive"}
	if placeCause != "" {
		attrs = append(attrs, "archive_lookup_cause", placeCause)
	}
	e.log.Info("enrolled work parked: its parent conversation is not active", attrs...)
	return true
}

func (e *Executor) reconcileOne(ctx context.Context, enrollment seam.WorkExecutionEnrollment, liveRevision uint64, allowSend bool) (bool, error) {
	if enrollment.OriginKind != "child" {
		return false, nil
	}
	var producer *conversation.WorkProducer
	var err error
	if e.openProducer != nil {
		producer, err = e.openProducer(ctx, e.ctx, enrollment.Producer)
	} else if enrollment.Producer.Kind == conversation.MessageWorkProducerKind {
		producer, _, _, err = e.store.OpenMessageWorkProducer(ctx, e.ctx, enrollment.Producer.ResourceID)
	} else {
		return false, protocol("producer_kind_unknown")
	}
	if err != nil {
		return false, at("open_producer", err)
	}
	if producer == nil {
		return false, protocol("producer_factory_empty")
	}
	snapshot, err := e.store.ReadWorkExecution(ctx, producer, enrollment.Command.WorkOriginID)
	if err != nil {
		var pending *seam.WorkAdmissionUnsettledError
		if errors.As(err, &pending) {
			return e.reconcilePendingAdmission(ctx, producer, enrollment.Command.WorkOriginID, allowSend)
		}
		return false, at("read_execution", err)
	}
	successorReady := snapshot.Invocation != nil && snapshot.RolloverCommandID != "" && snapshot.CurrentTarget.ConversationID != snapshot.Invocation.Command.Target.ConversationID
	if err := e.captureAndPublish(ctx, producer, enrollment, liveRevision); err != nil {
		return false, err
	}
	if snapshot.OpenTurn == nil && snapshot.Invocation != nil && snapshot.Invocation.Result != nil && enrollment.Producer.Kind == seam.DAGRunWorkProducerKind {
		// The capture above decided what this ended turn was to its task.
		if snapshot, err = e.store.ReadWorkExecution(ctx, producer, enrollment.Command.WorkOriginID); err != nil {
			return false, at("read_execution", err)
		}
	}
	if snapshot.RolloverPending {
		return false, nil
	}
	if e.settleTerminal(enrollment.Command.WorkOriginID, snapshot) {
		return false, nil
	}
	if snapshot.Stop != nil || snapshot.OperatorStop != nil || !allowSend {
		return false, nil
	}
	next, goesOn, err := e.nextTaskTurn(ctx, enrollment.Command.WorkOriginID, snapshot)
	if err != nil {
		return false, at("next_task_turn", err)
	}
	// After a restart an open task has no invocation; it must not read as a child that never started, whose
	// plan would send the brief again.
	if (snapshot.Invocation != nil && !successorReady || snapshot.OpenTurn != nil) && !goesOn {
		return false, nil
	}
	plan, err := e.plan(ctx, producer, enrollment, snapshot, liveRevision, next)
	if err != nil {
		return false, err
	}
	if plan == nil {
		return false, nil
	}
	if err := e.sendWork(ctx, producer, enrollment.Command.WorkOriginID, *plan, plannedWorkSend); err != nil {
		return false, err
	}
	return true, nil
}
