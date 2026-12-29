package goals

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type ContinuationRecoveryCandidate struct {
	Decision    seam.GoalContinuationDecision
	Disposition string
	CauseCode   string
	Cause       string
	CreatedAt   string
}

type ContinuationRecoveryPage struct {
	Candidates []ContinuationRecoveryCandidate
	NextCursor string
}

// ListUnboundContinuationRecovery lists continuation decisions made by this
// process (its boot epoch; boot_epoch.go) whose inbox item was never bound.
// Inbox items end with the process, so a decision from an earlier run is
// never a recovery candidate.
func (s *Store) ListUnboundContinuationRecovery(ctx context.Context, principal, standing seam.OpaqueID, cursor string, limit int) (ContinuationRecoveryPage, error) {
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return ContinuationRecoveryPage{}, fmt.Errorf("goals: recovery page size must be 1..100")
	}
	afterTime, afterID, err := decodeCursor(cursor)
	if err != nil {
		return ContinuationRecoveryPage{}, err
	}
	goals, err := s.unfinished()
	if err != nil {
		return ContinuationRecoveryPage{}, err
	}
	type found struct {
		g       *goal
		d       seam.GoalContinuationDecision
		created string
	}
	var items []found
	previousProcess := 0
	for _, g := range goals {
		if g.body.StandingAgentID != standing {
			continue
		}
		for _, d := range g.body.Decisions {
			created := stamp(d.RecordedAt)
			if d.Outcome != seam.GoalBoundaryContinueReady || d.ContinuationCommand == "" || d.InboxBinding != nil ||
				(afterID != "" && !afterGoalCursor(d.RecordedAt, string(d.DecisionID), afterTime, afterID)) {
				continue
			}
			if s.fromPreviousProcess(d.BootEpoch) {
				previousProcess++
				continue
			}
			if _, bound := s.ops.bindingForDecision(d.DecisionID); bound || hasSupersededRecovery(g, d.DecisionID) {
				continue
			}
			items = append(items, found{g, d, created})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].d.RecordedAt.Equal(items[j].d.RecordedAt) {
			return items[i].d.RecordedAt.Before(items[j].d.RecordedAt)
		}
		return items[i].d.DecisionID < items[j].d.DecisionID
	})
	if cursor == "" && (len(items) > 0 || previousProcess > 0) {
		s.logEvent("goal continuation recovery ordered by boot epoch", "standing_agent_id", standing, "boot_epoch", s.epoch, "ordered_by", "boot_epoch",
			"this_process_unbound", len(items), "previous_process_skipped", previousProcess,
			"effect", "this process's unbound continuations are recovered; a previous process's ended with its inbox")
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	page := ContinuationRecoveryPage{Candidates: make([]ContinuationRecoveryCandidate, 0, len(items))}
	for _, item := range items {
		candidate := ContinuationRecoveryCandidate{Decision: item.d, CreatedAt: item.created, Disposition: "eligible"}
		switch {
		case item.g.body.State != seam.GoalActive:
			candidate.Disposition, candidate.CauseCode, candidate.Cause = "superseded", "goal_not_active", "The goal is no longer active."
		case hasLaterGoalBoundary(item.g, item.d.DecisionID):
			candidate.Disposition, candidate.CauseCode, candidate.Cause = "superseded", "later_goal_boundary", "A later goal boundary superseded this continuation intent."
		case hasLaterLifecycleCommand(item.g, item.d.GoalRevision):
			candidate.Disposition, candidate.CauseCode, candidate.Cause = "superseded", "later_lifecycle_command", "A later pause, stop, resume, or completion superseded this continuation intent."
		}
		page.Candidates = append(page.Candidates, candidate)
	}
	if more && len(items) > 0 {
		last := items[len(items)-1]
		page.NextCursor = encodeCursor(last.created, string(last.d.DecisionID))
	}
	return page, nil
}

// decisionIndex is where the decision sits in the goal's list, or -1.
func decisionIndex(g *goal, id seam.OpaqueID) int {
	for i := range g.body.Decisions {
		if g.body.Decisions[i].DecisionID == id {
			return i
		}
	}
	return -1
}

func hasSupersededRecovery(g *goal, decision seam.OpaqueID) bool {
	for _, r := range g.body.Recovery {
		if r.DecisionID == decision && r.Observation.Disposition == "superseded" {
			return true
		}
	}
	return false
}

// hasLaterGoalBoundary reports a decision appended after this one (list
// order, not wall time: the clock can step back).
func hasLaterGoalBoundary(g *goal, decision seam.OpaqueID) bool {
	i := decisionIndex(g, decision)
	return i >= 0 && i < len(g.body.Decisions)-1
}

func hasLaterLifecycleCommand(g *goal, revision uint64) bool {
	for _, r := range g.body.Receipts {
		if r.Revision > revision && (r.Action == seam.GoalPause || r.Action == seam.GoalStop || r.Action == seam.GoalResume || r.Action == seam.GoalComplete) {
			return true
		}
	}
	return false
}

func (s *Store) RecordContinuationRecoveryObservation(ctx context.Context, decisionID seam.OpaqueID, observation seam.GoalContinuationRecoveryObservation) error {
	if decisionID == "" || !validRecoveryObservation(observation) {
		return fmt.Errorf("goals: exact continuation recovery observation required")
	}
	if observation.ObservedAt.IsZero() {
		observation.ObservedAt = time.Now().UTC()
	}
	identity := observation
	identity.ObservedAt = time.Time{}
	identityJSON, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	// Find the goal the decision belongs to (a lock-free scan), then change that goal under its own lock from a fresh read.
	found, _, err := s.findDecision(decisionID)
	if err != nil {
		return err
	}
	defer s.lockGoal(found.id(), "record_continuation_recovery")()
	g, err := s.load(found.id())
	if err != nil {
		return err
	}
	idx := decisionIndex(g, decisionID)
	if idx < 0 {
		return fmt.Errorf("goals: continuation decision %s does not exist", decisionID)
	}
	decision := g.body.Decisions[idx]
	for _, old := range g.body.Recovery {
		prior := old.Observation
		prior.ObservedAt = time.Time{}
		if raw, _ := json.Marshal(prior); old.DecisionID == decisionID && string(raw) == string(identityJSON) {
			return nil
		}
	}
	g.body.Recovery = append(g.body.Recovery, recoveryRecord{DecisionID: decisionID, Observation: observation})
	if err = s.save(g); err != nil {
		return err
	}
	attrs := []any{"goal_id", decision.GoalID, "decision_id", decisionID, "boundary_operation_id", decision.BoundaryOperationID,
		"boundary_command_id", decision.BoundaryCommandID, "disposition", observation.Disposition, "cause_code", observation.CauseCode,
		"cause", observation.Cause,
		"conversation_id", observation.Target.ConversationID, "standing_agent_id", observation.Target.StandingAgentID,
		"head_id", observation.Target.HeadID,
		"generation", observation.Target.Generation, "configuration_revision", recoveryConfigRevision(observation.Route)}
	if observation.Route != nil {
		attrs = append(attrs, "account_id", observation.Route.AccountID, "route_instance_id", observation.Route.RouteInstanceID,
			"route_type_id", observation.Route.RouteTypeID, "billing_lane_id", observation.Route.BillingLaneID,
			"vendor_model_id", observation.Route.VendorModelID, "execution_mode", observation.Route.ExecutionMode)
	}
	s.logEvent("goal continuation recovery observed", attrs...)
	return nil
}

func validRecoveryObservation(o seam.GoalContinuationRecoveryObservation) bool {
	if o.Disposition != "admitted" && o.Disposition != "superseded" && o.Disposition != "target_unavailable" && o.Disposition != "selection_failed" && o.Disposition != "admission_failed" {
		return false
	}
	if o.Target.ConversationID == "" || o.Target.StandingAgentID == "" || o.Target.Generation < 0 || !utf8.ValidString(o.Cause) || len(o.Cause) > 512 {
		return false
	}
	if len(o.CauseCode) > 96 || !utf8.ValidString(o.CauseCode) {
		return false
	}
	if o.Route != nil && (o.Route.AccountID == "" || o.Route.RouteInstanceID == "" || o.Route.RouteTypeID == "" || o.Route.BillingLaneID == "" || o.Route.VendorModelID == "" || o.Route.ConfigurationRevision == 0) {
		return false
	}
	return true
}

func recoveryConfigRevision(route *seam.GoalContinuationRecoveryRoute) uint64 {
	if route == nil {
		return 0
	}
	return route.ConfigurationRevision
}
