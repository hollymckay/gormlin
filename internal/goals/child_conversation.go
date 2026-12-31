package goals

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A goal's child conversations are the conversations its delegated work runs
// in: a spawned child agent's, a Jobs worker's, and theirs in turn. The first
// delegated turn there records the conversation on its child record. A turn
// that starts there later (woken by an agent message, a Jobs result or review
// feedback, or typed by the person) is that goal's delegated work while the
// goal runs. While the goal is paused, out of budget or stopped, automatic
// work queued there waits (GoalChildConversationHold); the person's own input
// runs and is not counted.

func addGoalID(ids []seam.OpaqueID, id seam.OpaqueID) []seam.OpaqueID {
	if slices.Contains(ids, id) {
		return ids
	}
	return append(ids, id)
}

// ChildConversationGoals names the goals whose children ran in the
// conversation. Check the working set and exact terminal links only.
func (s *Store) ChildConversationGoals(conversation seam.OpaqueID) ([]seam.OpaqueID, error) {
	owners, err := s.childConversationOwners(conversation)
	var ids []seam.OpaqueID
	for _, owner := range owners {
		ids = addGoalID(ids, owner.goal)
	}
	return ids, err
}

type childConversationOwner struct{ goal, origin seam.OpaqueID }

func (s *Store) childConversationOwners(conversation seam.OpaqueID) ([]childConversationOwner, error) {
	if err := s.indexWorking(context.Background()); err != nil {
		return nil, err
	}
	if err := s.indexLinks(context.Background(), "child", conversation); err != nil {
		return nil, err
	}
	s.attr.mu.Lock()
	defer s.attr.mu.Unlock()
	return slices.Clone(s.attr.conv[conversation]), nil
}

func (s *Store) indexChildConversation(conversation seam.OpaqueID, owner childConversationOwner) {
	s.attr.mu.Lock()
	if !slices.Contains(s.attr.conv[conversation], owner) {
		s.attr.conv[conversation] = append(s.attr.conv[conversation], owner)
	}
	delete(s.attr.legacyChildren, owner.origin)
	s.attr.mu.Unlock()
}

// The saved child admission can retry a failed link on a later wake.
func (s *Store) noteChildConversation(reply seam.GoalExecutionCaptureReply, err error) (seam.GoalExecutionCaptureReply, error) {
	snap := reply.Snapshot
	if err == nil && reply.Selected && snap.WorkRole == "delegated" && snap.WorkOriginID != "" && snap.ConversationID != "" {
		// Link failures carry a durable source for retry and are logged by the writer.
		_ = s.recordChildConversation(snap.GoalID, snap.WorkOriginID, snap.ConversationID, "delegated_capture")
	}
	return reply, err
}

// captureChildConversation selects the goal whose child conversation this is,
// for a turn that is not itself delegated by a parent operation. handled is
// false when the conversation is no goal's child conversation. The caller
// holds the operation's lock (CaptureGoalExecution).
func (s *Store) captureChildConversation(request seam.GoalExecutionCapture) (seam.GoalExecutionCaptureReply, bool, error) {
	goalIDs, err := s.ChildConversationGoals(request.ConversationID)
	if err != nil || len(goalIDs) == 0 {
		return seam.GoalExecutionCaptureReply{}, err != nil, err
	}
	notCounted := func(reason string, attrs ...any) (seam.GoalExecutionCaptureReply, bool, error) {
		s.recordSelection(request, reason)
		s.logEvent("goal execution selection observed", append([]any{"receipt", true, "operation_id", request.OperationID, "outcome", reason,
			"conversation_id", request.ConversationID, "goal_ids", goalIDs, "effect", "the turn runs; its usage is not counted against the goal"}, attrs...)...)
		return seam.GoalExecutionCaptureReply{Reason: reason}, true, nil
	}
	if len(goalIDs) > 1 {
		return notCounted("child_conversation_ambiguous")
	}
	g, err := s.loadForUpdate(goalIDs[0])
	if isMissingGoal(err) {
		return seam.GoalExecutionCaptureReply{}, false, nil
	}
	if err != nil {
		return seam.GoalExecutionCaptureReply{}, true, err
	}
	if state := g.body.State; childGoalHeld(g) || (state != seam.GoalActive && state != seam.GoalBlocked) || s.goalStopping(g.id()) {
		return notCounted("child_goal_not_active", "goal_state", state)
	}
	idx := -1
	// An assignment verified while paused is indexed, not written to the
	// paused goal. Recheck its exact child link after resume.
	s.attr.mu.Lock()
	owners := s.attr.conv[request.ConversationID]
	for i, c := range g.body.Children {
		if slices.Contains(c.ConversationIDs, request.ConversationID) || slices.Contains(owners, childConversationOwner{g.id(), c.WorkOriginID}) {
			idx = i // the newest child that ran here decides
		}
	}
	s.attr.mu.Unlock()
	if idx < 0 {
		return notCounted("child_conversation_unattributable")
	}
	c := g.body.Children[idx]
	record, ok := g.specAt(c.GoalRevision)
	if !ok {
		return notCounted("child_conversation_unattributable", "goal_revision", c.GoalRevision)
	}
	snapshot := seam.GoalExecutionSnapshot{OperationID: request.OperationID, GoalID: g.id(), GoalRevision: c.GoalRevision, PrincipalID: request.PrincipalID,
		StandingAgentID: g.body.StandingAgentID, ConversationID: request.ConversationID, WorkRole: "delegated",
		ParentOperationID: c.ParentOperationID, WorkOriginID: c.WorkOriginID, Spec: record.Spec, CapturedAt: time.Now().UTC()}
	resolveSnapshotAuthority(g, &snapshot)
	s.ops.putSnapshot(snapshot)
	s.logEvent("goal execution snapshot captured", "receipt", true, "operation_id", snapshot.OperationID, "goal_id", snapshot.GoalID,
		"goal_revision", snapshot.GoalRevision, "work_role", snapshot.WorkRole, "work_origin_id", snapshot.WorkOriginID,
		"conversation_id", request.ConversationID, "cause", "goal_child_conversation")
	return seam.GoalExecutionCaptureReply{Selected: true, Snapshot: snapshot}, true, nil
}

// GoalChildConversationHold reports whether automatic work queued in the
// conversation waits for the goal whose child ran there: a paused goal, one
// out of budget, and a stopped one hold it. goalID and state name the goal
// that decided. An unreadable index or owner holds the automatic work.
func (s *Store) GoalChildConversationHold(ctx context.Context, conversation seam.OpaqueID) (seam.OpaqueID, seam.GoalState, bool, error) {
	goalIDs, err := s.ChildConversationGoals(conversation)
	if err != nil {
		return "", "", true, err
	}
	var lastID seam.OpaqueID
	var last seam.GoalState
	for _, id := range goalIDs {
		stopping := s.goalStopping(id)
		state, err := s.currentGoalState(id)
		if isMissingGoal(err) {
			continue
		}
		if err != nil {
			return id, "", true, err
		}
		if state != seam.GoalStopped && (stopping || s.goalStopping(id)) {
			return id, seam.GoalStopping, true, nil
		}
		if state == seam.GoalPaused || state == seam.GoalBudgetExhausted || state == seam.GoalStopped {
			return id, state, true, nil
		}
		if state == seam.GoalBlocked {
			g, err := s.loadForUpdate(id)
			if err != nil || childGoalHeld(g) {
				return id, state, true, err
			}
		}
		lastID, last = id, state
	}
	return lastID, last, false, nil
}

// currentGoalState reads a goal's state from the in-memory goal cache when it
// holds the goal, else from the goal file.
func (s *Store) currentGoalState(id seam.OpaqueID) (seam.GoalState, error) {
	s.cache.mu.Lock()
	job, cached := s.cache.jobs[string(id)]
	s.cache.mu.Unlock()
	if cached {
		var body struct {
			State seam.GoalState `json:"state"`
		}
		if json.Unmarshal(job.Body, &body) == nil && body.State != "" {
			return body.State, nil
		}
	}
	g, err := s.loadForUpdate(id)
	if err != nil {
		return "", err
	}
	return g.body.State, nil
}
