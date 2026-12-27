package workexecution

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// owed names the steps a pass must run. A producer of change sets the step the change concerns; nothing sets
// a step on a clock.
type owed struct {
	work     bool // sweep the enrolled work: start, advance, capture and publish each child
	inbox    bool // start queued inbox items whose conversation is idle
	jobs     bool // deliver job results already queued in process
	settle   bool // dismiss final holds without re-queueing archived parents
	recovery bool // re-examine the retained job results (catch-up, and the retry of held ones)
	release  bool // retry held enrolled work now: the configuration changed or a conversation came back
}

func allSteps() owed { return owed{work: true, inbox: true, jobs: true, recovery: true} }

func (o owed) any() bool { return o.work || o.inbox || o.jobs || o.settle || o.recovery || o.release }

func (o owed) merge(p owed) owed {
	return owed{work: o.work || p.work, inbox: o.inbox || p.inbox, jobs: o.jobs || p.jobs,
		settle: o.settle || p.settle, recovery: o.recovery || p.recovery, release: o.release || p.release}
}

func (o owed) names() string {
	var out []string
	for _, s := range []struct {
		on   bool
		name string
	}{{o.work, "work"}, {o.inbox, "inbox"}, {o.jobs, "jobs"}, {o.settle, "job_settlement"}, {o.recovery, "job_recovery"}, {o.release, "release_holds"}} {
		if s.on {
			out = append(out, s.name)
		}
	}
	return strings.Join(out, ",")
}

// wakeBook is what the executor owes a pass and the buffered channel that wakes its loop. A report is a
// non-blocking send, so producers never wait on the executor and many reports coalesce into one pass.
type wakeBook struct {
	mu      sync.Mutex
	owed    owed
	reasons map[string]int
	gen     uint64 // counts reported changes to the enrolled work
	ch      chan struct{}
}

func (w *wakeBook) init() {
	w.ch = make(chan struct{}, 1)
	w.reasons = map[string]int{}
}

// owe records that steps are owed a pass, for reason, and wakes the loop. change is true when a producer
// reported a change to the enrolled work (it ends a sweep that started before it); false for the executor's
// own continuation of a bounded pass.
func (e *Executor) owe(steps owed, reason string, change bool) {
	w := &e.wake
	w.mu.Lock()
	w.owed = w.owed.merge(steps)
	if w.reasons == nil {
		w.reasons = map[string]int{}
	}
	if len(w.reasons) < 64 {
		w.reasons[reason]++
	}
	if change && steps.work {
		w.gen++
	}
	w.mu.Unlock()
	select {
	case w.ch <- struct{}{}:
	default:
	}
}

// take clears and returns what is owed and why.
func (w *wakeBook) take() (owed, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	steps := w.owed
	w.owed = owed{}
	parts := make([]string, 0, len(w.reasons))
	for reason, n := range w.reasons {
		if n > 1 {
			parts = append(parts, reason+"x"+strconv.Itoa(n))
		} else {
			parts = append(parts, reason)
		}
	}
	sort.Strings(parts)
	clear(w.reasons)
	return steps, strings.Join(parts, ",")
}

func (w *wakeBook) generation() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.gen
}

// loop is blocked until a change is reported or an armed retry is due. It runs one catch-up pass when the
// host is ready, since a change made while Gormlin was closed has no event.
func (e *Executor) loop() {
	defer close(e.done)
	if e.ready != nil {
		select {
		case <-e.ctx.Done():
			return
		case <-e.ready:
		}
	}
	e.owe(allSteps(), "catch_up", true)
	var burst burstGuard
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		var due <-chan time.Time
		if at := e.nextDue(); !at.IsZero() {
			timer.Reset(max(time.Until(at), 0))
			due = timer.C
		} else {
			timer.Stop()
		}
		select {
		case <-e.ctx.Done():
			return
		case <-e.wake.ch:
		case <-due:
			e.oweDue(time.Now())
		}
		steps, reasons := e.wake.take()
		if !steps.any() {
			continue
		}
		if wait, first := burst.admit(time.Now()); wait > 0 {
			if first {
				e.log.Warn("work executor is woken without pause", "passes_per_second", burstLimit, "woken_by", reasons,
					"effect", "passes wait out the rest of each second while a producer keeps reporting changes")
			}
			select {
			case <-e.ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		e.passes.Add(1)
		e.log.Debug("work executor pass", "woken_by", reasons, "steps", steps.names())
		e.tick(steps)
	}
}

// nextDue is the earliest time a retry this executor armed is due: an enrolled origin's backoff (an origin
// parked on an inactive parent waits for the conversation to come back instead), or a job-result or inbox
// retry. Zero when nothing is armed, so an idle executor has no timer.
func (e *Executor) nextDue() time.Time {
	at := e.retry.next()
	e.mu.Lock()
	for origin, state := range e.backoff {
		if _, parked := e.parked[origin]; parked || !state.until.After(e.firedThrough) {
			continue
		}
		if at.IsZero() || state.until.Before(at) {
			at = state.until
		}
	}
	e.mu.Unlock()
	return at
}

// oweDue owes the steps whose retry time has come. A backoff that fired is not armed again until the origin
// is held again, so a stale entry never fires twice.
func (e *Executor) oweDue(now time.Time) {
	e.mu.Lock()
	work := false
	for origin, state := range e.backoff {
		if _, parked := e.parked[origin]; !parked && state.until.After(e.firedThrough) && !state.until.After(now) {
			work = true
		}
	}
	e.firedThrough = now
	e.mu.Unlock()
	if work {
		e.owe(owed{work: true}, "retry_due:enrolled_work", false)
	}
	if steps := e.retry.due(now); steps.any() {
		e.owe(steps, "retry_due:"+steps.names(), false)
	}
}
