package conversation

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const dagHoldWakeProducer = "dag.hold"

// dagNoticeSettled is the cause of a notice taken back before it was read.
const dagNoticeSettled = "dag_notice_settled"

// SetDAGNoticeOwner installs the Jobs authority that owes the parent its run
// notices. It is set once, before the store is shared. lost is told of an
// admitted notice that its reader never got, before the item is settled. over
// says that what a queued notice tells is no longer so.
func (s *Store) SetDAGNoticeOwner(lost func(context.Context, seam.OpaqueID, seam.InboxDAGHold) error, over func(seam.InboxDAGHold) bool) {
	s.dagNoticeLost, s.dagNoticeOver = lost, over
}

// ErrDAGNoticeChanged is what save answers when the run no longer owes the
// notice as it was read: it was answered, or another pass sent it meanwhile.
var ErrDAGNoticeChanged = errors.New("conversation: the run changed this notice while it was being sent")

// AdmitDAGHoldWake puts one notice about a Jobs run in the inbox of the run
// owner's current Main. id is the notice's own and becomes the inbox item.
// sent is the conversation an earlier try saved as its target: if the notice
// is there, queued or delivered, also before a restart, nothing is added.
// Otherwise save writes the current Main into the run first, and only then is
// the notice queued there. A refusal is returned: the run still owes the
// notice (internal/dag/hold_wake.go).
func (s *Store) AdmitDAGHoldWake(ctx, lifetime context.Context, id, principal seam.OpaqueID, submitter seam.ConversationCoordinate,
	revision uint64, hold seam.InboxDAGHold, input seam.Content, sent seam.OpaqueID, save func(target seam.OpaqueID) error) error {
	known := false
	admit := func() (seam.WakeAdmission, error) {
		var wake seam.WakeAdmission
		if id == "" || principal == "" || submitter.StandingAgentID == "" || submitter.ConversationID == "" {
			return wake, producerUnavailable("dag_hold_submitter_unqualified")
		}
		// Main is the standing agent's canonical route. An expired submitter or
		// a submission from another chat uses that same agent's current Main.
		route, routeErr := s.ReadAgentRoute(ctx, submitter.StandingAgentID)
		if routeErr != nil && sent == "" {
			return wake, routeErr
		}
		target := route.Target

		ctx, flush := stateNotificationScope(ctx)
		defer flush()
		// What an earlier process queued must be back before this looks for it.
		if err := s.RestoreDurableInbox(ctx); err != nil {
			return wake, err
		}
		// Both conversations are held from the look to the queueing, so two
		// passes over one run cannot both miss the notice.
		var places []string
		if sent != "" {
			places = append(places, string(sent))
		}
		if routeErr == nil {
			places = append(places, string(target.ConversationID))
		}
		lease, err := s.homes.ConversationLifecycle().Acquire(ctx, places...)
		if err != nil {
			return wake, err
		}
		defer lease.Release()
		if sent != "" {
			wake.Destination.ConversationID, wake.WorkOriginID = sent, id
			if known, err = s.dagNoticeKnown(ctx, sent, id); err != nil || known {
				return wake, err
			}
			wake = seam.WakeAdmission{}
		}
		if routeErr != nil {
			return wake, routeErr
		}
		wake.Destination = target
		if target.StandingAgentID != submitter.StandingAgentID {
			return wake, producerUnavailable("dag_hold_main_owner_mismatch")
		}
		if target.ConversationID != submitter.ConversationID {
			dagHoldLog(s.log, hold, target.ConversationID, "").Warn("DAG hold inbox using current Main",
				"submitter_conversation_id", submitter.ConversationID, "cause", "submitter_is_not_current_main")
		}
		if err := save(target.ConversationID); err != nil {
			return wake, err
		}

		identity := seam.WorkProducerIdentity{Kind: dagHoldWakeProducer, ResourceID: id,
			PrincipalID: principal, StandingAgentID: target.StandingAgentID, ConversationID: target.ConversationID}
		producer, err := s.NewWorkProducer(lifetime, identity, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
		if err != nil {
			return wake, err
		}
		out, err := s.AdmitInboxWake(ctx, producer, seam.WakeCreateCommand{CommandID: id, ProducerRevision: 1,
			Source: target, Destination: target, ExpectedConfigRevision: revision, Input: input,
			InboxOrigin: seam.InboxOriginDAGHold, InboxSourceRef: dagNoticeSource(hold), InboxDAGHold: &hold})
		if out.Destination.ConversationID == "" {
			out.Destination = target
		}
		return out, err
	}
	wake, err := admit()
	if errors.Is(err, ErrDAGNoticeChanged) {
		return err // no refusal: the next pass reads what the run owes now
	}
	log := dagHoldLog(s.log, hold, wake.Destination.ConversationID, wake.WorkOriginID)
	if err != nil {
		streak, effect := "", "the run still owes this notice and tries again while its cause is true; further refusals are logged at DEBUG"
		if AgentWithoutMain(err) {
			streak, effect = agentRouteMissing, "there is nobody to tell; the agent is told if it gets a Main while the cause is true"
		}
		s.dagNoticeRefused.Fail(log, slog.LevelWarn, string(id), streak, "DAG hold inbox refused", "submitter_conversation_id", submitter.ConversationID,
			"standing_agent_id", submitter.StandingAgentID, "cause", admissionErrorCause(err), "error", err.Error(), "effect", effect)
		return err
	}
	s.dagNoticeRefused.Clear(string(id))
	if known {
		log.Info("DAG hold inbox already has this notice", "cause", "admitted_before", "effect", "no second notice")
		return nil
	}
	log.Info("DAG hold inbox enqueued", "cause", hold.Kind)
	return nil
}

// AgentWithoutMain reports whether err says the agent has no Main conversation.
func AgentWithoutMain(err error) bool { return admissionErrorCause(err) == agentRouteMissing }

// dagNoticeKnown reports whether a notice was already queued or delivered in
// the conversation it was sent to, in this process or an earlier one. A
// rollover may have continued that conversation before the notice was read, and
// an archived one still counts; a deleted one has nothing. The caller holds
// the conversation's lease.
func (s *Store) dagNoticeKnown(ctx context.Context, sent, id seam.OpaqueID) (bool, error) {
	f := s.flight()
	f.mu.Lock()
	known := f.wakes[id] != nil || f.inbox[id] != nil
	f.mu.Unlock()
	if known {
		return true, nil
	}
	for _, conversation := range s.rolloverChain(ctx, sent) {
		files, err := s.archiveTranscriptView(conversation)
		var deleted *NotFoundError
		if errors.As(err, &deleted) {
			continue
		}
		if err == nil {
			err = files.checkRetainedInboxIdentity(conversation, id)
		}
		if err != nil {
			if admissionErrorCause(err) == "inbox_item_identity_conflict" {
				return true, nil
			}
			return false, err
		}
	}
	return false, nil
}

func dagNoticeSource(hold seam.InboxDAGHold) string {
	if hold.IsHold() {
		return "DAG hold notice"
	}
	return "DAG run notice"
}

// dagNoticeUnread tells the Jobs authority that Main was archived or deleted
// before a notice was read, so the run owes it to the new Main. False leaves the item: it is settled only once the run holds that
// debt again.
func (s *Store) dagNoticeUnread(ctx context.Context, item seam.InboxItem) bool {
	if item.DAGHold == nil || s.dagNoticeLost == nil {
		return true
	}
	if err := s.dagNoticeLost(ctx, item.ItemID, *item.DAGHold); err != nil {
		s.dagNoticeRefused.Fail(dagHoldLog(s.log, *item.DAGHold, item.ConversationID, item.ItemID), slog.LevelWarn, "return:"+string(item.ItemID), "",
			"DAG hold notice not handed back to its run", "cause", admissionErrorCause(err), "error", err.Error(), "effect", "the notice stays saved here and is handed back again later")
		return false
	}
	s.dagNoticeRefused.Clear("return:" + string(item.ItemID))
	return true
}

// takeBackSettledNotices settles the run notices of a new claim that were
// answered while they waited. It then undoes the claim, and the host gathers
// again without them. The claim already holds its items when it asks, so no
// answer can fall between the question and the taking. Caller holds f.mu, which
// is free while the run is asked and the notice is settled.
func (s *Store) takeBackSettledNotices(ctx context.Context, f *flightMemory, a *inboxClaimAttempt) error {
	var over []seam.OpaqueID
	for _, item := range a.original {
		if item.DAGHold == nil || item.EditedBy != "" || s.dagNoticeOver == nil {
			continue
		}
		_ = inboxClaimIO(ctx, f, a, func() error {
			if s.dagNoticeOver(*item.DAGHold) {
				over = append(over, item.ItemID)
			}
			return nil
		})
	}
	if len(over) == 0 {
		return nil
	}
	s.abortInboxClaimLocked(context.WithoutCancel(ctx), f, a, dagNoticeSettled)
	f.mu.Unlock()
	err := s.FinishInbox(ctx, over, "", seam.InboxStateCancelled, dagNoticeSettled)
	f.mu.Lock()
	if err != nil {
		return err
	}
	return inboxClaimBatchChanged()
}

func dagHoldLog(log *slog.Logger, hold seam.InboxDAGHold, conversation, item seam.OpaqueID) *slog.Logger {
	return log.With("module", "dag", "receipt", true, "run_id", hold.RunID, "task_id", hold.TaskID, "attempt_id", hold.AttemptID,
		"kind", hold.Kind, "hold_id", hold.HoldID, "generation", hold.Generation, "conversation_id", conversation, "item_id", item)
}

func (s *Store) logDAGHoldDelivery(item seam.InboxItem, batchSize int) {
	log := dagHoldLog(s.log, *item.DAGHold, item.ConversationID, item.ItemID).With("operation_id", item.OperationID, "batch_size", batchSize)
	switch item.State {
	case seam.InboxStateDelivered:
		log.Info("DAG hold inbox delivered")
	case seam.InboxStateFailed, seam.InboxStateCancelled, seam.InboxStateRemoved:
		if item.Cause == dagNoticeSettled {
			log.Info("DAG hold inbox notice taken back", "cause", item.Cause, "effect", "no turn is started for it")
			return
		}
		log.Warn("DAG hold inbox refused", "cause", item.Cause, "state", item.State)
	}
}
