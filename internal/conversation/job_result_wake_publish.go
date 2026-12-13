package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// jobResultChain fences publication with rollover and requires the entire
// committed chain; an ambiguous link must never be interpreted as absence.
func (s *Store) jobResultChain(ctx context.Context, original seam.ConversationCoordinate) (seam.ConversationCoordinate, []seam.OpaqueID, error) {
	return s.jobWakeChain(ctx, original, readCoordinate)
}

func (s *Store) jobWakeChain(ctx context.Context, original seam.ConversationCoordinate, read func(context.Context, seam.OpaqueID) (seam.ConversationCoordinate, error)) (seam.ConversationCoordinate, []seam.OpaqueID, error) {
	current, err := read(ctx, original.ConversationID)
	if err != nil {
		return current, nil, err
	}
	if current.StandingAgentID != original.StandingAgentID {
		return current, nil, generationStale("job_result_standing")
	}
	ids := []seam.OpaqueID{current.ConversationID}
	seen := map[seam.OpaqueID]bool{current.ConversationID: true}
	for {
		link, err := s.ReadContextSuccessor(ctx, current.ConversationID)
		if err != nil {
			return current, nil, err
		}
		if link.CommandID == "" || link.Phase != "committed" {
			return current, ids, nil
		}
		if link.Predecessor.ConversationID != current.ConversationID || link.Predecessor.StandingAgentID != original.StandingAgentID || link.Successor == nil || link.Successor.ConversationID == "" || link.Successor.StandingAgentID != original.StandingAgentID || seen[link.Successor.ConversationID] {
			return current, nil, fmt.Errorf("job result: invalid committed successor chain")
		}
		current, err = read(ctx, link.Successor.ConversationID)
		if err != nil {
			return current, nil, err
		}
		if current.StandingAgentID != original.StandingAgentID {
			return current, nil, generationStale("job_result_successor_standing")
		}
		seen[current.ConversationID] = true
		ids = append(ids, current.ConversationID)
	}
}

// publishDurableJobResult wakes the parent conversation with a job's result.
// A result whose wake was already claimed into a turn, or withdrawn by the
// operator, is done: it is not published again and is not an error.
func (s *Store) publishDurableJobResult(ctx context.Context, record seam.JobResultOutboxRecord, qualified seam.JobProducer, parent seam.JobParent, revision uint64) (seam.JobResultPublication, error) {
	input, err := jobResultInput(record.Result)
	if err != nil {
		return seam.JobResultPublication{}, err
	}
	producer, err := s.resultProducer(ctx, qualified)
	if err != nil {
		return seam.JobResultPublication{}, err
	}
	cmd := seam.WakeCreateCommand{CommandID: record.ResultID, ProducerRevision: 1, ParentWorkOriginID: parent.ParentWorkOriginID,
		Source: parent.Conversation, Binding: parent.Binding, RouteModel: parent.RouteModel, ExpectedConfigRevision: revision,
		Input: input, InboxOrigin: "job", InboxSourceRef: jobs.JobResultSourceRef(record.Result.Source.JobID)}
	out, _, err := s.publishDurableJobWake(ctx, producer, cmd, true, MergeWakeAttribution{}, nil)
	return out, err
}

func (s *Store) publishDurableJobWake(ctx context.Context, producer *WorkProducer, requested seam.WakeCreateCommand, followSuccessors bool, attribution MergeWakeAttribution, qualify MergeWakeQualifier) (seam.JobResultPublication, string, error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	wakeHookAdmissionMu.Lock()
	defer wakeHookAdmissionMu.Unlock()
	var out seam.JobResultPublication
	current, chain, err := s.jobResultChain(ctx, requested.Source)
	if err != nil {
		return out, "", err
	}
	if !followSuccessors && len(chain) != 1 {
		return out, "", generationStale("merge_wake_submitter_replaced")
	}
	f := s.flight()
	f.mu.Lock()
	var inputSequence int64
	if qualify != nil {
		inputSequence = mergeWakeOperatorSequence(f, current.ConversationID)
	}
	f.mu.Unlock()
	var transfer *mergeWakeTransfer
	var replay jobWakeReplay
	if qualify != nil && attribution.TagOperationID != "" && attribution.Previous.ConversationID != requested.Source.ConversationID {
		requested, replay, transfer, err = s.transferMergeWake(ctx, producer, requested, current, chain, attribution, qualify)
	} else {
		replay, err = s.readJobWakeReplay(ctx, chain, requested.CommandID)
	}
	if err != nil {
		return out, "", err
	}
	prepared, published, claimed, withdrawn := replay.prepared, replay.published, replay.claimed, replay.withdrawn
	if replay.disposition != "" {
		return replay.publication(), replay.disposition, nil
	}
	var cmd seam.WakeCreateCommand
	var frame seam.ConversationFrame
	if prepared == nil {
		cmd = requested
		cmd.Destination = current
		cmd, err = canonicalizeWakeCommand(cmd)
		if err != nil {
			return out, "", err
		}
		out.Wake, frame, err = s.prepareWakeIdentity(ctx, producer, cmd, cmd.Source.ConversationID != cmd.Destination.ConversationID, seam.WakeAdmission{})
		if err != nil {
			return out, "", err
		}
		out.ResultID, out.ReceiptID, out.CreatedAt = requested.CommandID, seam.NewOpaqueID(), time.Now().UTC()
		fact := jobWakeFact{Phase: "prepared", ResultID: requested.CommandID, ItemID: out.Wake.WorkOriginID, Command: &cmd, Publication: &out, Transfer: transfer}
		if err = s.appendJobWakeFact(ctx, cmd.Destination.ConversationID, fact); err != nil {
			return out, "", err
		}
		if transfer != nil {
			s.log.Info("conversation.merge_wake.owner_transferred", "module", "conversation", "receipt", true,
				"notification_id", transfer.NotificationID, "tag_operation_id", transfer.TagOperationID, "transfer_id", requested.CommandID,
				"prior_wake_origin_id", transfer.PriorItemID, "prior_conversation_id", transfer.PriorConversationID,
				"wake_origin_id", out.Wake.WorkOriginID, "conversation_id", current.ConversationID, "disposition", transfer.Disposition)
		}
	} else {
		cmd, out = *prepared.Command, *prepared.Publication
		sourceMatches := cmd.Source == requested.Source
		if qualify != nil {
			sourceMatches = cmd.Source.ConversationID == requested.Source.ConversationID && cmd.Source.StandingAgentID == requested.Source.StandingAgentID
		}
		if !sourceMatches || cmd.InboxSourceRef != requested.InboxSourceRef || !reflect.DeepEqual(cmd.ParentWorkOriginID, requested.ParentWorkOriginID) || (qualify == nil && (!reflect.DeepEqual(cmd.Binding, requested.Binding) || !reflect.DeepEqual(cmd.RouteModel, requested.RouteModel))) || !reflect.DeepEqual(cmd.Input, requested.Input) || out.Wake.Producer != producer.identity {
			return out, "", admissionConflict("job_result_identity_changed", "The retained result publication does not match its original job and parent.")
		}
		if published != nil {
			out = *published
		}
		event := seam.WorkQueuedEvent{SchemaVersion: seam.WorkQueuedSchema, WorkOriginID: out.Wake.WorkOriginID, OperationID: out.Wake.OperationID, ReceiptID: out.Wake.ReceiptID, Producer: out.Wake.Producer, Source: out.Wake.Source, Destination: out.Wake.Destination, WakeSequence: out.Wake.WakeSequence, Input: cmd.Input}
		payload, marshalErr := json.Marshal(event)
		if marshalErr != nil {
			return out, "", marshalErr
		}
		frame = seam.ConversationFrame{FrameCoordinate: seam.FrameCoordinate{FrameID: out.Wake.Frame.FrameID, ConversationID: out.Wake.Destination.ConversationID}, OperationID: out.Wake.OperationID, SchemaVersion: seam.WorkQueuedSchema, EventKey: "work.queued", Payload: payload, CreatedAt: out.Wake.CreatedAt}
	}
	if withdrawn {
		return out, "withdrawn", nil
	}
	f.mu.Lock()
	existing, identityErr := wakePublicationReplay(f, out.Wake, cmd)
	inFlight := false
	if r := f.inbox[out.Wake.WorkOriginID]; qualify != nil && r != nil {
		inFlight = r.claim != nil || r.item.State == "pending"
	}
	f.mu.Unlock()
	if identityErr != nil {
		return out, "", identityErr
	}
	if claimed && !inFlight {
		return out, "claimed", nil
	}
	if existing {
		if qualify != nil {
			if err := s.unparkMergeWake(ctx, out.Wake.WorkOriginID, current, inputSequence, followSuccessors, qualify); err != nil {
				return out, "", err
			}
		}
		return out, "pending", nil
	}
	if transfer != nil {
		if err := qualify(ctx, current); err != nil {
			return out, "", err
		}
	}
	item, err := prepareWakeInbox(out.Wake.Producer, cmd, out.Wake, current)
	if err != nil {
		return out, "", err
	}
	queueSequence, finishVisibility, err := s.reserveWakeVisibility(ctx, current.ConversationID)
	if err != nil {
		return out, "", err
	}
	defer finishVisibility()
	if published == nil {
		out.Wake, err = s.publishWakeFrame(context.WithoutCancel(ctx), producer, cmd, out.Wake, frame)
		if err != nil {
			return out, "", err
		}
		if err = s.appendJobWakeFact(context.WithoutCancel(ctx), cmd.Destination.ConversationID, jobWakeFact{Phase: "published", ResultID: requested.CommandID, ItemID: out.Wake.WorkOriginID, Publication: &out}); err != nil {
			return out, "", err
		}
	} else {
		registerWorkOrigin(out.Wake.WorkOriginID, out.Wake.Producer, cmd.ProducerRevision, dispatchOrigin{kind: wakeActionDiscriminator, operationID: out.Wake.OperationID, target: cmd.Destination, binding: cmd.Binding, routeModel: cmd.RouteModel, input: cmd.Input})
	}
	if qualify != nil {
		if err := qualify(ctx, current); err != nil {
			return out, "", err
		}
	}
	f.mu.Lock()
	alreadyQueued, guardErr := wakePublicationReplay(f, out.Wake, cmd)
	if guardErr != nil {
		f.mu.Unlock()
		return out, "", guardErr
	}
	if alreadyQueued {
		f.mu.Unlock()
		return out, "pending", nil
	}
	if err = s.persistWakeInboxLocked(ctx, f, item, out.Wake, cmd, true); err != nil {
		f.mu.Unlock()
		return out, "", err
	}
	if qualify != nil && mergeWakeOperatorSequence(f, current.ConversationID) != inputSequence {
		f.mu.Unlock()
		return out, "", generationStale("merge_wake_input_superseded")
	}
	s.publishWakeInbox(ctx, f, out.Wake.Producer, cmd, out.Wake, item)
	f.wakes[out.Wake.WorkOriginID] = &wakeRecord{admission: out.Wake, command: cmd, queueSequence: queueSequence, mergeQualifier: qualify, mergeFollowSuccessors: followSuccessors}
	queued := item.item
	f.mu.Unlock()
	if published != nil {
		s.logInboxReoffered(queued, out.Wake.Producer.Kind)
	}
	if qualify != nil {
		notificationID := requested.CommandID
		if transfer != nil {
			notificationID = transfer.NotificationID
		}
		s.log.Info("conversation.merge_wake.published", "module", "conversation", "receipt", true, "notification_id", notificationID,
			"command_id", requested.CommandID,
			"wake_origin_id", out.Wake.WorkOriginID, "conversation_id", current.ConversationID, "recovered", prepared != nil)
	} else {
		s.log.Info("conversation.job_result.published", "module", "conversation", "result_id", requested.CommandID,
			"job_id", strings.TrimPrefix(requested.InboxSourceRef, "job "), "wake_origin_id", out.Wake.WorkOriginID,
			"conversation_id", current.ConversationID, "recovered", prepared != nil)
	}
	return out, "pending", nil
}
