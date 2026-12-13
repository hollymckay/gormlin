package palace

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/standingagent"
)

func (s *Store) transitionStandingAgent(ctx context.Context, id seam.OpaqueID, archived bool) (seam.StandingAgentRetirement, error) {
	writer := s.writerStamp(ctx, "standing_agent_lifecycle")
	s.mu.Lock()
	defer func() {
		owner := s.autoIndex
		s.mu.Unlock()
		if owner != nil {
			owner.wakeAuto(AgentsDatabase)
		}
	}()
	if err := contextErr(ctx); err != nil {
		return seam.StandingAgentRetirement{}, err
	}
	engine, err := s.readExistingEngineLocked(AgentsDatabase)
	if err != nil {
		return seam.StandingAgentRetirement{}, err
	}
	def, body, err := transitionAgentDefinition(engine, id, archived)
	if err != nil {
		return seam.StandingAgentRetirement{}, err
	}
	entries := agentEntryNumbers(def, body)
	if archived {
		if err := validateRetiringReferences(ctx, engine, def, entries); err != nil {
			return seam.StandingAgentRetirement{}, err
		}
	}
	candidate := cloneSnapshot(engine)
	now := time.Now().UTC()
	changed := []int64{}
	for _, n := range entries {
		current := candidate.Memories[n]
		if current == nil {
			return seam.StandingAgentRetirement{}, agentEntryError("agent_entry_missing", fmt.Sprintf("agents entry #%d does not exist; no lifecycle change was applied.", n))
		}
		if current.IsArchived == archived {
			continue
		}
		updated := detached(*current)
		updated.IsArchived, updated.UpdatedAt, updated.UpdatedBy = archived, now, stampPtr(writer)
		if err := s.guardAgentsWrite(writer, AgentsDatabase, current, updated); err != nil {
			return seam.StandingAgentRetirement{}, err
		}
		if err := s.guardAgentDefUnique(writer, AgentsDatabase, candidate.Memories, current, updated); err != nil {
			return seam.StandingAgentRetirement{}, err
		}
		candidate.Memories[n] = &updated
		// An in-flight embedding targets UpdatedAt. Refresh its admission rather
		// than leaving queued work targeting the pre-transition revision.
		if job, ok := candidate.AutoEmbeds[n]; ok && job.State == "queued" {
			queueAutoEmbed(candidate, AgentsDatabase, updated)
		} else if !archived && !memoryVectorsComplete(updated) {
			queueAutoEmbed(candidate, AgentsDatabase, updated)
		}
		changed = append(changed, n)
	}
	// Archiving drops the entries' citation edges; restoring re-adds them.
	cite, err := s.stageCitationSnapshotLocked(AgentsDatabase, engine, candidate, changed, now, writer)
	if err != nil {
		return seam.StandingAgentRetirement{}, err
	}
	if err := contextErr(ctx); err != nil {
		return seam.StandingAgentRetirement{}, err
	}
	if err := s.commitSnapshotCandidateLocked(AgentsDatabase, candidate, "agents"); err != nil {
		return seam.StandingAgentRetirement{}, seam.TypedError{Code: seam.CodeCommitConflict, Phase: seam.PhaseCommit,
			Retryability: seam.RetryAfterUserAction, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
			Presentation: seam.PresentationOperatorAttention, Message: "Could not confirm the roster change. Reload the roster before retrying: " + err.Error(),
			UnderlyingCause: seam.UnderlyingCause{Source: "palace.agents", Type: "lifecycle_commit_reconcile", Message: err.Error()}}
	}
	action := seam.AgentActionRestore
	if archived {
		action = seam.AgentActionRetire
	}
	s.writerDecision("agent_"+string(action), AgentsDatabase, string(id), writer)
	s.settleCitationSnapshotLocked("agent_"+string(action), cite, writer, now)
	return seam.StandingAgentRetirement{StandingAgentID: id, Action: action, DisplayName: retiredName(id, body), AgentDefEntry: def.ID, Entries: changed}, nil
}

func transitionAgentDefinition(engine *snapshotData, id seam.OpaqueID, retiring bool) (Memory, seam.StandingAgentBody, error) {
	var active, archived []Memory
	for _, m := range engine.Memories {
		if m == nil || m.MemoryType != "agent_def" || m.Subject != string(id) {
			continue
		}
		if m.IsArchived {
			archived = append(archived, *m)
		} else {
			active = append(active, *m)
		}
	}
	defs := active
	if !retiring {
		if len(active) > 0 {
			return Memory{}, seam.StandingAgentBody{}, lifecycleError(seam.CodeAgentUnavailable, "agent_not_retired", fmt.Sprintf("%s is already on the roster; nothing to restore.", id))
		}
		defs = archived
	}
	if len(defs) == 0 {
		return Memory{}, seam.StandingAgentBody{}, lifecycleError(seam.CodeAgentUnavailable, "agent_not_found", fmt.Sprintf("%s has no agent_def in the requested lifecycle state.", id))
	}
	if len(defs) > 1 {
		if retiring {
			return Memory{}, seam.StandingAgentBody{}, duplicateAgentDefs(id, defs)
		}
		return Memory{}, seam.StandingAgentBody{}, lifecycleError(seam.CodeAgentUnavailable, "retired_def_ambiguous", fmt.Sprintf("%s has %d archived agent_def entries; unarchive the right one in the Memory Bank.", id, len(defs)))
	}
	def := defs[0]
	body, err := standingagent.DecodeAgentDef([]byte(def.Content))
	if err != nil {
		return def, body, agentEntryError("agent_def_unreadable", fmt.Sprintf("agents entry #%d cannot be read: %v", def.ID, err))
	}
	return def, body, nil
}

func validateRetiringReferences(ctx context.Context, engine *snapshotData, def Memory, entries []int64) error {
	mine := map[int64]bool{}
	for _, n := range entries {
		mine[n] = true
	}
	for _, other := range engine.Memories {
		if err := contextErr(ctx); err != nil {
			return err
		}
		if other == nil || other.ID == def.ID || other.MemoryType != "agent_def" || other.IsArchived {
			continue
		}
		body, err := standingagent.DecodeAgentDef([]byte(other.Content))
		if err != nil {
			return agentEntryError("agent_def_unreadable", fmt.Sprintf("agents entry #%d cannot be checked for shared references: %v", other.ID, err))
		}
		for _, n := range agentEntryNumbers(*other, body)[1:] {
			if mine[n] {
				return lifecycleError(seam.CodeAgentProtected, "entry_shared", fmt.Sprintf("%s cannot be retired: agents entry #%d is also used by %s.", def.Subject, n, other.Subject))
			}
		}
	}
	return nil
}
