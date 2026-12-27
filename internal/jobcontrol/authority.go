// Package jobcontrol joins durable command-job state, contained processes and
// bounded output. Background jobs have independent lifetimes; foreground parent
// cancellation and the execution deadline remain authoritative until their
// exact waiter is transferred, which makes the job a background job.
package jobcontrol

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type Options struct {
	Store       seam.JobRepository
	Sources     seam.JobSourceAuthority
	OutputStore seam.JobOutputRepository
	Launcher    seam.JobProcessLauncher
	Owner       seam.HostProcessIdentity
	Observe     seam.HostProcessObserver
	// KillOrphan resolves the process group of a job whose host is gone. It is
	// called only after that host was confirmed dead.
	KillOrphan func(context.Context, seam.HostProcessIdentity) (seam.OrphanOutcome, error)
	Logger     *slog.Logger
}

type Authority struct {
	Options
	// admitMu: starts hold it shared; shutdown takes it exclusively once to wait for them.
	// A control (cancel, move, fence) never holds it across I/O: it only takes it for an
	// instant to count itself into controls. Nothing but shutdown takes it exclusively.
	admitMu   sync.RWMutex
	starting  atomic.Int32  // starts between their durable admission and their publication in live
	recoverMu sync.Mutex    // Serializes recovery; never acquired by launch/control.
	mu        sync.Mutex    // Protects only in-memory map publication.
	fences    workdirFences // workdir_fence.go: folders being removed; checked inside admitMu
	live      map[seam.JobTarget]*execution
	wg        sync.WaitGroup
	controls  sync.WaitGroup
	closing   atomic.Bool
	closeOnce sync.Once
	closed    chan struct{}
	link      atomic.Pointer[AdmissionLink]    // observers.go
	terminal  atomic.Pointer[TerminalObserver] // observers.go
	moved     atomic.Pointer[MovedLink]        // observers.go
	input     atomic.Pointer[InputWaiting]     // observers.go
	repeats   diag.Transition                  // orphan reconciliation: one episode per key
}

type execution struct {
	job                      seam.JobRecord
	process                  seam.JobProcess
	capture                  seam.JobOutputCapture
	outputPending            bool
	outputAwaitingQuiescence bool
	cleanupEvidencePending   bool
	cleanupCloseErr          error // original close failure, retained with the owner
	terminationEvidenceMu    sync.Mutex
	stopCommands             map[seam.OpaqueID]*liveStop
	terminationUnconfirmed   map[seam.OpaqueID]error // bounded by admitted actions
	launchCancel             context.CancelFunc
	ready, done              chan struct{}
	transferred              chan struct{}
	waiter                   seam.JobWaiterIdentity // a foreground job's waiter; zero for background
	executionDeadline        time.Time              // immutable admission deadline, only while attached
	transferOnce             sync.Once
	readyOnce                sync.Once
	shutdown                 atomic.Bool
	// cancelIntent is set before the process is ended by a stop. recordMu is held
	// shared by a stop from before the kill until its record is written; the owner's
	// settlement waits on it so the outcome it reads includes that record.
	cancelIntent atomic.Bool
	killSent     atomic.Bool // a terminate request has been issued (or is unconfirmed)
	// foregroundClaim is the one-way decision between a move to the background
	// and a foreground fence: whoever claims it first decides, and neither may
	// undo the other (805). See allowTransfer, claimFastFence and fenceRecorded.
	foregroundClaim     atomic.Uint32
	recordMu            sync.RWMutex
	processComplete     atomic.Bool
	holdRelease         atomic.Bool
	closeFailed         atomic.Bool
	cleanupUnobservable atomic.Bool
	externalUnconfirmed atomic.Bool
	resources           seam.JobProcessSpec
	releaseOnce         sync.Once
	pendingSettlement   *seam.JobSettlement

	escapedCancel          bool // qualified native observation; launch resources remain untouched
	escapedHandlesReleased bool
	escapedWitnessSaved    bool
}

// The claim states of an execution's foreground lifetime. It starts unclaimed
// and moves forward once; there is no path back to unclaimed.
const (
	// unclaimed: neither a transfer attempt nor a fast fence has acted yet, so a
	// fast fence keeps its act-first kill and a move may still claim writerFirst.
	unclaimed uint32 = iota
	// writerFirst: a transfer attempt owns the decision. In-flight and repeated
	// moves keep going through the Jobs writer, even after one failed, because
	// the durable outcome of a failed write can be uncertain.
	writerFirst
	// fenceFirst: a fast fence won and acts before any write. No transfer is
	// admitted until that fence's durable record lands (fenceRecorded).
	fenceFirst
)

// allowTransfer admits a move to the background for this execution. The first
// transfer attempt claims writerFirst; concurrent and repeated moves are
// admitted so the Jobs writer decides, and the claim is never reset.
func (e *execution) allowTransfer() bool {
	if e.foregroundClaim.CompareAndSwap(unclaimed, writerFirst) {
		return true
	}
	return e.foregroundClaim.Load() == writerFirst
}

// claimFastFence admits the act-first kill of a foreground fence. Exactly one
// fence may win; under writerFirst the Jobs writer decides before any kill, and
// a later fence in the same episode does not kill again.
func (e *execution) claimFastFence() bool {
	return e.foregroundClaim.CompareAndSwap(unclaimed, fenceFirst)
}

// fenceRecorded follows a successful durable fence: the fast fence has recorded
// its cause, so a move arriving after it is the Jobs writer's to decide (replay
// or terminal), not a refusal. A failed or losing fence never calls this, so it
// cannot undo a winner.
func (e *execution) fenceRecorded() {
	e.foregroundClaim.CompareAndSwap(fenceFirst, writerFirst)
}

func New(options Options) (*Authority, error) {
	if options.Store == nil || options.OutputStore == nil || options.Launcher == nil ||
		options.Owner.MachineID == "" || options.Owner.PID == 0 || options.Owner.CreationToken == "" {
		return nil, problem(seam.CodeJobInvalid, "command-job authorities or owner are unavailable")
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	options.Logger = options.Logger.With("module", "jobs")
	return &Authority{Options: options, live: make(map[seam.JobTarget]*execution), closed: make(chan struct{})}, nil
}

func (a *Authority) Start(ctx context.Context, intent seam.JobStartIntent, spec seam.JobProcessSpec) (seam.JobAdmission, error) {
	// The result is owed to the conversation that started the job: its parent
	// is qualified here as for a foreground job, and the job file is admitted
	// with the waiter already transferred to it (gormlin_bugs:623).
	repo, ok := a.Store.(seam.ForegroundJobRepository)
	if !ok {
		return seam.JobAdmission{}, problem(seam.CodeJobInvalid, "background jobs need the foreground job repository to owe their result to a parent")
	}
	qualified, parent, err := a.QualifyJobProducer(ctx, intent.Producer)
	if err != nil {
		return seam.JobAdmission{}, err
	}
	intent.Producer = qualified
	if err := validateProducer(intent.Producer); err != nil {
		return seam.JobAdmission{}, err
	}
	// The host owner is set here, never accepted from tool JSON.
	intent.Owner = a.Owner
	intent.Command.Executable = spec.Executable
	intent.Command.ResolvedWorkdir, intent.LaunchTemp = spec.Workdir, spec.TempDir
	intent.Command.Argv = append([]string(nil), spec.Args...)
	spec.Args, spec.Env = append([]string(nil), spec.Args...), cloneEnv(spec.Env)
	a.admitMu.RLock()
	defer a.admitMu.RUnlock()
	if a.closing.Load() {
		return seam.JobAdmission{}, problem(seam.CodeJobDenied, "command-job owner is shutting down or requires recovery")
	}
	if err := a.admitUnderFence(spec.Workdir); err != nil {
		return seam.JobAdmission{}, err
	}
	a.starting.Add(1)
	defer a.starting.Add(-1)
	admitted, err := repo.AdmitBackground(ctx, intent, parent)
	if err != nil {
		return admitted.JobAdmission, err
	}
	admission := admitted.JobAdmission
	if err = a.linkAdmitted(ctx, admission.Job); err != nil {
		return seam.JobAdmission{}, err
	}
	launchCtx, cancel := context.WithCancel(context.Background())
	e := &execution{job: admission.Job, launchCancel: cancel, ready: make(chan struct{}), done: make(chan struct{})}
	a.mu.Lock()
	a.live[e.job.JobTarget] = e
	a.wg.Add(1)
	a.mu.Unlock()
	go a.run(launchCtx, e, spec)
	a.Logger.Info("job admitted to owned execution", "receipt", true, "job_id", e.job.JobID,
		"job_attempt_id", e.job.JobAttemptID, "operation_id", e.job.Producer.OperationID,
		"tool_call_id", e.job.Producer.ToolCallID, "waiter_id", admitted.Waiter.WaiterID,
		"result_to_conversation", parent.Conversation.ConversationID)
	return admission, nil
}

func cloneEnv(env []string) []string {
	if env == nil {
		return nil
	}
	return append([]string{}, env...)
}

func (e *execution) publishReady() { e.readyOnce.Do(func() { close(e.ready) }) }

func (a *Authority) lookup(target seam.JobTarget) *execution {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.live[target]
}

func durableContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func problem(code seam.Code, message string) error {
	return seam.TypedError{Code: code, Message: message}
}

func validateProducer(p seam.JobProducer) error {
	if p.Kind == "" || p.ConversationID == "" || p.StandingAgentID == "" || p.OperationID == "" || p.ToolCallID == "" || p.ConfigRevision.IsZero() {
		return problem(seam.CodeJobInvalid, "accepted command-job producer coordinates are incomplete")
	}
	return nil
}

func errorCode(err error) seam.Code {
	var jobError interface{ JobErrorCode() seam.Code }
	if errors.As(err, &jobError) {
		return jobError.JobErrorCode()
	}
	var typed seam.TypedError
	if errors.As(err, &typed) {
		return typed.Code
	}
	var pointer *seam.TypedError
	if errors.As(err, &pointer) {
		return pointer.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "dependency_timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "dependency_cancelled"
	}
	return "dependency_failure"
}

func (a *Authority) recordError(e *execution, phase string, err error) {
	if err == nil {
		return
	}
	fields := []any{"job_id", e.job.JobID, "job_attempt_id", e.job.JobAttemptID,
		"operation_id", e.job.Producer.OperationID, "phase", phase, "cause_code", errorCode(err)}
	var processError interface{ ProcessFailureStage() string }
	if errors.As(err, &processError) {
		fields = append(fields, "process_stage", processError.ProcessFailureStage())
	}
	var number syscall.Errno
	if errors.As(err, &number) {
		fields = append(fields, "os_error", uint64(number))
	}
	fields = append(fields, "effect", "job step did not complete")
	if errorCode(err) == "dependency_cancelled" {
		// A cancelled step is the lifecycle working (stop, quit), not a fault.
		a.Logger.Info("job step cancelled", append(fields, "receipt", true)...)
		return
	}
	a.Logger.Error("job dependency failed", fields...)
}

var _ seam.CommandJobs = (*Authority)(nil)
