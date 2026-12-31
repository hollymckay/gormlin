package goals

import (
	"context"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const maxGoalPage = 100

func (s *Store) readGoalPage(ctx context.Context, q seam.GoalReadQuery) (seam.GoalReadReply, error) {
	if q.History != nil {
		return s.readGoalHistory(ctx, q)
	}
	if q.Projection == "" {
		q.Projection = seam.GoalReadDetail
	}
	if q.Projection != seam.GoalReadDetail && q.Projection != seam.GoalReadCurrent && q.Projection != seam.GoalReadSummary {
		return seam.GoalReadReply{}, fmt.Errorf("goals: unknown read projection")
	}
	return s.readGoalSelection(ctx, q, false)
}

func (s *Store) projectGoalTarget(ctx context.Context, target seam.GoalTarget) seam.GoalTarget {
	if s.resolver == nil {
		target.ChainState, target.ChainReason = "unavailable", "conversation successor reader is not composed"
		return target
	}
	resolved, err := s.resolver.ResolveGoalTarget(ctx, target.PrincipalID, target.StandingAgentID, target.Original)
	if err != nil {
		target.ChainState, target.ChainReason = "unavailable", "the goal's chat could not be read: "+err.Error()
	} else if resolved.StandingAgentID != target.StandingAgentID || resolved.Original != target.Original {
		target.ChainState, target.ChainReason = "unavailable", "conversation successor reader returned a different original target"
	} else {
		target = resolved
	}
	return target
}

// Only the selected page needs history. A work list starts from sorted job
// envelopes, not the history index: the body supplies principal and target.
func (s *Store) readGoalCandidates(ctx context.Context, q seam.GoalReadQuery, after time.Time, afterID string) ([]goalRow, error) {
	var rows []goalRow
	read := func(id seam.OpaqueID) error {
		job, err := s.readJob(id)
		if isMissingGoal(err) {
			return nil
		}
		if err != nil {
			return err
		}
		g, err := decodeGoal(job)
		if err == nil && (!q.UnfinishedOnly || !goalEnded(g)) {
			rows = append(rows, rowOf(g))
		}
		return err
	}
	switch {
	case q.GoalID != "":
		if err := read(q.GoalID); err != nil {
			return nil, err
		}
	default:
		list := s.homes.Jobs.ListEnvelopes
		if q.UnfinishedOnly || q.ConversationID != "" {
			list = s.homes.Jobs.ListActiveEnvelopes
		}
		jobs, err := list(KindGoal)
		if err != nil {
			return nil, err
		}
		seen := make(map[seam.OpaqueID]bool)
		for _, j := range jobs {
			if q.ExcludeCompleted && j.State == jobfiles.StateDone || j.Owner.StandingAgentID != "" && j.Owner.StandingAgentID != string(q.StandingAgentID) {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			id := seam.OpaqueID(j.ID)
			if err := read(id); err != nil {
				return nil, err
			}
			seen[id] = true
		}
		if q.ConversationID != "" && !q.UnfinishedOnly {
			chain := []seam.OpaqueID{q.ConversationID}
			if reader, ok := s.resolver.(interface {
				GoalPredecessors(context.Context, seam.OpaqueID) ([]seam.OpaqueID, error)
			}); ok {
				chain, err = reader.GoalPredecessors(ctx, q.ConversationID)
				if err != nil {
					return nil, err
				}
			}
			ids, err := s.linkedGoals(ctx, "chat_"+string(seam.GoalStopped), chain...)
			if err == nil && !q.ExcludeCompleted {
				var done []seam.OpaqueID
				done, err = s.linkedGoals(ctx, "chat_"+string(seam.GoalCompleted), chain...)
				ids = append(ids, done...)
			}
			if err != nil {
				return nil, err
			}
			for _, id := range ids {
				if !seen[id] {
					seen[id] = true
					if err := read(id); err != nil {
						return nil, err
					}
				}
			}
			sort.Slice(rows, func(i, j int) bool {
				return afterGoalCursor(rows[j].created, string(rows[j].id), rows[i].created, string(rows[i].id))
			})
		}
	}
	out := rows[:0]
	for _, r := range rows {
		if q.PrincipalID != "" && r.principal != q.PrincipalID || q.StandingAgentID != "" && r.agent != q.StandingAgentID || q.ExcludeCompleted && r.state == seam.GoalCompleted {
			continue
		}
		if afterID != "" && !afterGoalCursor(r.created, string(r.id), after, afterID) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}
func (s *Store) readGoalSelection(ctx context.Context, q seam.GoalReadQuery, coreOnly bool) (reply seam.GoalReadReply, resultErr error) {
	started, scanned := time.Now(), 0
	var listMS, resolveMS int64
	var slowest struct {
		goal  seam.OpaqueID
		ms    int64
		chain string
	}
	defer func() {
		took := time.Since(started)
		attrs := []any{"module", "goals", "projection", q.Projection,
			"goal_id", q.GoalID, "conversation_id", q.ConversationID, "exclude_completed", q.ExcludeCompleted,
			"unfinished_only", q.UnfinishedOnly, "candidate_rows", scanned, "returned_goals", len(reply.Goals), "has_next_page", reply.NextCursor != "",
			"history_omitted", q.Projection != seam.GoalReadDetail, "failed", resultErr != nil,
			"selection_only", coreOnly, "list_ms", listMS, "target_resolve_ms", resolveMS,
			"slowest_target_goal_id", slowest.goal, "slowest_target_ms", slowest.ms, "slowest_target_chain", slowest.chain,
			"duration_ms", took.Milliseconds()}
		// A read that takes this long is news: it says whether the goal list or a goal's chat lookup cost it.
		if took >= slowGoalOp {
			s.log.Info("goal read slow", attrs...)
			return
		}
		s.log.Debug("goal projected read observed", attrs...)
	}()
	if q.GoalID == "" && q.StandingAgentID == "" {
		return seam.GoalReadReply{}, fmt.Errorf("goals: list scope is required")
	}
	limit := q.Limit
	if limit == 0 {
		limit = 25
	}
	if limit < 1 || limit > maxGoalPage {
		return seam.GoalReadReply{}, fmt.Errorf("goals: page size must be between 1 and %d", maxGoalPage)
	}
	afterStamp, afterID, err := decodeCursor(q.Cursor)
	if err != nil {
		return seam.GoalReadReply{}, err
	}
	listStarted := time.Now()
	candidates, err := s.readGoalCandidates(ctx, q, afterStamp, afterID)
	listMS = time.Since(listStarted).Milliseconds()
	if err != nil {
		return seam.GoalReadReply{}, err
	}
	scanned = len(candidates)
	out := seam.GoalReadReply{Projection: q.Projection, Goals: []seam.GoalView{}}
	for _, r := range candidates {
		if len(out.Goals) == limit && q.ConversationID == "" {
			last := out.Goals[limit-1]
			out.NextCursor = encodeCursor(stamp(last.CreatedAt), string(last.GoalID))
			break
		}
		resolveStarted := time.Now()
		target := s.projectGoalTarget(ctx, seam.GoalTarget{PrincipalID: r.principal, StandingAgentID: r.agent, Original: r.original, Current: r.original, SuccessorLinks: []seam.GoalTargetSuccessor{}, ChainState: "original"})
		if ms := time.Since(resolveStarted).Milliseconds(); ms >= slowest.ms {
			slowest.goal, slowest.ms, slowest.chain = r.id, ms, target.ChainState
		}
		resolveMS += time.Since(resolveStarted).Milliseconds()
		if q.ConversationID != "" && (target.ChainState == "unavailable" || target.Current.ConversationID != q.ConversationID) {
			continue
		}
		if len(out.Goals) == limit {
			last := out.Goals[limit-1]
			out.NextCursor = encodeCursor(stamp(last.CreatedAt), string(last.GoalID))
			break
		}
		job, err := s.readJob(r.id)
		if isMissingGoal(err) {
			continue
		}
		if err != nil {
			return reply, err
		}
		var g *goal
		if (job.State == jobfiles.StateDone || job.State == jobfiles.StateCancelled) && (coreOnly || q.Projection != seam.GoalReadDetail) {
			g, err = s.current(ctx, job)
		} else {
			g, err = s.decodeWithStaged(ctx, job)
		}
		if err != nil {
			return reply, err
		}
		if g.body.Original != r.original || g.body.PrincipalID != r.principal || g.body.StandingAgentID != r.agent || q.ExcludeCompleted && g.body.State == seam.GoalCompleted || q.UnfinishedOnly && goalEnded(g) {
			continue
		}
		var view seam.GoalView
		switch {
		case coreOnly:
			view = g.coreView()
			view.HistoryOmitted = true
		case q.Projection != seam.GoalReadDetail:
			view = g.currentView()
		default:
			view = g.detailView()
		}
		view.Target = target
		out.Goals = append(out.Goals, view)
	}
	return out, nil
}

func encodeCursor(stamp, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(stamp + "\n" + id))
}

func decodeCursor(cursor string) (time.Time, string, error) {
	if cursor == "" {
		return time.Time{}, "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	parts := strings.Split(string(raw), "\n")
	if err != nil || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return time.Time{}, "", fmt.Errorf("goals: read cursor is invalid")
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", fmt.Errorf("goals: read cursor is invalid")
	}
	return at, parts[1], nil
}

// afterGoalCursor uses the same instant-and-ID ordering as the source lists.
// Previously issued RFC3339Nano cursors remain valid, including short fractions.
func afterGoalCursor(at time.Time, id string, after time.Time, afterID string) bool {
	return at.After(after) || (at.Equal(after) && id > afterID)
}
