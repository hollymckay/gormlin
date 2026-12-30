package goals

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/statewatch"
)

// ErrContinuationInactive means an explicit lifecycle change superseded an
// automatic intent before it reached the shared inbox. No work was admitted.
var ErrContinuationInactive = errors.New("goal is no longer active")

// Store is the goals authority. A goal's durable state is its job file; the
// operation-level state below (snapshots, selections, inbox bindings) is
// process memory that ends with the process. A goal's file is written under that goal's own lock and
// nothing else waits for it (goal_locks.go has the whole lock map).
type Store struct {
	homes    *homes.Homes
	resolver seam.GoalTargetResolver
	log      *slog.Logger
	// moveModelChoice gives a moved goal's destination chat a model when it has none (move_model_choice.go).
	moveModelChoice MoveModelChoiceInheritor

	// epoch names this process's boot. Every decision and cancellation
	// observation records it, and comparing it is how the store tells a
	// previous process's records from this one's (boot_epoch.go).
	epoch seam.OpaqueID
	// bootUnstamped counts what the boot settle read with no epoch (boot_epoch.go).
	bootUnstamped unstampedTally
	ops           *opMemory
	// locks are the per-goal and per-operation locks; cross are the few locks for decisions that span goals (goal_locks.go).
	locks goalLocks
	cross crossGoal
	// mem guards the two counters below and nothing else.
	mem sync.Mutex
	// ctl is what Stop reads without waiting for any goal: goals with a Stop in flight and their primary operations (control_marks.go).
	ctl controlMarks
	// unchanged counts saves skipped because nothing changed, for one log line a minute.
	unchanged struct {
		count  int
		logged time.Time
	}
	// rewrites counts goal file writes per goal for the repeated-write warning (save_rate.go).
	rewrites map[string]*rewriteWindow
	// watch raises the subscribers of goal writes (changes.go).
	watch statewatch.Hub
	// attr is the usage attribution batch and the attempt/origin -> goal index (attribution_batch.go).
	attr attribution
	// hist is the working history of unfinished goals (history_entry.go).
	hist *historyStore
	// moving is the goals whose history is being moved to its sidecar in the background (history_background.go); s.mem guards it.
	moving map[seam.OpaqueID]bool
	// cache is the in-memory copy of the goal files (goal_cache.go).
	cache goalCache
	// titles are the child command jobs' titles, read from their files once (job_title_cache.go).
	titles jobTitles
}

func NewStore(l *homes.Homes, resolver seam.GoalTargetResolver, log *slog.Logger) *Store {
	if log == nil {
		log = slog.Default()
	}
	s := &Store{homes: l, resolver: resolver, log: log, epoch: seam.NewOpaqueID(), ops: newOpMemory()}
	s.attr.init()
	if l != nil {
		s.hist = newHistoryStore(l.Files, log)
		processHistory.Store(s.hist)
		s.observeGoalChanges()
	}
	return s
}

func (s *Store) ReadGoal(ctx context.Context, q seam.GoalReadQuery) (seam.GoalReadReply, error) {
	if s == nil || s.homes == nil {
		return seam.GoalReadReply{}, fmt.Errorf("goals: authority unavailable")
	}
	if q.GoalID == "" && q.StandingAgentID == "" {
		return seam.GoalReadReply{}, fmt.Errorf("goals: goal or standing-agent scope required")
	}
	return s.readGoalPage(ctx, q)
}

func (s *Store) logApply(receipt seam.GoalReceipt, outcome string, cause error) {
	if s == nil || s.log == nil {
		return
	}
	attrs := []any{"module", "goals", "applied", outcome == "applied", "goal_id", receipt.GoalID,
		"goal_revision", receipt.Revision, "command_id", receipt.CommandID, "action", receipt.Action,
		"state", receipt.State, "outcome", outcome}
	if cause != nil {
		attrs = append(attrs, "cause_type", fmt.Sprintf("%T", cause))
		var typed seam.TypedError
		if errors.As(cause, &typed) && typed.Code == seam.CodeGoalActiveExists {
			// Its useful operator message contains the existing objective.
			attrs = append(attrs, "cause_code", typed.Code, "cause", "conversation already has an active goal")
		} else {
			attrs = append(attrs, "cause", cause.Error())
		}
		if isRefusal(cause) {
			// The caller's command was refused and the reason went back to
			// the caller; this is not a host fault.
			s.log.Info("goal command observed", append(attrs, "refusal", true, "receipt", true)...)
			return
		}
		s.log.Warn("goal command observed", attrs...)
		return
	}
	s.log.Info("goal command observed", attrs...)
}

func (s *Store) logEvent(message string, attrs ...any) {
	if s == nil || s.log == nil {
		return
	}
	base := []any{"module", "goals"}
	s.log.Info(message, append(base, attrs...)...)
}

var _ seam.GoalAuthority = (*Store)(nil)
