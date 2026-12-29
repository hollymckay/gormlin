package goals

import (
	"context"
	"encoding/base64"
	"fmt"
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
	if q.Projection != seam.GoalReadDetail && q.Projection != seam.GoalReadCurrent {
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

// readGoalCandidates lists the caller's goals after the keyset position, oldest
// first, with the query's owner, id and completion filters applied.
//
// A read that leaves completed goals out does not open them: a goal's file
// says it is completed in its envelope, so a finished goal, whose record is
// the largest a goal ever has, costs such a read nothing. A read of one goal by
// id opens that goal and no other (Stop reads the goal it is stopping this way).
// It takes no lock: it reads the goals as the jobs index holds them now.
func (s *Store) readGoalCandidates(q seam.GoalReadQuery, after time.Time, afterID string) ([]*goal, error) {
	goals, err := s.readSelectionFiles(q)
	if err != nil {
		return nil, err
	}
	var out []*goal
	for _, g := range goals {
		b := g.body
		if (q.PrincipalID != "" && b.PrincipalID != q.PrincipalID) || (q.StandingAgentID != "" && b.StandingAgentID != q.StandingAgentID) ||
			(q.GoalID != "" && g.id() != q.GoalID) || (q.ExcludeCompleted && b.State == seam.GoalCompleted) {
			continue
		}
		if afterID != "" && !afterGoalCursor(g.job.CreatedAt, string(g.id()), after, afterID) {
			continue
		}
		out = append(out, g)
	}
	return out, nil
}

func (s *Store) readSelectionFiles(q seam.GoalReadQuery) ([]*goal, error) {
	if q.GoalID != "" {
		job, err := s.readJob(q.GoalID)
		if isMissingGoal(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		g, err := decodeGoal(job)
		if err != nil {
			return nil, err
		}
		return []*goal{g}, nil
	}
	if q.UnfinishedOnly {
		return s.unfinished()
	}
	jobs, err := s.jobs()
	if err != nil {
		return nil, err
	}
	envelopes, err := jobs.ListEnvelopes(KindGoal)
	if err != nil {
		return nil, err
	}
	var out []*goal
	for _, job := range envelopes {
		if q.ExcludeCompleted && job.State == jobfiles.StateDone {
			continue
		}
		if job.Owner.StandingAgentID != "" && q.StandingAgentID != "" && job.Owner.StandingAgentID != string(q.StandingAgentID) {
			continue
		}
		full, err := s.readJob(seam.OpaqueID(job.ID))
		if isMissingGoal(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		g, err := decodeGoal(full)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	sortGoals(out)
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
			"candidate_rows", scanned, "returned_goals", len(reply.Goals), "has_next_page", reply.NextCursor != "",
			"history_omitted", q.Projection == seam.GoalReadCurrent, "failed", resultErr != nil,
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
	candidates, err := s.readGoalCandidates(q, afterStamp, afterID)
	listMS = time.Since(listStarted).Milliseconds()
	if err != nil {
		return seam.GoalReadReply{}, err
	}
	scanned = len(candidates)
	out := seam.GoalReadReply{Projection: q.Projection, Goals: []seam.GoalView{}}
	var selected []*goal
	var targets []seam.GoalTarget
	for _, g := range candidates {
		resolveStarted := time.Now()
		target := s.projectGoalTarget(ctx, g.coreView().Target)
		if ms := time.Since(resolveStarted).Milliseconds(); ms >= slowest.ms {
			slowest.goal, slowest.ms, slowest.chain = g.id(), ms, target.ChainState
		}
		resolveMS += time.Since(resolveStarted).Milliseconds()
		if q.ConversationID != "" && (target.ChainState == "unavailable" || target.Current.ConversationID != q.ConversationID) {
			continue
		}
		selected, targets = append(selected, g), append(targets, target)
		if len(selected) > limit {
			break
		}
	}
	if len(selected) > limit {
		selected, targets = selected[:limit], targets[:limit]
		last := selected[len(selected)-1]
		out.NextCursor = encodeCursor(stamp(last.job.CreatedAt), string(last.id()))
	}
	for i, g := range selected {
		if g.hist == nil {
			if goalEnded(g) && (coreOnly || q.Projection == seam.GoalReadCurrent) {
				g, err = s.hist.selected(g.job, "specs", "receipts", "progress", "budgets")
			} else {
				g, err = s.decode(g.job, true)
				if err == nil {
					s.overlay(g)
				}
			}
			if err != nil {
				return reply, err
			}
		}
		var view seam.GoalView
		switch {
		case coreOnly:
			view = g.coreView()
			view.HistoryOmitted = true
		case q.Projection == seam.GoalReadCurrent:
			view = g.currentView()
		default:
			view = g.detailView()
		}
		view.Target = targets[i]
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
