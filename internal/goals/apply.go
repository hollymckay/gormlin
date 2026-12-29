package goals

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) ApplyGoal(ctx context.Context, command seam.GoalCommand, caller seam.GoalCommandContext) (result seam.GoalReceipt, resultErr error) {
	defer func() {
		if resultErr != nil {
			s.logApply(seam.GoalReceipt{GoalID: command.GoalID, CommandID: command.CommandID,
				Action: command.Action, Actor: caller.Actor, SourceOperation: caller.SourceOperationID}, "failed", resultErr)
		}
	}()
	if s == nil || s.homes == nil {
		return seam.GoalReceipt{}, fmt.Errorf("goals: authority unavailable")
	}
	if err := validateCommand(command, caller); err != nil {
		return seam.GoalReceipt{}, err
	}
	if err := validatePayload(command); err != nil {
		return seam.GoalReceipt{}, err
	}
	if command.Progress != nil && strings.TrimSpace(command.Progress.Summary) == "" {
		return seam.GoalReceipt{}, refuse(seam.CodeJobInvalid, "goals: progress needs a concrete summary")
	}
	if command.Action == seam.GoalProgressAction && command.Progress == nil {
		return seam.GoalReceipt{}, refuse(seam.CodeJobInvalid, "goals: progress action needs progress content")
	}
	if command.Action == seam.GoalRevise && command.Spec == nil {
		return seam.GoalReceipt{}, refuse(seam.CodeJobInvalid, "goals: revise needs a full specification")
	}
	if command.Action == seam.GoalComplete && (command.Completion == nil || strings.TrimSpace(command.Completion.Summary) == "") {
		return seam.GoalReceipt{}, refuse(seam.CodeJobInvalid, "goals: completion needs a concrete result summary")
	}
	now := time.Now().UTC()
	asked := time.Now()
	var lockWait time.Duration
	var g *goal
	var err error
	var before seam.GoalState
	var movedFrom seam.OpaqueID
	if command.Action == seam.GoalCreate {
		// A create looks across goals (one live goal per conversation, one goal per plan origin), so creates
		// take turns; the new goal's own lock is taken once its id exists. Nothing else waits on this.
		s.cross.create.Lock()
		defer s.cross.create.Unlock()
		if caller.PlanOrigin != nil {
			if prior, found, e := s.existingPlanGoal(command, caller); e != nil || found {
				return prior, e
			}
		}
		if g, err = s.newGoal(ctx, command, caller, now); err != nil {
			return seam.GoalReceipt{}, err
		}
		unlock, wait := s.lockGoalTimed(g.id(), "apply_create")
		defer unlock()
		lockWait = wait
	} else {
		if command.GoalID == "" {
			return seam.GoalReceipt{}, refuse(seam.CodeJobInvalid, "goals: goal id is required")
		}
		if command.Action == seam.GoalMove {
			// A move checks the destination chat against every goal, so it takes turns with creates (same lock order).
			s.cross.create.Lock()
			defer s.cross.create.Unlock()
		}
		// Only this goal's own writers can make this wait: a pause, stop or resume never queues behind another goal.
		unlock, wait := s.lockGoalTimed(command.GoalID, "apply_"+string(command.Action))
		defer unlock()
		lockWait = wait
		if g, err = s.loadForUpdate(command.GoalID); err != nil {
			return seam.GoalReceipt{}, err
		}
		if command.Action == seam.GoalStop && caller.PlanOrigin != nil {
			if prior, found, e := existingPlanStop(g, command); e != nil || found {
				return prior, e
			}
		}
		before = g.body.State
		if err = authorizeLifecycle(g, command, caller); err != nil {
			return seam.GoalReceipt{}, err
		}
		if command.Action == seam.GoalResume && caller.StartupResume {
			for _, prior := range g.body.Receipts {
				if prior.CommandID == command.CommandID && prior.Action == seam.GoalResume {
					return prior, nil
				}
			}
		}
		if command.Action == seam.GoalMove {
			if movedFrom, err = s.applyMove(ctx, g, &command, caller); err != nil {
				return seam.GoalReceipt{}, err
			}
		} else if err = s.applyToExisting(g, command, caller); err != nil {
			return seam.GoalReceipt{}, err
		}
	}
	if command.Progress != nil {
		progress := *command.Progress
		progress.ReportedAt = now
		command.Progress = &progress
	}
	revision := g.commitRevision(now)
	refs := append([]seam.GoalOperationReference(nil), caller.ActiveOperations...)
	if command.Action == seam.GoalStop {
		// The Stop already cancelled the primary operations it saw before this save (runtime stopGoal).
		// Any captured since are listed here, under the goal's lock, so the Stop cancels them after the save.
		refs = s.appendCapturedPrimaryOperations(g.id(), caller.PrincipalID, refs)
	}
	receipt := seam.GoalReceipt{ReceiptID: seam.NewOpaqueID(), CommandID: command.CommandID, GoalID: g.id(), Revision: revision,
		State: g.body.State, Action: command.Action, Actor: caller.Actor, SourceOperation: caller.SourceOperationID,
		SourceConversation: caller.SourceConversationID, SourceHumanMessage: caller.SourceHumanMessageID,
		ObservedGoalRevision: command.GoalRevision, CreatedAt: now, OperationRefs: refs, Cancellation: "not_requested",
		Completion: command.Completion, Blocker: command.Blocker, Reason: command.Reason}
	if command.Action == seam.GoalCreate && caller.Actor == seam.GoalActorPrimaryAgent {
		receipt.AgentAuthority = caller.AgentAuthority
	}
	if caller.Actor == seam.GoalActorPrimaryAgent {
		receipt.ActorAgentID = caller.StandingAgentID
	}
	if command.Action == seam.GoalStop {
		receipt.Cancellation = "cancellation_dispatch_pending"
		receipt.ChildOriginRefs = append([]seam.GoalChildOriginReference(nil), caller.ChildOriginRefs...)
		for _, ref := range refs {
			if ref.OperationID != "" && !hasCancellation(g, ref.OperationID) {
				g.body.Cancellations = append(g.body.Cancellations, seam.GoalCancellationObservation{
					GoalID: g.id(), OperationID: ref.OperationID, State: "dispatch_pending", BootEpoch: s.epoch, ObservedAt: now})
			}
		}
	}
	g.body.Receipts = append(g.body.Receipts, receipt)
	if isLifecycleControl(command.Action) || g.body.State != seam.GoalActive {
		g.body.StartupResumeReceipt = ""
	}
	if command.Action == seam.GoalResume && caller.StartupResume {
		g.body.StartupResumeReceipt = receipt.ReceiptID
	}
	if command.Progress != nil {
		g.body.Progress = append(g.body.Progress, progressRecord{Revision: revision, Progress: *command.Progress})
	}
	if err = s.save(g); err != nil {
		return seam.GoalReceipt{}, err
	}
	if command.Action == seam.GoalMove {
		s.recordSavedMove(ctx, receipt, movedFrom, g.body.Original)
	} else if before != receipt.State {
		s.logCommandStateChange(receipt, before, g.body.Blocker)
	} else {
		s.logApply(receipt, "applied", nil)
	}
	if isLifecycleControl(command.Action) {
		s.logControlSaved(receipt, caller, before, command.GoalRevision, lockWait, time.Since(asked))
	}
	if g.body.StartupResumeReceipt == receipt.ReceiptID {
		s.logEvent("goal resume saved before continuation owner ready", "receipt", true, "goal_id", receipt.GoalID,
			"command_id", receipt.CommandID, "receipt_id", receipt.ReceiptID, "goal_revision", receipt.Revision)
	}
	if command.Action == seam.GoalCreate {
		s.adoptCreatingOperation(g, caller, revision, now)
	}
	return receipt, nil
}

func (s *Store) newGoal(ctx context.Context, command seam.GoalCommand, caller seam.GoalCommandContext, now time.Time) (*goal, error) {
	if command.Spec == nil {
		return nil, refuse(seam.CodeJobInvalid, "goals: create requires a full specification")
	}
	if command.GoalID != "" {
		return nil, refuse(seam.CodeJobInvalid, "goals: goal id is host-minted")
	}
	spec := *command.Spec
	spec.Steps = append([]seam.GoalStep(nil), spec.Steps...)
	defaultMissingStepStatuses(spec.Steps)
	if err := validateSpec(spec, caller.PrincipalID, nil); err != nil {
		return nil, err
	}
	if a := caller.AgentAuthority; a != nil && a.StandingAgentID != spec.Target.StandingAgentID {
		return nil, refuse(seam.CodeJobInvalid, "goals: an agent may set a goal only for itself in its own conversation")
	}
	if caller.Actor == seam.GoalActorPrimaryAgent {
		if err := s.refuseSecondGoal(ctx, spec, caller.PrincipalID); err != nil {
			return nil, err
		}
	}
	normalizeSpecTarget(&spec, caller.PrincipalID)
	original := spec.Target.Original
	spec.Target.Current = original
	spec.Target.SuccessorLinks = []seam.GoalTargetSuccessor{}
	spec.Target.ChainState = "original"
	spec.Target.ChainReason = ""
	spec.Target.PrincipalID = caller.PrincipalID
	g := &goal{}
	g.job.ID, g.job.CreatedAt = string(seam.NewOpaqueID()), now
	if caller.PlanOrigin != nil {
		g.job.ID = caller.PlanOrigin.GoalID
	}
	g.body = goalBody{PlanOrigin: caller.PlanOrigin, PrincipalID: caller.PrincipalID, StandingAgentID: spec.Target.StandingAgentID, Original: original,
		Spec: spec, State: seam.GoalActive}
	return g, nil
}

func (s *Store) applyToExisting(g *goal, command seam.GoalCommand, caller seam.GoalCommandContext) error {
	if command.Spec != nil {
		spec := *command.Spec
		spec.Steps = append([]seam.GoalStep(nil), spec.Steps...)
		// A revise never retargets a goal (move does that), so the saved target
		// is kept whatever the command carried. Refusing a mismatch only ever
		// refused the goal's own agent after its conversation moved on
		// (gormlin_bugs:481).
		if command.Action == seam.GoalRevise && caller.Actor == seam.GoalActorPrimaryAgent && g.body.StandingAgentID != caller.StandingAgentID {
			return refuse(seam.CodeJobInvalid, "goals: this goal belongs to another agent; only its own agent or the operator may revise it")
		}
		if command.Action == seam.GoalRevise {
			spec.Target = g.body.Spec.Target
		}
		defaultMissingStepStatuses(spec.Steps)
		if err := validateSpec(spec, caller.PrincipalID, g.body.Spec.Budgets); err != nil {
			return err
		}
		if command.Action == seam.GoalRevise && caller.Actor != seam.GoalActorOperator && !caller.DirectHumanRequest &&
			!reviseOnlyChangesSteps(g.body.Spec, spec) {
			return refuse(seam.CodeJobInvalid, "goals: changing more than the steps requires direct human intent")
		}
		g.body.Spec = spec
		normalizeSpecTarget(&g.body.Spec, caller.PrincipalID)
	}
	if err := s.applyStepProgress(g, command.Progress, caller); err != nil {
		return err
	}
	blocker := ""
	if g.body.Blocker != nil {
		blocker = mustJSON(g.body.Blocker)
	}
	state, blocker, err := applyState(command, g.body.State, blocker)
	if err != nil {
		return err
	}
	g.body.State = state
	g.body.Blocker = nil
	if blocker != "" {
		var b seam.GoalBlocker
		if err = jsonUnmarshal(blocker, &b); err != nil {
			return err
		}
		g.body.Blocker = &b
	}
	return nil
}

func hasCancellation(g *goal, operation seam.OpaqueID) bool {
	for _, c := range g.body.Cancellations {
		if c.OperationID == operation {
			return true
		}
	}
	return false
}

func (s *Store) appendCapturedPrimaryOperations(goalID, principalID seam.OpaqueID, refs []seam.GoalOperationReference) []seam.GoalOperationReference {
	primary := s.ops.primarySnapshots(goalID)
	sort.Slice(primary, func(i, j int) bool {
		if !primary[i].CapturedAt.Equal(primary[j].CapturedAt) {
			return primary[i].CapturedAt.Before(primary[j].CapturedAt)
		}
		return primary[i].OperationID < primary[j].OperationID
	})
	for _, snap := range primary {
		found := false
		for i := range refs {
			if refs[i].OperationID == snap.OperationID {
				refs[i].Role, refs[i].WorkOriginID = "primary", ""
				found = true
				break
			}
		}
		if !found {
			refs = append(refs, seam.GoalOperationReference{OperationID: snap.OperationID, Role: "primary"})
		}
	}
	return refs
}
