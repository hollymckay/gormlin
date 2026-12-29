package goals

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func historyLimits(q seam.GoalHistoryReadQuery) (int, int, error) {
	count, bytes := q.Limit, q.MaxBytes
	if count == 0 {
		count = seam.GoalHistoryDefaultRecords
	}
	if bytes == 0 {
		bytes = seam.GoalHistoryDefaultBytes
	}
	if count < 1 || count > seam.GoalHistoryMaxRecords {
		return 0, 0, fmt.Errorf("goals: history.limit must be 1..%d records per page", seam.GoalHistoryMaxRecords)
	}
	if bytes < seam.GoalHistoryMinBytes || bytes > seam.GoalHistoryMaxBytes {
		return 0, 0, fmt.Errorf("goals: history.max_bytes must be %d..%d serialized reply bytes", seam.GoalHistoryMinBytes, seam.GoalHistoryMaxBytes)
	}
	return count, bytes, nil
}

func (s *Store) readGoalHistory(ctx context.Context, q seam.GoalReadQuery) (reply seam.GoalReadReply, resultErr error) {
	started := time.Now()
	defer func() {
		if !goalHistoryDebugEnabled(s.log, ctx) {
			return
		}
		raw, _ := json.Marshal(reply)
		page := reply.History
		count, next, complete := 0, false, false
		if page != nil {
			count, next, complete = len(page.Records), page.NextCursor != "", page.Complete
		}
		s.log.Debug("goal history page observed", "module", "goals", "goal_id", q.GoalID,
			"section", q.History.Section, "input_cursor_sha256", historyDigest([]byte(q.History.Cursor)),
			"returned_records", count, "serialized_bytes", len(raw), "has_next_page", next,
			"complete", complete, "failed", resultErr != nil, "duration_ms", time.Since(started).Milliseconds())
	}()
	if q.Projection != "" && q.Projection != seam.GoalReadDetail {
		return reply, fmt.Errorf("goals: history selection uses the detail projection; omit history for a current read")
	}
	limit, maxBytes, err := historyLimits(*q.History)
	if err != nil {
		return reply, err
	}
	if q.History.Section != "" {
		if _, err := historySources(q.History.Section); err != nil {
			return reply, err
		}
	}
	if q.GoalID == "" {
		return s.readGoalHistoryCatalog(ctx, q, maxBytes)
	}
	job, err := s.readJob(q.GoalID)
	if err != nil {
		return unavailableGoalHistory(q), nil
	}
	g, err := decodeGoal(job)
	if err != nil || (q.PrincipalID != "" && g.body.PrincipalID != q.PrincipalID) || (q.StandingAgentID != "" && g.body.StandingAgentID != q.StandingAgentID) ||
		(q.ExcludeCompleted && g.body.State == seam.GoalCompleted) {
		return unavailableGoalHistory(q), nil
	}
	if q.ConversationID != "" {
		target := s.projectGoalTarget(ctx, g.coreView().Target)
		if target.ChainState == "unavailable" || target.Current.ConversationID != q.ConversationID {
			return unavailableGoalHistory(q), nil
		}
	}
	s.attr.mu.Lock()
	staged := len(s.attr.pending[g.id()]) != 0
	s.attr.mu.Unlock()
	if goalEnded(g) && !staged && !bytes.Contains(job.Body, []byte(`"specs"`)) {
		if err = s.positions(ctx, g); err != nil {
			return reply, err
		}
		g.disk, err = s.hist.openDirectory(g)
		if err != nil {
			return reply, err
		}
		defer g.disk.close()
	} else {
		g, err = s.decode(job, true)
		if err != nil {
			return reply, err
		}
		s.overlay(g)
	}
	reply = seam.GoalReadReply{Projection: seam.GoalReadDetail, Goals: []seam.GoalView{},
		History: &seam.GoalHistoryPage{Mode: seam.GoalHistoryRecordsMode, GoalID: q.GoalID, GoalRevision: g.revision(), GoalState: g.body.State,
			ObservedAt: time.Now().UTC(), Records: []seam.GoalHistoryRecord{}}}
	standing := g.body.StandingAgentID
	var cursor goalHistoryCursor
	if q.History.Cursor == "" {
		cursor, err = newHistoryCursor(g, q, standing)
	} else {
		cursor, err = decodeHistoryCursor(q.History.Cursor, q, standing)
	}
	if err != nil {
		return reply, err
	}
	reply.History.Section = cursor.Section
	return buildHistoryPage(g, reply, cursor, limit, maxBytes)
}

func unavailableGoalHistory(q seam.GoalReadQuery) seam.GoalReadReply {
	return seam.GoalReadReply{Projection: seam.GoalReadDetail, Goals: []seam.GoalView{}, History: &seam.GoalHistoryPage{
		Mode: seam.GoalHistoryUnavailableMode, GoalID: q.GoalID, Section: q.History.Section, ObservedAt: time.Now().UTC(), Records: []seam.GoalHistoryRecord{},
		Note: "The exact goal is unavailable for this accepted caller scope; no history was read."}}
}

func (s *Store) readGoalHistoryCatalog(ctx context.Context, q seam.GoalReadQuery, maxBytes int) (seam.GoalReadReply, error) {
	if q.History.Cursor != "" {
		return seam.GoalReadReply{}, fmt.Errorf("goals: a history cursor identifies one exact goal; include that goal_id, or omit history.cursor to list goal selections")
	}
	selection := q
	selection.History, selection.Projection = nil, seam.GoalReadCurrent
	current, err := s.readGoalSelection(ctx, selection, true)
	if err != nil {
		return seam.GoalReadReply{}, err
	}
	reply := seam.GoalReadReply{Projection: seam.GoalReadDetail, OwnerRevision: current.OwnerRevision, Goals: []seam.GoalView{}, NextCursor: current.NextCursor,
		History: &seam.GoalHistoryPage{Mode: seam.GoalHistoryCatalogMode, Section: q.History.Section, ObservedAt: time.Now().UTC(),
			AvailableSections: seam.GoalHistorySections(), Records: []seam.GoalHistoryRecord{},
			Note: "Selection catalog only; no history was read. Choose a goal_id, then read its history. The outer next_cursor pages this catalog."}}
	if reply.History.Section == "" {
		reply.History.Section = seam.GoalHistoryAll
	}
	for i, goal := range current.Goals {
		previousCursor := reply.NextCursor
		reply.History.Catalog = append(reply.History.Catalog, seam.GoalHistorySelection{GoalID: goal.GoalID, Revision: goal.Revision, State: goal.State})
		if i+1 < len(current.Goals) {
			reply.NextCursor = encodeCursor(goal.CreatedAt.UTC().Format(time.RFC3339Nano), string(goal.GoalID))
		} else {
			reply.NextCursor = current.NextCursor
		}
		raw, _ := json.Marshal(reply)
		if len(raw) > maxBytes {
			reply.History.Catalog = reply.History.Catalog[:len(reply.History.Catalog)-1]
			reply.NextCursor = previousCursor
			if len(reply.History.Catalog) == 0 {
				return seam.GoalReadReply{}, fmt.Errorf("goals: history.max_bytes is too small for catalog metadata; use %d", seam.GoalHistoryDefaultBytes)
			}
			break
		}
	}
	return reply, nil
}

func goalHistoryDebugEnabled(log *slog.Logger, ctx context.Context) bool {
	if handler, ok := log.Handler().(interface{ ModuleEnabled(string, slog.Level) bool }); ok {
		return handler.ModuleEnabled("goals", slog.LevelDebug)
	}
	return log.Enabled(ctx, slog.LevelDebug)
}
