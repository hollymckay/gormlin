package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) PublishChildResult(ctx context.Context, producer *WorkProducer, input seam.ChildResultPublishCommand) (out seam.ChildResultPublication, err error) {
	return s.PublishChildResultWithHook(ctx, producer, input, nil)
}

// PublishChildResultWithHook lets an owner join a terminal source fact to the
// moment the canonical inbox wake is admitted. The hook runs after the wake
// and frame are in place, or after the quiet record of a result that the
// fan-in rule (decideChildWake) keeps from waking the parent.
func (s *Store) PublishChildResultWithHook(ctx context.Context, producer *WorkProducer, input seam.ChildResultPublishCommand, hook func(context.Context, seam.ChildResultDisposition) error) (out seam.ChildResultPublication, err error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	if err = producer.validFor(s); err != nil {
		return out, err
	}
	cmd, err := canonicalizeChildPublication(input)
	if err != nil {
		return out, err
	}
	defer func() {
		if err != nil {
			refusalLog(s.log, err, "conversation.child.result_publication_refused", "module", "conversation", "command_id", safeLogID(cmd.CommandID), "result_id", safeLogID(cmd.ResultID), "code", admissionErrorCode(err), "cause_type", admissionErrorCause(err))
		}
	}()
	st, err := s.children()
	if err != nil {
		return out, err
	}
	obs, err := readChildResult(ctx, producer, cmd.ResultID)
	if err != nil {
		return out, err
	}
	registeredOrigin := obs.ChildWorkOriginID
	finish, err := s.homes.Jobs.BeginOwnerOperation(ctx, string(registeredOrigin))
	if err != nil {
		return out, err
	}
	defer finishAfterStateNotifications(ctx, finish)
	finishPublication, err := claimChildPublication(st, cmd.ResultID)
	if err != nil {
		return out, err
	}
	defer finishPublication()
	st.publishMu.Lock()
	defer st.publishMu.Unlock()
	// Read again under publishMu: a closeout marker may have been stamped on
	// the result since the first read. The newest copy in memory is published.
	obs, err = readChildResult(ctx, producer, cmd.ResultID)
	if err != nil {
		return out, err
	}
	st.mu.Lock()
	_, held := st.results[obs.ResultID]
	_, earlier := st.earlier[obs.ResultID]
	st.mu.Unlock()
	if !held || earlier {
		// The restart rule is also a fence on explicit publication retries. Read
		// the existing disposition, never activate an old wake or accounting hook.
		rec, found, readErr := s.coldChild(obs.ChildWorkOriginID, true)
		if readErr != nil {
			return out, readErr
		}
		if found {
			for _, p := range rec.Publications {
				if p.ResultID == obs.ResultID {
					return p, nil
				}
			}
			for _, q := range rec.Quiet {
				if q.ResultID == obs.ResultID {
					return quietPublication(obs, q), nil
				}
			}
		}
		return out, admissionConflict("child_result_earlier_process", "This result belongs to an earlier process and remains on the child. It cannot wake the parent.")
	}
	if err := s.keepChildResultRetained(ctx, obs); err != nil {
		return out, err
	}
	// A result already published stays published: answer with that publication.
	// A result already recorded without a wake keeps that disposition.
	st.mu.Lock()
	prior, published := st.published[cmd.ResultID]
	quiet, recordedQuiet := st.quiet[cmd.ResultID]
	progress, progressing := st.progress[cmd.ResultID]
	st.mu.Unlock()
	if progressing && progress.HookPending && hook == nil {
		return out, admissionProtocol("child_publication_accounting_pending", "The retained publication still requires its owner accounting hook before settlement.")
	}
	// A receipt an earlier version wrote without progress is read as the
	// publication it records.
	if published && !progressing {
		return prior, nil
	}
	if published {
		if progressing {
			if err = s.finishChildPublicationProgress(ctx, st, progress); err != nil {
				return out, err
			}
		}
		out, err = s.readChildPublication(ctx, producer, cmd.ResultID)
		if err == nil && hook != nil && progressing && progress.Phase != "settled" {
			disposition := seam.ChildResultDisposition{Reason: "published"}
			if progressing {
				disposition = progress.Decision.disposition()
			}
			err = runChildPublicationHook(ctx, st, hook, disposition)
		}
		if err == nil && progressing {
			err = s.setChildPublicationPhase(ctx, st, cmd.ResultID, "settled")
		}
		if err == nil {
			s.log.Info("conversation.child.result_publication_existing", "module", "conversation", "result_id", prior.ResultID, "receipt_id", prior.ReceiptID, "wake_origin_id", prior.Wake.WorkOriginID)
		}
		return out, err
	}
	if recordedQuiet {
		if err = s.finishQuietChildHook(ctx, st, quiet, hook); err != nil {
			return out, err
		}
		s.log.Info("conversation.child.result_quiet_existing", "module", "conversation", "result_id", quiet.ResultID, "receipt_id", quiet.ReceiptID, "reason", quiet.Reason, "folded_into", quiet.FoldedInto)
		return quietPublication(obs, quiet), nil
	}
	if obs.Source.Kind == childSourceNativeAbandon || obs.Source.Kind == childSourceOrdinaryAbandon {
		return out, admissionProtocol("local_abandon_capture_only", "Local abandonment is an unknown outcome. It cannot publish a parent wake; explicitly retry the task after acknowledging the unknown remote effects.")
	}
	delivered := shapeChildDelivery(obs)
	decision := s.decideChildWake(obs, delivered.Transcript)
	if progressing {
		decision = progress.Decision
		decision.Wake = true
	}
	var folded []seam.OpaqueID
	if decision.Wake {
		delivered.QuietTurns, folded = st.pendingQuietFold(obs.ChildWorkOriginID)
		if progressing {
			folded = progress.Folded
		}
		if decision.Reason == wakeReasonIdle {
			delivered.Transcript.FinalTextNote = childIdleNoTextNote
		}
	}
	shaped := delivered.Transcript
	wakeInput, err := encodeChildDelivery(delivered)
	if err != nil {
		refusalLog(s.log, err, "conversation.child.result_delivery_refused", "module", "conversation", "result_id", obs.ResultID, "child_conversation_id", obs.Child.ConversationID, "parent_conversation_id", obs.Parent.ConversationID, "transcript_blocks", shaped.Blocks, "transcript_bytes", shaped.TranscriptBytes, "code", admissionErrorCode(err), "cause_type", admissionErrorCause(err))
		return out, err
	}
	logChildDeliveryShape(s, obs, shaped, wakeInput, decision)
	if !decision.Wake {
		return s.recordQuietChildResult(ctx, st, producer, cmd, obs, decision, hook)
	}
	childID := obs.ChildWorkOriginID
	wakeCmd := seam.WakeCreateCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: cmd.ProducerRevision, ParentWorkOriginID: &childID, Source: cmd.Parent, Destination: cmd.Parent, Binding: cmd.Binding, RouteModel: cmd.RouteModel, ExpectedConfigRevision: cmd.ExpectedConfigRevision, Input: wakeInput, OriginalAttachment: cmd.OriginalAttachment,
		InboxOrigin: "agent", InboxSourceRef: "child result " + string(obs.ResultID), InboxChildResult: childResultDeclaration(obs.ResultID)}
	out, err = s.publishChildWake(ctx, producer, st, cmd, obs, wakeCmd, decision, folded, hook != nil)
	if err != nil {
		return out, err
	}
	wake := out.Wake
	if len(folded) > 0 {
		s.markQuietFolded(ctx, st, obs.ChildWorkOriginID, obs.ResultID, folded)
	}
	if hook != nil && !(progressing && (progress.Phase == "settled" || progress.Phase == "review")) {
		if err = runChildPublicationHook(ctx, st, hook, seam.ChildResultDisposition{Reason: decision.Reason, Outstanding: decision.Outstanding.total(), Children: decision.Outstanding.Children + decision.Outstanding.QuietChildren, Jobs: decision.Outstanding.Jobs}); err != nil {
			return out, err
		}
	}
	if err = s.setChildPublicationPhase(ctx, st, cmd.ResultID, "settled"); err != nil {
		return out, err
	}
	s.log.Info("conversation.child.result_published", "module", "conversation", "delivery_kind", "conversation_inbox", "result_id", obs.ResultID, "child_origin_id", obs.ChildWorkOriginID, "source_receipt_id", obs.Source.ReceiptID, "receipt_id", out.ReceiptID, "wake_origin_id", wake.WorkOriginID, "wake_operation_id", wake.OperationID, "conversation_id", wake.Destination.ConversationID, "wake_sequence", wake.WakeSequence, "frame_id", out.ResultFrame.FrameID, "outcome", obs.Outcome,
		"wake_reason", decision.Reason, "final_text", shaped.FinalText, "quiet_turns_folded", len(folded))
	return out, nil
}
