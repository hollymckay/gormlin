package workexecution

import (
	"context"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (e *Executor) captureAndPublish(ctx context.Context, producer *conversation.WorkProducer, enrollment seam.WorkExecutionEnrollment, revision uint64) error {
	key := string(enrollment.Command.WorkOriginID)
	sources, err := e.store.ReadChildOutcomeSources(ctx, producer, enrollment.Command.WorkOriginID)
	if err != nil {
		return at("read_child_outcome_sources", err)
	}
	// The parent is read only when a result actually has to be published, so a finished child whose results
	// the parent already holds never reads it: old children of archived or deleted conversations cost nothing.
	var parent seam.ConversationCoordinate
	parentRead := false
	for _, source := range sources {
		cacheKey := key + "\x00" + source.Key
		e.mu.Lock()
		_, published := e.published[cacheKey]
		e.mu.Unlock()
		if published {
			continue
		}
		command := seam.ChildResultCaptureCommand{CommandID: captureID(enrollment.Command.WorkOriginID, enrollment.Command.ProducerRevision, source.Source), ProducerRevision: enrollment.Command.ProducerRevision, ChildWorkOriginID: enrollment.Command.WorkOriginID, Source: source.Source}
		obs, err := e.store.CaptureChildResult(ctx, producer, command)
		if err != nil {
			var settled seam.ChildResultCaptureSettledError
			if errors.As(err, &settled) {
				continue
			}
			return at("capture_child_source", err)
		}
		if e.store.ChildResultSettled(obs.ResultID) {
			e.mu.Lock()
			e.published[cacheKey] = struct{}{}
			e.mu.Unlock()
			continue
		}
		// A local unknown disposition is observable without causing a provider wake.
		// The canonical publication writer independently enforces this same boundary.
		if obs.Source.Kind == "native_local_abandon" || obs.Source.Kind == "ordinary_local_abandon" {
			continue
		}
		if enrollment.Command.ParentBinding == nil && enrollment.Command.ParentRouteModel == nil {
			continue
		}
		e.mu.Lock()
		_, done := e.published[cacheKey]
		e.mu.Unlock()
		if done {
			continue
		}
		if !parentRead {
			var parentErr error
			if parent, parentErr = e.store.ReadConversationCoordinate(ctx, enrollment.Producer.ConversationID); parentErr != nil {
				return at("read_parent_coordinate", fmt.Errorf("result %s is waiting to be published: %w", safeID(obs.ResultID), parentErr))
			}
			parentRead = true
		}
		if err := e.publishOne(ctx, producer, enrollment, revision, parent, cacheKey, obs); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) publishOne(ctx context.Context, producer *conversation.WorkProducer, enrollment seam.WorkExecutionEnrollment, revision uint64, parent seam.ConversationCoordinate, cacheKey string, obs seam.ChildResultObservation) error {
	var binding seam.WorkBindingIntent
	if enrollment.Command.ParentBinding != nil {
		binding = *enrollment.Command.ParentBinding
	}
	cmd := seam.ChildResultPublishCommand{CommandID: publicationID(obs.ResultID, parent, binding, enrollment.Command.ProducerRevision, revision), ProducerRevision: enrollment.Command.ProducerRevision, ResultID: obs.ResultID, Parent: parent, Binding: binding, RouteModel: enrollment.Command.ParentRouteModel, ExpectedConfigRevision: revision}
	var captured seam.GoalExecutionCaptureReply
	if e.goalChildren != nil {
		var readErr error
		if enrollment.Producer.Kind == "dag.run" {
			captured, readErr = e.goalChildren.GoalExecutionForDAGWorkOrigin(ctx, enrollment.Producer.ResourceID, enrollment.Command.WorkOriginID)
		} else {
			captured, readErr = e.goalChildren.GoalExecutionForOperation(ctx, enrollment.Producer.ResourceID)
			if readErr == nil && !captured.Selected {
				// The parent operation may belong to an earlier process; the
				// goal file's link to this child origin is the durable record.
				captured, readErr = e.goalChildren.GoalExecutionForChildOrigin(ctx, enrollment.Producer.ResourceID, enrollment.Command.WorkOriginID)
			}
		}
		if readErr != nil {
			return at("read_goal_child_snapshot", readErr)
		}
	}
	var hook func(context.Context, seam.ChildResultDisposition) error
	if e.goalChildren != nil && captured.Selected {
		state := string(obs.Outcome)
		if state == "cancelled" {
			state = "canceled"
		}
		if state != "completed" && state != "canceled" {
			state = "failed"
		}
		goal, origin := captured.Snapshot.GoalID, obs.ChildWorkOriginID
		hook = func(hookCtx context.Context, disp seam.ChildResultDisposition) error {
			return e.recordGoalChildResult(hookCtx, goal, origin, obs, state, disp)
		}
	}
	if _, err := e.store.PublishChildResultWithHook(ctx, producer, cmd, hook); err != nil {
		return at("publish_child_result", err)
	}
	if e.goalChildren != nil && captured.Selected {
		e.goalChildren.NotifyGoalAccountingChange(ctx, captured.Snapshot.GoalID)
	}
	e.mu.Lock()
	if _, exists := e.published[cacheKey]; !exists && len(e.published) >= maxCacheEntries {
		e.published = make(map[string]struct{})
	}
	e.published[cacheKey] = struct{}{}
	e.mu.Unlock()
	return nil
}

type discardSink struct{}

func (discardSink) Emit(seam.StreamEvent) error  { return nil }
func (discardSink) Accepted(seam.Accepted) error { return nil }
func (discardSink) Result(seam.Result) error     { return nil }
func (discardSink) Error(seam.ErrorEvent) error  { return nil }
