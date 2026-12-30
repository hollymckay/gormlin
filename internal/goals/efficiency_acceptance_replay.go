package goals

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func acceptanceFingerprint(c seam.GoalEfficiencyAcceptanceCommand, actor seam.GoalEfficiencyOperatorContext) (string, error) {
	data, err := json.Marshal(struct {
		Command seam.GoalEfficiencyAcceptanceCommand `json:"command"`
		Actor   seam.GoalEfficiencyOperatorContext   `json:"actor"`
	}{c, actor})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// Legacy events recorded normalized values but did not retain raw payloads.
// Match every retained command and actor field; exact original whitespace is
// unknowable for these old events. New events retain a full payload digest.
func legacyAcceptanceMatches(e seam.GoalEfficiencyAcceptanceEvent, c seam.GoalEfficiencyAcceptanceCommand, a seam.GoalEfficiencyOperatorContext) bool {
	return e.CommandID == c.CommandID && e.Action == c.Action && e.GoalID == c.GoalID && e.GoalRevision == c.GoalRevision &&
		e.CompletionReceiptID == c.CompletionReceiptID && e.ComparableScope == strings.TrimSpace(c.ComparableScope) &&
		e.Complexity == strings.TrimSpace(c.Complexity) && e.Summary == strings.TrimSpace(c.Summary) && slices.Equal(e.EvidenceRefs, c.EvidenceRefs) &&
		e.RelatedAcceptanceID == c.RelatedAcceptanceID && e.SupersedesAcceptanceID == c.SupersedesAcceptanceID &&
		e.PrincipalID == a.PrincipalID && e.Actor == a.Actor && e.SourceConversationID == a.SourceConversationID
}

// acceptanceReplayLocked checks all retained goals, including archived goals.
// An appender holds the acceptance lock (s.cross.accept) across this check and its append; a replay read needs no lock.
func (s *Store) acceptanceReplayLocked(c seam.GoalEfficiencyAcceptanceCommand, a seam.GoalEfficiencyOperatorContext, fingerprint string) (seam.GoalEfficiencyAcceptanceEvent, bool, error) {
	jobs, err := s.jobs()
	if err != nil {
		return seam.GoalEfficiencyAcceptanceEvent{}, false, err
	}
	all, err := jobs.ListRetainedStrict(KindGoal)
	if err != nil {
		return seam.GoalEfficiencyAcceptanceEvent{}, false, err
	}
	var found *seam.GoalEfficiencyAcceptanceEvent
	for _, job := range all {
		g, err := s.decode(context.Background(), job, false)
		if err != nil {
			return seam.GoalEfficiencyAcceptanceEvent{}, false, fmt.Errorf("goals: cannot inspect retained acceptance identities: %w", err)
		}
		matched := false
		for _, event := range g.body.Acceptances {
			if event.CommandID != c.CommandID {
				continue
			}
			matched = true
			if found != nil {
				return seam.GoalEfficiencyAcceptanceEvent{}, false, refuse(seam.CodeJobConflict, "goals: acceptance command has multiple retained results")
			}
			stored := g.body.AcceptanceCommands[c.CommandID]
			if (stored != "" && stored != fingerprint) || (stored == "" && !legacyAcceptanceMatches(event, c, a)) {
				return seam.GoalEfficiencyAcceptanceEvent{}, false, refuse(seam.CodeJobConflict, "goals: acceptance command ID was already used for a different request")
			}
			copy := event
			found = &copy
		}
		if _, exists := g.body.AcceptanceCommands[c.CommandID]; exists && !matched {
			return seam.GoalEfficiencyAcceptanceEvent{}, false, refuse(seam.CodeJobConflict, "goals: acceptance command identity has no retained result")
		}
	}
	if found == nil {
		return seam.GoalEfficiencyAcceptanceEvent{}, false, nil
	}
	return *found, true, nil
}

func (s *Store) ReplayEfficiencyAcceptance(_ context.Context, c seam.GoalEfficiencyAcceptanceCommand, a seam.GoalEfficiencyOperatorContext) (seam.GoalEfficiencyAcceptanceEvent, bool, error) {
	fingerprint, err := acceptanceFingerprint(c, a)
	if err != nil {
		return seam.GoalEfficiencyAcceptanceEvent{}, false, err
	}
	return s.acceptanceReplayLocked(c, a, fingerprint)
}

// AppendEfficiencyAcceptance atomically checks the entire retained goal set
// and records one command fingerprint and event in the target goal file.
func (s *Store) AppendEfficiencyAcceptance(_ context.Context, event seam.GoalEfficiencyAcceptanceEvent, c seam.GoalEfficiencyAcceptanceCommand, a seam.GoalEfficiencyOperatorContext) (seam.GoalEfficiencyAcceptanceEvent, error) {
	if event.GoalID == "" || event.AcceptanceID == "" || event.CommandID == "" || !legacyAcceptanceMatches(event, c, a) {
		return seam.GoalEfficiencyAcceptanceEvent{}, fmt.Errorf("goals: exact efficiency acceptance identity required")
	}
	fingerprint, err := acceptanceFingerprint(c, a)
	if err != nil {
		return seam.GoalEfficiencyAcceptanceEvent{}, err
	}
	// A command id is recorded once across every retained goal: appenders take turns on the acceptance lock,
	// and the goal's own lock is taken only for the write.
	s.cross.accept.Lock()
	defer s.cross.accept.Unlock()
	old, found, err := s.acceptanceReplayLocked(c, a, fingerprint)
	if err != nil || found {
		return old, err
	}
	defer s.lockGoal(event.GoalID, "append_efficiency_acceptance")()
	g, err := s.loadForUpdate(event.GoalID)
	if err != nil {
		return seam.GoalEfficiencyAcceptanceEvent{}, err
	}
	if g.body.AcceptanceCommands == nil {
		g.body.AcceptanceCommands = make(map[seam.OpaqueID]string)
	}
	g.body.AcceptanceCommands[c.CommandID] = fingerprint
	g.body.Acceptances = append(g.body.Acceptances, event)
	if err := s.save(g); err != nil {
		return seam.GoalEfficiencyAcceptanceEvent{}, err
	}
	return event, nil
}
