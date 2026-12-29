package usage

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

var budgetThresholds = [...]int{80, 100}

const maxBudgetConversations = 20000

var errSessionBudgetUnavailable = errors.New("session_budget_unavailable")

// BudgetCrossing names a stable threshold, not the exact current percentage.
type BudgetCrossing struct {
	Conversation   seam.OpaqueID
	Percent        int
	Tokens         int64
	Budget         int64
	At             time.Time
	Standing       seam.UsageSessionBudget
	Basis          string // measured, known_subtotal, estimated
	ConfigRevision uint64
}

// One derived in-memory accumulator. Immutable finalized contributions come
// from existing request lines, never late observations. Lock order is opMu ->
// mu; a config consumer takes only mu, never opMu/config.
type budgetTotals struct {
	mu             sync.Mutex
	conversations  map[seam.OpaqueID]*budgetEvidence
	replay         seam.UsageSessionReplayCoverage
	observer       func(BudgetCrossing)
	revision       uint64
	failedRevision uint64
	budget         int64
	asOf           time.Time
	initialized    bool
	failure        error
	rows           map[seam.OpaqueID]seam.UsageSessionBudget
	crossings      map[crossingKey]BudgetCrossing
}

func newBudgetTotals() *budgetTotals {
	return &budgetTotals{conversations: make(map[seam.OpaqueID]*budgetEvidence),
		rows: make(map[seam.OpaqueID]seam.UsageSessionBudget), crossings: make(map[crossingKey]BudgetCrossing)}
}

func (s *Store) seedBudget(coverage usagelog.ReplayCoverage) {
	s.budget = newBudgetTotals()
	s.budget.replay = seam.UsageSessionReplayCoverage{Complete: coverage.Complete,
		ReplayMonths: coverage.ReplayMonths, OmittedMonthFiles: coverage.OmittedMonthFiles,
		UnreadableFiles: coverage.UnreadableFiles, UnreadableLines: coverage.UnreadableLines, ListingFailed: coverage.ListingFailed}
	// The book is private during construction. Sort compact keys to keep
	// the newest conversations if seeding reaches its cap.
	type attemptOrder struct {
		id seam.OpaqueID
		at time.Time
	}
	ordered := make([]attemptOrder, 0, len(s.attempts.closed))
	for id, st := range s.attempts.closed {
		ordered = append(ordered, attemptOrder{id: id, at: st.Admitted})
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if !a.at.Equal(b.at) {
			return a.at.After(b.at)
		}
		return a.id > b.id
	})
	for _, key := range ordered {
		e := s.attempts.closed[key.id]
		s.budget.addDelta(e.Conversation, e.ID, e.Finished, e.Budget)
	}
	s.log.Info("usage: session evidence seeded", "module", "usage", "receipt", true,
		"conversations", len(s.budget.conversations), "replay_complete", s.budget.replay.Complete,
		"omitted_month_files", coverage.OmittedMonthFiles, "unreadable_files", coverage.UnreadableFiles,
		"unreadable_lines", coverage.UnreadableLines, "conversation_bound_reached", s.budget.replay.ConversationLimitReached)
}

// Compatibility observer for actual finalized-request crossings only.
// Committed configuration callbacks never invoke this external observer.
func (s *Store) SetBudgetObserver(observe func(BudgetCrossing)) {
	s.budget.mu.Lock()
	s.budget.observer = observe
	s.budget.mu.Unlock()
}

func (s *Store) UsageHistory(ctx context.Context, request seam.UsageHistoryRequest) (seam.UsageHistoryReply, error) {
	if err := ctx.Err(); err != nil {
		return seam.UsageHistoryReply{}, err
	}
	reply, err := s.usageLog.History(time.Now(), request.Days, time.Local)
	if err != nil {
		return reply, err
	}
	b := s.budget
	b.mu.Lock()
	if !b.initialized || b.failure != nil {
		b.mu.Unlock()
		return reply, errSessionBudgetUnavailable
	}
	reply.BudgetTokens, reply.BudgetAsOf = b.budget, b.asOf
	reply.BudgetConfigRevision = strconv.FormatUint(b.revision, 10)
	reply.SessionReplayCoverage = b.replay
	rows := make([]seam.UsageSessionBudget, 0, len(b.rows))
	for _, row := range b.rows {
		rows = append(rows, cloneBudgetRow(row))
	}
	b.mu.Unlock()
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Tokens != rows[j].Tokens {
			return rows[i].Tokens > rows[j].Tokens
		}
		return rows[i].ConversationID < rows[j].ConversationID
	})
	reply.SessionsTotal = len(rows)
	if len(rows) > seam.UsageHistorySessionsShown {
		rows = rows[:seam.UsageHistorySessionsShown]
	}
	reply.Sessions = rows
	s.log.Debug("usage: history served", "module", "usage", "days", reply.Days,
		"budget_tokens", reply.BudgetTokens, "budget_config_revision", reply.BudgetConfigRevision,
		"sessions", reply.SessionsTotal, "session_replay_complete", reply.SessionReplayCoverage.Complete)
	return reply, nil
}

var _ seam.UsageHistoryReader = (*Store)(nil)
var _ seam.SessionBudgetReconciler = (*Store)(nil)
