package jobs

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) ListHeldJobResults(ctx context.Context, principal seam.OpaqueID, machine string) (seam.HeldJobResultList, error) {
	if principal == "" || machine == "" {
		return seam.HeldJobResultList{}, jobErr(seam.CodeJobDenied, "held job results require a selected principal and machine")
	}
	// An explicit review includes both homes, even legacy holds archived before
	// result protection. Check them here rather than scanning the archive at boot.
	files, err := s.jobs.ListRetainedStrict(Kind)
	if err != nil {
		return seam.HeldJobResultList{}, storeErr("list retained command jobs", err)
	}
	out := seam.HeldJobResultList{Results: []seam.HeldJobResultSummary{}}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return seam.HeldJobResultList{}, err
		}
		if file.Kind != Kind {
			continue
		}
		row, err := decodeBody(file, seam.JobTarget{})
		if err != nil {
			return seam.HeldJobResultList{}, err
		}
		if !finalResultHold(row.Delivery) {
			continue
		}
		delivery, status, err := s.evaluateResultParent(ctx, row)
		if err != nil {
			return seam.HeldJobResultList{}, err
		}
		if !finalResultHold(&delivery) || row.Record.Producer.PrincipalID != principal || row.Record.Owner.MachineID != machine {
			continue
		}
		parent := delivery.Result.Parent
		out.Results = append(out.Results, seam.HeldJobResultSummary{
			JobID: row.Record.JobID, ResultID: row.Delivery.ResultID,
			ParentConversationID: parent.Conversation.ConversationID, ParentOperationID: parent.OperationID,
			ParentWorkOriginID: idValue(parent.ParentWorkOriginID), HeldCause: delivery.ReasonCode,
			ParentStatus: status,
		})
	}
	return out, nil
}

func (s *Store) ResolveHeldJobResult(ctx context.Context, command seam.HeldJobResultResolveCommand) (seam.HeldJobResultResolveReply, error) {
	if command.ResultID == "" || command.Actor == "" || command.PrincipalID == "" || command.OwnerMachineID == "" ||
		(command.Choice != seam.JobResultChoiceDeliver && command.Choice != seam.JobResultChoiceDismiss) {
		return seam.HeldJobResultResolveReply{}, jobErr(seam.CodeJobInvalid, "held result resolution identity or choice is invalid")
	}
	row, err := s.resultByID(ctx, command.ResultID)
	if err != nil {
		return seam.HeldJobResultResolveReply{}, err
	}
	if row.Record.Producer.PrincipalID != command.PrincipalID || row.Record.Owner.MachineID != command.OwnerMachineID {
		return seam.HeldJobResultResolveReply{}, jobErr(seam.CodeJobDenied, "held result is outside the selected principal and machine")
	}
	if row.Delivery == nil {
		return seam.HeldJobResultResolveReply{}, jobErr(seam.CodeJobMissing, "held job result was not found")
	}
	if row.Delivery.Resolution != nil && row.Delivery.Resolution.State == seam.JobResultResolutionSettled {
		return alreadyResolvedReply(row), nil
	}
	if row.Delivery.State != seam.JobResultHeld {
		return seam.HeldJobResultResolveReply{}, jobErr(seam.CodeJobConflict, "job result is not held for review")
	}
	if !JobResultHoldIsFinal(row.Delivery.ReasonCode) {
		// The host still retries this delivery itself; an operator choice now
		// would race it.
		return seam.HeldJobResultResolveReply{}, resultResolutionRefusal("result_will_retry")
	}
	resolution := seam.JobResultResolution{Choice: command.Choice, Actor: command.Actor, State: seam.JobResultResolutionSettled}
	if row.Delivery.Resolution != nil {
		if row.Delivery.Resolution.Choice != command.Choice {
			return seam.HeldJobResultResolveReply{}, resultResolutionRefusal("resolution_in_progress")
		}
		resolution = *row.Delivery.Resolution
	} else if command.Choice == seam.JobResultChoiceDeliver {
		status := s.parentStatusFor(ctx, row.Delivery.Result.Parent)
		switch status.State {
		case seam.JobResultParentEnded, seam.JobResultParentConversationGone:
			if err := s.settleParentEnded(ctx, row, status, nil); err != nil {
				return seam.HeldJobResultResolveReply{}, err
			}
			if status.State == seam.JobResultParentConversationGone {
				return seam.HeldJobResultResolveReply{}, resultResolutionRefusal("parent_conversation_gone")
			}
			return seam.HeldJobResultResolveReply{}, resultResolutionRefusal("parent_work_ended")
		}
		// An unreadable parent status does not block a manual delivery: the
		// operator chooses, the duplicate risk is already accepted (held_review B3).
		_, inbox := s.resolutionDependencies()
		if inbox == nil {
			return seam.HeldJobResultResolveReply{}, resultResolutionRefusal("manual_inbox_unavailable")
		}
		resolution = seam.JobResultResolution{Choice: command.Choice, Actor: command.Actor,
			State: seam.JobResultResolutionPrepared, InboxItemID: seam.NewOpaqueID(), DuplicateAccepted: true, CreatedAt: now()}
		row, err = s.saveHeldResultResolution(ctx, command, row, resolution)
		if err != nil {
			return seam.HeldJobResultResolveReply{}, err
		}
		// A concurrent caller may have saved its resolution first; adopt the
		// saved one so every caller delivers the same inbox item and the inbox
		// dedupes it to one wake (held_review B1).
		if reply, done, adopted := adoptSavedResolution(row, command); done {
			return reply.reply, reply.err
		} else {
			resolution = adopted
		}
	} else {
		resolution.CreatedAt, resolution.ResolvedAt = now(), now()
		resolution.Cause = "operator_dismissed"
		saved, err := s.saveHeldResultResolution(ctx, command, row, resolution)
		if err != nil {
			return seam.HeldJobResultResolveReply{}, err
		}
		if saved.Delivery.Resolution != nil && saved.Delivery.Resolution.InboxItemID != resolution.InboxItemID ||
			saved.Delivery.Resolution != nil && saved.Delivery.Resolution.CreatedAt != resolution.CreatedAt {
			// Another caller resolved first (held_review B1).
			if reply, done, _ := adoptSavedResolution(saved, command); done {
				return reply.reply, reply.err
			}
		}
		return resolutionReply(saved, resolution, "resolved"), nil
	}

	if resolution.State == seam.JobResultResolutionPrepared {
		_, inbox := s.resolutionDependencies()
		if inbox == nil {
			return seam.HeldJobResultResolveReply{}, resultResolutionRefusal("manual_inbox_unavailable")
		}
		if _, err := inbox.DeliverHeldJobResult(ctx, *row.Delivery, resolution.InboxItemID); err != nil {
			s.log.ErrorContext(ctx, "held job result inbox delivery failed", "module", "jobs", "result_id", row.Delivery.ResultID,
				"job_id", row.Record.JobID, "parent_operation_id", row.Delivery.Result.Parent.OperationID,
				"inbox_item_id", resolution.InboxItemID, "cause", jobResultStatusCause(err),
				"effect", "the same inbox item identity is retained for a safe retry")
			return seam.HeldJobResultResolveReply{}, err
		}
		resolution.State, resolution.ResolvedAt = seam.JobResultResolutionSettled, now()
		row, err = s.finishHeldResultDelivery(ctx, command, row, resolution)
		if err != nil {
			return seam.HeldJobResultResolveReply{}, err
		}
		s.log.InfoContext(ctx, "job result resolution receipt", "module", "jobs", "receipt", true,
			"result_id", row.Delivery.ResultID, "job_id", row.Record.JobID,
			"parent_conversation_id", row.Delivery.Result.Parent.Conversation.ConversationID,
			"parent_operation_id", row.Delivery.Result.Parent.OperationID,
			"parent_work_origin_id", row.Delivery.Result.Parent.ParentWorkOriginID,
			"choice", resolution.Choice, "actor", resolution.Actor,
			"inbox_item_id", resolution.InboxItemID, "duplicate_accepted", resolution.DuplicateAccepted)
		return resolutionReply(row, resolution, "resolved"), nil
	}
	s.log.InfoContext(ctx, "job result resolution receipt", "module", "jobs", "receipt", true,
		"result_id", row.Delivery.ResultID, "job_id", row.Record.JobID,
		"parent_conversation_id", row.Delivery.Result.Parent.Conversation.ConversationID,
		"parent_operation_id", row.Delivery.Result.Parent.OperationID,
		"parent_work_origin_id", row.Delivery.Result.Parent.ParentWorkOriginID,
		"choice", resolution.Choice, "actor", resolution.Actor, "cause", resolution.Cause)
	return resolutionReply(row, resolution, "resolved"), nil
}

func (s *Store) saveHeldResultResolution(ctx context.Context, command seam.HeldJobResultResolveCommand, snapshot body, resolution seam.JobResultResolution) (body, error) {
	finish, err := s.beginMutation(ctx, snapshot.Record.JobID)
	if err != nil {
		return body{}, err
	}
	s.mu.Lock()
	defer s.unlockMutation(finish)
	fresh, err := s.loadRetained(snapshot.Record.JobTarget)
	if err != nil {
		return body{}, err
	}
	if fresh.Record.Producer.PrincipalID != command.PrincipalID || fresh.Record.Owner.MachineID != command.OwnerMachineID ||
		fresh.Delivery == nil || fresh.Delivery.ResultID != command.ResultID || fresh.Delivery.State != seam.JobResultHeld {
		return body{}, jobErr(seam.CodeJobConflict, "held job result changed while the resolution was admitted")
	}
	if fresh.Delivery.Resolution != nil {
		return fresh, nil
	}
	fresh.Delivery.Resolution = &resolution
	fresh.Delivery.Revision++
	fresh.Delivery.UpdatedAt = now()
	if resolution.Choice == seam.JobResultChoiceDismiss {
		fresh.Delivery.State = seam.JobResultDismissed
		fresh.Delivery.ReasonCode = resolution.Cause
	}
	if err := s.saveMutation(fresh); err != nil {
		return body{}, err
	}
	if resolution.Choice == seam.JobResultChoiceDismiss {
		if id, queued := s.outboxByJob[fresh.Record.JobTarget]; queued {
			delete(s.outbox, id)
			delete(s.outboxByJob, fresh.Record.JobTarget)
		}
	}
	return fresh, nil
}

func (s *Store) finishHeldResultDelivery(ctx context.Context, command seam.HeldJobResultResolveCommand, snapshot body, resolution seam.JobResultResolution) (body, error) {
	finish, err := s.beginMutation(ctx, snapshot.Record.JobID)
	if err != nil {
		return body{}, err
	}
	s.mu.Lock()
	defer s.unlockMutation(finish)
	fresh, err := s.loadRetained(snapshot.Record.JobTarget)
	if err != nil {
		return body{}, err
	}
	if fresh.Delivery == nil || fresh.Delivery.ResultID != command.ResultID || fresh.Delivery.Resolution == nil ||
		fresh.Delivery.Resolution.InboxItemID != resolution.InboxItemID {
		return body{}, jobErr(seam.CodeJobConflict, "held job result delivery receipt changed before settlement")
	}
	if fresh.Delivery.Resolution.State == seam.JobResultResolutionSettled {
		return fresh, nil
	}
	fresh.Delivery.State = seam.JobResultDelivered
	fresh.Delivery.ReasonCode = "manual_delivery"
	fresh.Delivery.Resolution = &resolution
	fresh.Delivery.Revision++
	fresh.Delivery.UpdatedAt = now()
	if err := s.saveMutation(fresh); err != nil {
		return body{}, err
	}
	if id, queued := s.outboxByJob[fresh.Record.JobTarget]; queued {
		delete(s.outbox, id)
		delete(s.outboxByJob, fresh.Record.JobTarget)
	}
	return fresh, nil
}
