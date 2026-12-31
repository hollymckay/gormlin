// Package dagcontrol drives durable DAG intent through existing child authorities.
package dagcontrol

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type Config struct {
	Store         *dag.Store
	Conversations *conversation.Store
	Messages      interface {
		Cancel(context.Context, seam.OpaqueID) (seam.CancelOutcome, error)
	}
	// CancelCommands stops the commands an attempt's worker left running.
	CancelCommands func(ctx context.Context, attempt seam.OpaqueID) error
	// MessageRegistryReady is false only before this process can admit any
	// message operation. Cold control then saves the same run fence directly.
	MessageRegistryReady func() bool
	Logger               *slog.Logger
	RefreshRunEvidence   func(context.Context, seam.OpaqueID) (RunEvidenceOutcome, error)
	// AwaitEvidenceSources, when set, is called before every evidence sweep and returns once the retained history a
	// refresh reads is in memory (run_evidence_wait.go).
	AwaitEvidenceSources runEvidenceAwait
	// RunChanges tells the service that a job file was written (a run, its holds, its results), by any writer.
	RunChanges func(func(kind string)) (stop func())
	// SubscribeConfig tells the service of a configuration change: a held run may now be admissible.
	SubscribeConfig func(func(config.Snapshot)) (unsubscribe func())
	// Ready, when set, holds the first (catch-up) pass until the host is published.
	Ready             <-chan struct{}
	MergeConflictWake *MergeConflictWakeConfig
}
type Service struct {
	cfg                  Config
	ctx                  context.Context
	cancel               context.CancelFunc
	done                 chan struct{}
	wake                 chan struct{}
	book                 passBook // why the loop was woken and what is armed (service_wake.go)
	passes               atomic.Int64
	mergeWakeSeen        bool // this paged sweep observed an owed merge wake
	mergeWakeStops       mergeWakeStopMarks
	mergeWakeHanded      map[seam.OpaqueID]string // last hand-off outcome logged per notification (tick goroutine only)
	mergeWakeOwed        atomic.Bool
	goalHeld             atomic.Bool // the last pass saw a task held for its goal: a goal write may release it (service_subscribe.go)
	unsubscribe          []func()
	once                 sync.Once
	cursor               int64
	sweepGen             uint64       // the change count when the current sweep of runs started
	flight               cancelFlight // stops in progress and the responses they got (cancel_deliver.go)
	sweeping             atomic.Bool  // the background sweep of saved cancels is running
	sweepAgain           atomic.Bool  // asked to go round again while it ran
	holds                map[seam.OpaqueID]holdState
	firedThrough         time.Time                  // holds due at or before this time have already woken a pass
	settled              map[seam.OpaqueID]int64    // finished runs passed at this revision
	noticesOwed          map[seam.OpaqueID]retry    // runs whose parent's inbox refused a notice (settled_runs.go)
	noMain               map[seam.OpaqueID]struct{} // runs with a notice for an agent that has no Main (settled_runs.go)
	mainAppeared         atomic.Bool                // an agent that had no Main got one
	evidenceDone         <-chan struct{}
	evidenceWake         chan struct{}
	queuedRetries        queuedRetryFlights
	background           backgroundWork  // sweeps, stops and controls that write run files; Close waits for them (background_work.go)
	testAfterQualified   func()          // tests only: runs once a stop or cancel has qualified, before any child is asked
	waiters              rulingWaiters   // workers waiting for a ruling, woken on a run write (worker_hold.go)
	scanFailing          diag.Transition // the current discovery failure episode
	cancelRecoverFailing diag.Transition
}
type holdState struct {
	reason             string
	until              time.Time
	delay              time.Duration
	first              time.Time
	tries              int
	nonContentionTries int
	warned             bool
	parked             bool // its conversation no longer exists: it waits for one to come back, not for a timer
	parkReceipt        bool // parked INFO already emitted during this uninterrupted hold episode
	wedged             bool // the ERROR for a hold past wedgedAfter was written
	progressProbe      progressProbeStreak
}

// wedgedAfter is how long a run may go without advancing before it is broken
// (ERROR), not about to break (the WARN above): its stopped or finished
// attempts are not settled and their slots stay taken. Run 1947018d sat
// "running" for 30+ minutes after stop_run with one WARN (gormlin_bugs:547).
const wedgedAfter = 5 * time.Minute

func New(ctx context.Context, cfg Config) (*Service, error) {
	if ctx == nil || cfg.Store == nil || cfg.Conversations == nil || cfg.Messages == nil {
		return nil, fmt.Errorf("dagcontrol: complete authority configuration required")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	cfg.Logger = cfg.Logger.With("module", "conversation", "component", "dag")
	lifetime, cancel := context.WithCancel(ctx)
	s := &Service{cfg: cfg, ctx: lifetime, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), holds: make(map[seam.OpaqueID]holdState)}
	if cfg.RefreshRunEvidence != nil {
		s.evidenceWake = make(chan struct{}, 1)
	}
	s.subscribe()
	// An admitted attempt that never starts, and a task waiting out a transient provider failure, have no
	// event of their own: the store arms a timer per attempt and asks for one pass when it is due
	// (dag/dispatch_stall.go, dag/transient_retry_run.go).
	cfg.Store.SetDispatchStallWake(func() { s.signal("attempt_timer_due", true) })
	s.evidenceDone = startRunEvidenceRefresh(lifetime, cfg.Store.ScanEvidenceRuns, cfg.Store.ConfirmRunEvidence, cfg.RefreshRunEvidence, cfg.AwaitEvidenceSources, cfg.Logger, s.evidenceWake, cfg.Ready)
	go s.loop()
	return s, nil
}

// runPassBudget bounds one run's pass: recovering its admissions and
// reconciling its results. After a restart both read the saved conversation
// history, which on a large profile takes longer than ten seconds; a bound
// shorter than the read fails every pass and the run never advances.
const runPassBudget = 90 * time.Second

func (s *Service) Close() {
	if s != nil {
		s.once.Do(func() {
			for _, stop := range s.unsubscribe {
				stop()
			}
			s.cfg.Store.SetDispatchStallWake(nil)
			s.cancel()
			<-s.done
			s.background.closeAndWait()
			s.queuedRetries.closeAndWait()
			if s.evidenceDone != nil {
				<-s.evidenceDone
			}
		})
	}
}

// notify reports an operator or worker control (a run created or controlled, a hold begun, ruled or ended).
func (s *Service) notify() { s.signal("control", true) }
func (s *Service) QueryDAG(ctx context.Context, q seam.DAGQuery) (seam.DAGSnapshot, error) {
	return s.cfg.Store.QueryDAG(ctx, q)
}

// hold backs a run off after a failed stage and warns once per uninterrupted outage.
// It reports whether the hold was recorded: a stage cut short by the
// service closing is not a hold, and the run is passed again on restart.
func (s *Service) hold(run seam.OpaqueID, state, stage string, err error, elapsed time.Duration) bool {
	return s.holdRun(seam.DAGRunSummary{RunID: run, State: seam.DAGTaskState(state)}, stage, err, elapsed)
}

func (s *Service) holdRun(run seam.DAGRunSummary, stage string, err error, elapsed time.Duration) bool {
	id := run.RunID
	if errors.Is(err, context.Canceled) {
		return false
	}
	reason := stage + ":" + causeKey(err)
	prior := s.holds[id]
	now := time.Now()
	tries, first, warned := 1, now, false
	nonContentionTries := 0
	if prior.tries > 0 {
		// A streak ends only when a pass succeeds. Changes in the failing stage
		// or cause still belong to the same outage for this run.
		tries, first, warned = prior.tries+1, prior.first, prior.warned
		nonContentionTries = prior.nonContentionTries
		if first.IsZero() {
			first = now
		}
	}
	contention := dag.IsDAGContention(err)
	if !contention {
		nonContentionTries++
	}
	delay := prior.delay * 2
	if delay < time.Second {
		delay = time.Second
	}
	if delay > time.Minute {
		delay = time.Minute
	}
	var typed seam.TypedError
	typedCause := errors.As(err, &typed)
	parked := typedCause && typed.Code == seam.CodeConversationMissing
	// A8 reports a WARN at the admission owner for each actual refusal. Keep
	// the backoff, but never send this pass's second WARN or report a run-wide
	// wedge for a task-local failure the admission owner already handles.
	a8Warned := typedCause && typed.Code == seam.CodeDAGHeld && typed.UnderlyingCause.Source == "internal/dag" &&
		typed.UnderlyingCause.Type == "merge_conflict_inputs_recurred"
	warned = warned || a8Warned
	wedged, probe := prior.wedged, prior.progressProbe
	if !parked {
		attrs := []any{"run_id", id, "hold_reason", reason, "stage", stage, causeAttr(err),
			"effect", "this run was not advanced at the " + stage + " step; it is retried automatically, other runs continue"}
		if warned || (!contention && nonContentionTries >= 3) || now.Sub(first) >= 30*time.Second {
			if !warned {
				operatorAction := "inspect the held run and address the cause before retrying"
				if contention {
					operatorAction = "check again if the in-progress admission does not settle; retries continue automatically"
				}
				s.cfg.Logger.Warn("DAG run is stuck; inspect its reconciliation hold", append(attrs,
					"consecutive_attempts", tries, "outage_ms", now.Sub(first).Milliseconds(),
					"operator_action", operatorAction)...)
			} else {
				s.cfg.Logger.Info("DAG reconciliation still held", append(attrs,
					"consecutive_attempts", tries, "outage_ms", now.Sub(first).Milliseconds())...)
			}
			warned = true
			if !wedged && !contention && !a8Warned && now.Sub(first) >= wedgedAfter && !s.probeRunProgress(run, &probe) {
				wedged = true
				s.cfg.Logger.Error("DAG run wedged: not advanced past its bound", append(attrs,
					"consecutive_attempts", tries, "outage_ms", now.Sub(first).Milliseconds(), "bound_ms", wedgedAfter.Milliseconds(),
					"broken", "its attempts are not settled and their admission slots stay taken until this cause clears")...)
			}
		} else {
			s.cfg.Logger.Debug("DAG reconciliation held", append(attrs, "consecutive_attempts", tries, "outage_ms", now.Sub(first).Milliseconds())...)
		}
	}
	parkReceipt := prior.parkReceipt || parked
	if _, exists := s.holds[id]; !exists && len(s.holds) >= 4096 {
		s.makeHoldRoom(id)
	}
	s.holds[id] = holdState{reason: reason, until: now.Add(delay), delay: delay, first: first, tries: tries, warned: warned,
		nonContentionTries: nonContentionTries, parked: parked, parkReceipt: parkReceipt,
		wedged: wedged, progressProbe: probe}
	if parked && !prior.parkReceipt {
		s.cfg.Logger.Info("DAG run parked: parent conversation no longer exists", "receipt", true, "run_id", id,
			"cause", causeKey(err), "effect", "run waits for its parent conversation to return")
	}
	return true
}

func (s *Service) recoverHold(run seam.OpaqueID) {
	s.endHold(run, "recovered")
}

func (s *Service) endHold(run seam.OpaqueID, outcome string) {
	prior, ok := s.holds[run]
	if !ok {
		return
	}
	delete(s.holds, run)
	if prior.warned {
		attrs := []any{"receipt", true, "run_id", run, "ended_as", outcome,
			"prior_hold_reason", prior.reason, "failed_attempts", prior.tries, "outage_ms", time.Since(prior.first).Milliseconds()}
		if outcome == "recovered" {
			s.cfg.Logger.Info("DAG reconciliation recovered", append(attrs, "recovered", true)...)
		} else {
			s.cfg.Logger.Info("DAG reconciliation hold ended", attrs...)
		}
	}
}

func (s *Service) makeHoldRoom(except seam.OpaqueID) {
	var victim seam.OpaqueID
	for run := range s.holds {
		if run != except {
			if _, settled := s.settled[run]; settled {
				victim = run
				break
			}
		}
	}
	if victim == "" {
		oldest := time.Time{}
		for run, hold := range s.holds {
			if run != except && (oldest.IsZero() || hold.first.Before(oldest)) {
				victim, oldest = run, hold.first
			}
		}
	}
	if victim != "" {
		hold := s.holds[victim]
		delete(s.holds, victim)
		if hold.warned {
			s.cfg.Logger.Info("DAG reconciliation hold tracking evicted", "receipt", true, "run_id", victim,
				"ended_as", "evicted", "prior_hold_reason", hold.reason, "failed_attempts", hold.tries,
				"outage_ms", time.Since(hold.first).Milliseconds())
		}
	}
}

var _ seam.DAGControl = (*Service)(nil)

func terminalRunState(state string) bool {
	switch state {
	case "completed", "failed", "cancelled", "interrupted":
		return true
	}
	return false
}
