package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/depwait"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type laneJob struct {
	closeSafe  bool
	ctx        context.Context
	corr       string
	fn         func(context.Context)
	enqueuedAt time.Time
	// immediate jobs have no key: each runs on its own goroutine at once.
	immediate bool
	// key names the one target whose writes must stay ordered ("" = none).
	key    string
	lane   seam.AdmissionLane
	module seam.ModuleName
	schema string
}

type activeLaneJob struct {
	lane      seam.AdmissionLane
	corr      string
	key       string
	immediate bool
}

// keyQueue holds the jobs waiting behind the one job its key's worker is
// running. It exists only while that worker does: the worker deletes it, under
// Lanes.mu, in the same step that finds it empty.
type keyQueue struct {
	waiting []laneJob
}

// Lanes admits page requests. A request with a key (a conversation, a goal, a
// run: the one target whose writes must stay ordered) joins that key's FIFO,
// served by one goroutine that exists while the FIFO is not empty. A request
// with no key runs at once on its own goroutine. Two keys never wait for each
// other, and no request waits for a lane: the lane name only labels the log
// and picks the default key (defaultLaneKey). closeDone represents settlement
// of every job accepted before Close, including jobs that observe the canceled
// context.
type Lanes struct {
	log *slog.Logger

	mu              sync.Mutex
	closed          bool
	closing         bool
	lifetime        context.Context
	lifetimeCancel  context.CancelFunc
	keys            map[string]*keyQueue
	jobCtx          context.Context
	jobCancel       context.CancelFunc
	closeDone       chan struct{}
	closeStarted    bool
	pendingJobs     int
	ordinaryJobs    int
	ordinaryIngress int
	allIngress      int
	ordinaryChanged chan struct{}
	nextJobID       uint64
	active          map[uint64]activeLaneJob
	workWg          sync.WaitGroup // one per immediate job and per live key worker
	marks           map[string]laneMark
	commands        commandCalls // its own lock (command_once.go)
}

func NewLanes(log *slog.Logger) *Lanes {
	if log == nil {
		log = slog.Default()
	}
	lifetime, lifetimeCancel := context.WithCancel(context.Background())
	jobCtx, jobCancel := context.WithCancel(lifetime)
	return &Lanes{
		log: log, jobCtx: jobCtx, jobCancel: jobCancel, closeDone: make(chan struct{}),
		lifetime: lifetime, lifetimeCancel: lifetimeCancel,
		active: make(map[uint64]activeLaneJob),
		keys:   make(map[string]*keyQueue),
	}
}

// HostShutdownStarted reports the terminal lifetime signal. A declined close
// cancels jobCtx but leaves lifetime active, so it is not a shutdown receipt.
func (l *Lanes) HostShutdownStarted() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lifetime.Err() != nil
}

// Submit admits a job under the lane's default key (defaultLaneKey). It never
// waits for another job and never refuses for capacity.
func (l *Lanes) Submit(which seam.AdmissionLane, corr string, job func(context.Context)) (bool, *seam.Rejection) {
	return l.dispatch(which, l.defaultKeyFor(which, corr), corr, job, false, nil)
}

func (l *Lanes) dispatch(which seam.AdmissionLane, key, corr string, job func(context.Context), closeSafe bool, captured context.Context) (bool, *seam.Rejection) {
	if !which.Valid() {
		return false, l.reject(which, corr, seam.RejectInvalidTarget, 0)
	}
	l.mu.Lock()
	if l.closed || (l.closing && !closeSafe) {
		depth := l.waitingLocked(key)
		l.mu.Unlock()
		return false, l.reject(which, corr, seam.RejectShuttingDown, depth)
	}
	jobCtx := l.jobCtx
	if closeSafe {
		jobCtx = l.lifetime
	}
	if captured != nil {
		jobCtx = captured
	}
	if jobCtx.Err() != nil {
		l.mu.Unlock()
		return false, l.reject(which, corr, seam.RejectShuttingDown, 0)
	}
	module := seam.ModuleBridge
	mark := l.admitMarkLocked(corr)
	if mark.poll {
		module = seam.ModulePoll
	}
	j := laneJob{ctx: jobCtx, closeSafe: closeSafe, corr: corr, fn: job, enqueuedAt: time.Now(),
		immediate: key == "", key: key, lane: which, module: module, schema: mark.schema}
	if !closeSafe {
		l.ordinaryJobs++
	}
	l.pendingJobs++
	spawn, depth := true, 0
	if key != "" {
		if q := l.keys[key]; q != nil {
			q.waiting = append(q.waiting, j)
			spawn, depth = false, len(q.waiting)
		} else {
			l.keys[key] = &keyQueue{}
		}
	}
	if spawn {
		l.workWg.Add(1) // fenced against Retire by mu and l.closed
	}
	l.mu.Unlock()
	l.log.Debug("job.admitted", seam.LogKeyModule, string(module), "lane", string(which),
		"correlation_id", corr, "schema", mark.schema, "key", keyLabel(key), "queued_behind", depth)
	if spawn {
		go l.work(j)
	}
	return true, nil
}

// work runs j, then every job that queued under the same key behind it, one at
// a time and in order, and exits when the key's FIFO is empty.
func (l *Lanes) work(j laneJob) {
	defer l.workWg.Done()
	l.runJob(j)
	if j.immediate {
		return
	}
	for {
		l.mu.Lock()
		q := l.keys[j.key]
		if len(q.waiting) == 0 {
			delete(l.keys, j.key)
			l.mu.Unlock()
			return
		}
		j = q.waiting[0]
		q.waiting[0] = laneJob{}
		q.waiting = q.waiting[1:]
		l.mu.Unlock()
		l.runJob(j)
	}
}

func (l *Lanes) reject(which seam.AdmissionLane, corr string, code seam.RejectionCode, depth int) *seam.Rejection {
	return &seam.Rejection{
		Envelope: seam.Envelope{TraceID: seam.OpaqueID(corr), CreatedAt: time.Now(), Redaction: seam.StandardRedaction()},
		Lane:     which, Code: code, Bound: 0, ObservedDepth: depth, Error: nil,
	}
}

func (l *Lanes) runJob(j laneJob) {
	jobID, startedAt := l.trackJob(j)
	defer func() {
		l.settleJob(jobID, j, startedAt)
	}()
	defer func() {
		if recovered := recover(); recovered != nil {
			l.log.Error("job panic recovered", seam.LogKeyModule, string(seam.ModuleBridge),
				"lane", string(j.lane), "correlation_id", j.corr, "key", keyLabel(j.key), "panic", recovered)
		}
	}()
	if j.fn == nil {
		return
	}
	jobCtx := j.ctx
	if jobCtx == nil {
		l.mu.Lock()
		jobCtx = l.jobCtx
		l.mu.Unlock()
	}
	// A keyed job holds every request queued behind it: its hold receipt names
	// what it waited on (lanes_hold.go). An immediate job holds nobody, so it
	// skips the stack watch.
	ctx, waits := depwait.With(jobCtx)
	var watch *holdWatch
	if !j.immediate {
		watch = watchHold()
	}
	defer func() { watch.stop(); l.reportHold(j, startedAt, waits, watch) }()
	j.fn(ctx)
}

// Depths returns a point-in-time queue observation. Bound zero means there is
// no configured queue ceiling; depth is the actual queued (not running) work.
func (l *Lanes) Depths() map[seam.AdmissionLane]seam.QueueDepth {
	l.mu.Lock()
	defer l.mu.Unlock()
	queued := l.waitingByLaneLocked()
	return map[seam.AdmissionLane]seam.QueueDepth{
		seam.LaneCommand:    {Lane: seam.LaneCommand, Bound: 0, Depth: queued[string(seam.LaneCommand)]},
		seam.LaneCancel:     {Lane: seam.LaneCancel, Bound: 0, Depth: queued[string(seam.LaneCancel)]},
		seam.LaneDiagnostic: {Lane: seam.LaneDiagnostic, Bound: 0, Depth: queued[string(seam.LaneDiagnostic)]},
	}
}

// Close stops new admission, cancels the lifetime context, and lets each key
// worker invoke every already-admitted callback with that canceled context so
// its owner can settle/reply. It waits for those callbacks or returns ctx's
// error; cooperative callbacks continue settling after a caller timeout.
func (l *Lanes) Close(ctx context.Context) error {
	l.Retire()
	l.mu.Lock()
	done := l.closeDone
	l.mu.Unlock()
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		l.logUnsettledSnapshot(ctx.Err())
		return fmt.Errorf("bridge: lanes close still settling admitted work: %w", ctx.Err())
	}
}
