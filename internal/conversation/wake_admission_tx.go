package conversation

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// admitWake shares wake admission with parent publication.
func (s *Store) admitWake(ctx context.Context, producer *WorkProducer, cmd seam.WakeCreateCommand) (out seam.WakeAdmission, err error) {
	return s.admitWakeWithSource(ctx, producer, cmd, false)
}

// A child result can address its parent's current rollover destination.
func (s *Store) admitWakeWithSource(ctx context.Context, producer *WorkProducer, cmd seam.WakeCreateCommand, rolloverSuccessor bool) (seam.WakeAdmission, error) {
	out, err := s.prepareWakeWithSource(ctx, producer, cmd, rolloverSuccessor, seam.WakeAdmission{})
	if err != nil {
		return out, err
	}
	return out, s.activatePreparedWake(ctx, producer, cmd, out)
}

// prepareWakeWithSource validates and appends the bounded queued frame, but
// exposes no runnable inbox item. A retained identity resumes the same frame.
func (s *Store) prepareWakeWithSource(ctx context.Context, producer *WorkProducer, cmd seam.WakeCreateCommand, rolloverSuccessor bool, retained seam.WakeAdmission) (out seam.WakeAdmission, err error) {
	out, frame, err := s.prepareWakeIdentity(ctx, producer, cmd, rolloverSuccessor, retained)
	if err != nil {
		return out, err
	}
	return s.publishWakeFrame(ctx, producer, cmd, out, frame)
}

// prepareWakeIdentity checks all input and allocates identity without publishing
// an origin, frame, receipt or runnable inbox item.
func (s *Store) prepareWakeIdentity(ctx context.Context, producer *WorkProducer, cmd seam.WakeCreateCommand, rolloverSuccessor bool, retained seam.WakeAdmission) (out seam.WakeAdmission, frame seam.ConversationFrame, err error) {
	if err = producer.validFor(s); err != nil {
		return out, frame, err
	}
	if emptyWakeSelection(cmd) && producer.identity.Kind != "heartbeat.occurrence" && producer.identity.Kind != agentMainMessageProducer && producer.identity.Kind != dagHoldWakeProducer && producer.identity.Kind != "review.feedback" {
		return out, frame, admissionProtocol("wake_selection_missing", "This wake has no provider selection.")
	}
	if err = producer.validator(ctx, producer.identity, cmd.ProducerRevision); err != nil {
		return out, frame, typedAdmissionError(err, seam.CodeRouteUnavailable, seam.PhaseRouting, "producer_resource_refused", "The producer resource is unavailable.")
	}
	if err = producer.lifetime.Err(); err != nil {
		return out, frame, producerUnavailable("producer_capability_ended")
	}
	if rolloverSuccessor {
		err = validateProducerWakeSource(ctx, producer.identity, cmd)
	} else {
		err = validateProducerWake(ctx, producer.identity, cmd)
	}
	if err != nil {
		return out, frame, err
	}
	parentCoordinate := cmd.Destination
	if rolloverSuccessor {
		parentCoordinate = cmd.Source
	}
	if err = s.validateParentOrigin(ctx, cmd.ParentWorkOriginID, parentCoordinate); err != nil {
		return out, frame, err
	}
	var itemID seam.OpaqueID
	if producer.identity.Kind == dagHoldWakeProducer {
		itemID = cmd.CommandID // a run notice keeps one identity over every try (AdmitDAGHoldWake)
	}
	return s.makeWake(ctx, producer, cmd, retained, itemID)
}

// Detached jobs have a target, payer and item ID saved at admission. Build
// their frame with that ID even after a retry before the first queue write.
func (s *Store) makeWake(ctx context.Context, producer *WorkProducer, cmd seam.WakeCreateCommand, retained seam.WakeAdmission, itemID seam.OpaqueID) (out seam.WakeAdmission, frame seam.ConversationFrame, err error) {
	created := time.Now().UTC()
	if retained.WorkOriginID != "" {
		out = retained
	} else {
		if itemID == "" {
			itemID = seam.NewOpaqueID()
		}
		out = seam.WakeAdmission{SchemaVersion: seam.WakeAdmissionSchema, WorkOriginID: itemID, CommandID: cmd.CommandID,
			OperationID: seam.NewOpaqueID(), TraceID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID(), Producer: producer.identity,
			ProducerRevision: cmd.ProducerRevision, ParentWorkOriginID: cmd.ParentWorkOriginID, Source: cmd.Source, Destination: cmd.Destination,
			Binding: cmd.Binding, RouteModel: cmd.RouteModel, ConfigRevision: cmd.ExpectedConfigRevision, Upstream: cmd.Upstream, CreatedAt: created}
		out.WakeSequence, err = s.nextWakeVisibilitySequence(ctx)
		if err != nil {
			return out, frame, err
		}
	}
	event := seam.WorkQueuedEvent{SchemaVersion: seam.WorkQueuedSchema, WorkOriginID: out.WorkOriginID, OperationID: out.OperationID,
		ReceiptID: out.ReceiptID, Producer: producer.identity, Source: cmd.Source, Destination: cmd.Destination, WakeSequence: out.WakeSequence, Input: cmd.Input}
	if cmd.InboxAgentMessage != nil {
		event.AgentMessage, event.SentAt = cmd.InboxAgentMessage, &out.CreatedAt
	}
	eventJSON, err := json.Marshal(event)
	if err != nil || len(eventJSON) > maxJournalPayload {
		return out, frame, admissionProtocol("event_bounds", "The queued wake event exceeds the bounded durable size limit.")
	}
	frameID := out.Frame.FrameID
	if frameID == "" {
		frameID = seam.NewOpaqueID()
	}
	frame = seam.ConversationFrame{FrameCoordinate: seam.FrameCoordinate{FrameID: frameID, ConversationID: cmd.Destination.ConversationID},
		OperationID: out.OperationID, SchemaVersion: seam.WorkQueuedSchema, EventKey: "work.queued", Payload: eventJSON, CreatedAt: out.CreatedAt}
	if err = validateCanonicalFrame(frame); err != nil {
		return out, frame, err
	}
	if out.Frame.ConversationSequence == 0 {
		out.Frame = frame.FrameCoordinate
	}
	return out, frame, nil
}

func (s *Store) publishWakeFrame(ctx context.Context, producer *WorkProducer, cmd seam.WakeCreateCommand, out seam.WakeAdmission, frame seam.ConversationFrame) (seam.WakeAdmission, error) {
	registerWorkOrigin(out.WorkOriginID, producer.identity, cmd.ProducerRevision, dispatchOrigin{kind: wakeActionDiscriminator,
		operationID: out.OperationID, target: cmd.Destination, binding: cmd.Binding, routeModel: cmd.RouteModel, input: cmd.Input})
	frame, err := appendWorkFrame(ctx, out.WorkOriginID, frame)
	if err != nil {
		return out, err
	}
	out.Frame = frame.FrameCoordinate
	return out, nil
}

// activatePreparedWake has no fallible follow-up after runnable publication.
// Repeating this exact identity never resets a consumed or removed inbox item.
func (s *Store) activatePreparedWake(ctx context.Context, producer *WorkProducer, cmd seam.WakeCreateCommand, wake seam.WakeAdmission) error {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	coordinate, err := readCoordinate(ctx, wake.Destination.ConversationID)
	if err != nil {
		return err
	}
	queueSequence, finishVisibility, err := s.reserveWakeVisibility(ctx, coordinate.ConversationID)
	if err != nil {
		return err
	}
	defer finishVisibility()
	record, err := prepareWakeInbox(producer.identity, cmd, wake, coordinate)
	if err != nil {
		return err
	}
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wakes[wake.WorkOriginID] != nil {
		return nil
	}
	if _, err := wakePublicationReplay(f, wake); err != nil {
		return err
	}
	// Every wake, agent messages included, gets a queued line in the inbox
	// queue log, so a restart offers it again until its settle line is written.
	if err := s.persistWakeInboxLocked(ctx, f, record, wake, cmd, false); err != nil {
		return err
	}
	if !record.durable {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := producer.validFor(s); err != nil {
			return err
		}
	}
	s.publishWakeInbox(ctx, f, producer.identity, cmd, wake, record)
	f.wakes[wake.WorkOriginID] = &wakeRecord{admission: wake, command: cmd, queueSequence: queueSequence}
	return nil
}
