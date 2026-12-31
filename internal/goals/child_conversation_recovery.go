package goals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) recordChildConversation(id, origin, conversation seam.OpaqueID, source string) error {
	owner := childConversationOwner{id, origin}
	owners, err := s.childConversationOwners(conversation)
	attrs := []any{"receipt", true, "goal_id", id, "work_origin_id", origin, "conversation_id", conversation, "source", source}
	if err != nil {
		s.logWarn("goal child conversation index unavailable", append(attrs, "cause", err.Error())...)
		return err
	}
	if slices.Contains(owners, owner) {
		return nil
	}
	var linked, saved bool
	err = s.mutate(id, func(g *goal) error {
		if conversation == g.body.Original.ConversationID || slices.Contains(g.body.MovedFrom, conversation) {
			return errNothingToSave
		}
		_, idx := findChild([]*goal{g}, origin)
		if idx < 0 {
			return fmt.Errorf("goals: work origin %s has no child link", origin)
		}
		linked = true
		if g.body.State == seam.GoalPaused || goalEnded(g) {
			return errNothingToSave
		}
		c := &g.body.Children[idx]
		if slices.Contains(c.ConversationIDs, conversation) {
			return errNothingToSave
		}
		c.ConversationIDs = append(c.ConversationIDs, conversation)
		g.trigger = "child_conversation"
		saved = true
		return nil
	})
	if errors.Is(err, errNothingToSave) {
		err = nil
	}
	if err != nil {
		s.logWarn("goal child conversation not saved", append(attrs, "cause", err.Error())...)
		return err
	}
	if linked {
		s.indexChildConversation(conversation, owner)
	}
	if saved {
		s.logEvent("goal child conversation linked", attrs...)
	}
	return nil
}

func (s *Store) RecoverGoalChildConversation(conversation seam.OpaqueID, admission seam.ChildAdmission) (bool, error) {
	id, err := s.childOwner(context.Background(), admission.WorkOriginID)
	if err != nil || id == "" {
		return false, err
	}
	return true, s.recordChildConversation(id, admission.WorkOriginID, conversation, "saved_child_assignment")
}

// Read each older unlinked origin once by exact ID, including archived
// assignments. Failures retry independently of the chat that triggered this.
func (s *Store) RecoverRetainedGoalChildren(ctx context.Context) error {
	if err := s.indexWorking(ctx); err != nil {
		return err
	}
	s.attr.childRecoveryMu.Lock()
	defer s.attr.childRecoveryMu.Unlock()
	s.attr.mu.Lock()
	legacy := maps.Clone(s.attr.legacyChildren)
	for origin, id := range legacy {
		if state := s.attr.rows[id].state; state != seam.GoalActive && state != seam.GoalBlocked {
			delete(legacy, origin)
		}
	}
	s.attr.mu.Unlock()
	for origin, id := range legacy {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.backfillRetainedChild(id, origin, "", 0)
		s.attr.mu.Lock()
		delete(s.attr.legacyChildren, origin)
		s.attr.mu.Unlock()
	}
	return nil
}

func (s *Store) ChildRecoveryError(chain []seam.OpaqueID) error {
	s.attr.mu.Lock()
	defer s.attr.mu.Unlock()
	for _, conversation := range chain {
		for _, cause := range s.attr.legacyChildFailures[conversation] {
			return cause
		}
	}
	return nil
}

func (s *Store) backfillRetainedChild(id, origin, previousConversation seam.OpaqueID, failures int) {
	conversation, err := s.retainedChildConversation(origin)
	if err == nil && conversation != "" {
		err = s.recordChildConversation(id, origin, conversation, "retained_child_assignment")
	}
	if conversation == "" {
		conversation = previousConversation
	}
	if conversation != "" {
		s.noteLegacyChildFailure(conversation, origin, err)
	}
	if err == nil || isMissingGoal(err) {
		if failures > 0 {
			s.logEvent("goal child assignment backfill recovered", "receipt", true, "goal_id", id, "work_origin_id", origin,
				"conversation_id", conversation, "retries", failures)
		}
		return
	}
	delay := 5 * time.Second << min(failures, 6)
	if failures == 0 {
		s.logWarn("goal child assignment backfill retry scheduled", "receipt", true, "goal_id", id, "work_origin_id", origin,
			"conversation_id", conversation, "retry_delay_ms", delay.Milliseconds(), "cause", err.Error())
	}
	time.AfterFunc(delay, func() { s.backfillRetainedChild(id, origin, conversation, failures+1) })
}

func (s *Store) noteLegacyChildFailure(conversation, origin seam.OpaqueID, err error) {
	s.attr.mu.Lock()
	defer s.attr.mu.Unlock()
	if err == nil || isMissingGoal(err) {
		delete(s.attr.legacyChildFailures[conversation], origin)
		if len(s.attr.legacyChildFailures[conversation]) == 0 {
			delete(s.attr.legacyChildFailures, conversation)
		}
		return
	}
	if s.attr.legacyChildFailures == nil {
		s.attr.legacyChildFailures = make(map[seam.OpaqueID]map[seam.OpaqueID]error)
	}
	if s.attr.legacyChildFailures[conversation] == nil {
		s.attr.legacyChildFailures[conversation] = make(map[seam.OpaqueID]error)
	}
	s.attr.legacyChildFailures[conversation][origin] = err
}

func (s *Store) RecoverGoalChildPredecessors(conversation seam.OpaqueID, predecessors []seam.OpaqueID) error {
	for _, predecessor := range predecessors {
		owners, err := s.childConversationOwners(predecessor)
		if err != nil {
			return err
		}
		for _, owner := range owners {
			if err := s.recordChildConversation(owner.goal, owner.origin, conversation, "committed_child_rollover"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) retainedChildConversation(origin seam.OpaqueID) (seam.OpaqueID, error) {
	jobs, err := s.jobs()
	if err != nil {
		return "", err
	}
	head, _, err := jobs.ReadBodyHead(string(origin), "admission")
	raw := head["admission"]
	if err != nil || len(raw) == 0 {
		job, _, retainedErr := jobs.ReadRetainedKindExact("child", string(origin))
		if errors.Is(retainedErr, jobfiles.ErrRetainedEnvelopeMissing) && (err == nil || jobfiles.IsMissing(err)) {
			return "", nil
		}
		if retainedErr != nil {
			return "", errors.Join(err, retainedErr)
		}
		var body struct {
			Admission json.RawMessage `json:"admission"`
		}
		if err := json.Unmarshal(job.Body, &body); err != nil {
			return "", err
		}
		raw = body.Admission
	}
	var admission seam.ChildAdmission
	if err := json.Unmarshal(raw, &admission); err != nil {
		return "", err
	}
	if admission.WorkOriginID != origin || admission.Child.ConversationID == "" {
		return "", fmt.Errorf("goals: retained child assignment %s has conflicting or incomplete identity", origin)
	}
	return admission.Child.ConversationID, nil
}

func (s *Store) RecordUnallocatedUsageAttempt(ctx context.Context, id, attempt seam.OpaqueID, cause string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.mutate(id, func(g *goal) error {
		if cause != "goal_usage_attribution_failed" && (childGoalHeld(g) || g.body.State == seam.GoalCompleted || s.goalStopping(id)) {
			return errNothingToSave
		}
		if !markAttributionUnallocated(g, attempt, cause, time.Now().UTC()) {
			return errNothingToSave
		}
		g.trigger = "usage_unallocated"
		return nil
	})
	if isMissingGoal(err) && cause == "goal_usage_attribution_failed" {
		// Without a writable goal, even the durable partial-coverage mark
		// failed. Do not tell the sender that it can dispatch unrecorded.
		return err
	}
	if isMissingGoal(err) || errors.Is(err, errNothingToSave) {
		return nil
	}
	return err
}
