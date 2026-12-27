package workexecution

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// An enrolled origin whose reconcile keeps failing is retried at its backoff until it has failed
// maxHoldAttempts times in a row or has been failing for maxHoldElapsed, whichever comes first. Then it is
// abandoned: a typed terminal state, one WARN, no more sweeping. One success ends the run of failures.
const (
	maxHoldAttempts = 50
	maxHoldElapsed  = 30 * time.Minute
)

// abandonIfExhausted ends the retries of an origin that used up its bound. It returns true when it abandoned
// the origin. err is the failure that just happened: the last cause.
func (e *Executor) abandonIfExhausted(origin seam.OpaqueID, err error) bool {
	e.mu.Lock()
	hold := e.enrollHolds[string(origin)]
	if hold == nil || (hold.attempts < maxHoldAttempts && time.Since(hold.since) < maxHoldElapsed) {
		e.mu.Unlock()
		return false
	}
	delete(e.enrollHolds, string(origin))
	delete(e.backoff, string(origin))
	e.mu.Unlock()
	for key := range hold.keys {
		e.notes.Clear(key)
	}
	now := time.Now()
	cause := boundedError(err)
	rec := seam.WorkExecutionAbandoned{WorkOriginID: origin, LastCause: cause, Attempts: hold.attempts, FirstFailed: hold.since, AbandonedAt: now}
	if !e.store.RecordWorkExecutionAbandoned(rec) {
		return true
	}
	e.log.Warn("enrollment abandoned", "receipt", true, "work_origin_id", safeID(origin), "attempts", hold.attempts,
		"elapsed", now.Sub(hold.since).Round(time.Second), "max_attempts", maxHoldAttempts, "max_elapsed", maxHoldElapsed,
		"cause", cause, "detail", causeDetail(err),
		"effect", "enrolled work is no longer reconciled or swept; it shows as abandoned (not completed) in its snapshot and the worker roster; restart retries it")
	return true
}

// skipSettled reports whether an origin was settled (its outcome terminal and delivered) and nothing new has
// happened to it. A new turn revives it for one full reconcile.
func (e *Executor) skipSettled(origin seam.OpaqueID) bool {
	e.mu.Lock()
	count, ok := e.settled[string(origin)]
	e.mu.Unlock()
	if !ok {
		return false
	}
	if now := e.store.WorkTurnCount(origin); now != count {
		e.mu.Lock()
		delete(e.settled, string(origin))
		e.mu.Unlock()
		e.log.Debug("settled enrollment revived", "work_origin_id", safeID(origin), "turns_at_settle", count, "turns_now", now)
		return false
	}
	return true
}

// settleTerminal takes a child origin out of the sweep once its outcome is terminal and everything it owed
// the parent has been delivered: a result with no rollover to continue in that did not leave a Jobs task open, or a stop with no turn still
// open, and nothing waiting (no running job, no undelivered result). turns is the count read before this pass
// decided anything.
func (e *Executor) settleTerminal(origin seam.OpaqueID, snapshot seam.WorkExecutionSnapshot, turns int) bool {
	stopped := snapshot.Stop != nil || snapshot.OperatorStop != nil
	finished := snapshot.Invocation != nil && snapshot.Invocation.Result != nil
	if !(stopped || finished) || (snapshot.Invocation != nil && snapshot.Invocation.Result == nil) || snapshot.RolloverCommandID != "" || snapshot.RolloverPending || (snapshot.OpenTurn != nil && !stopped) {
		return false
	}
	e.mu.Lock()
	_, already := e.settled[string(origin)]
	e.mu.Unlock()
	if e.store.ChildOriginWaiting(origin) != 0 {
		return false
	}
	e.mu.Lock()
	if !already && len(e.settled) >= maxCacheEntries {
		e.settled = make(map[string]int)
	}
	e.settled[string(origin)] = turns
	e.mu.Unlock()
	if !already {
		e.log.Info("enrollment settled", "receipt", true, "work_origin_id", safeID(origin), "stopped", stopped, "result_recorded", finished, "turns", turns,
			"cause", "outcome is terminal and its result reached the parent",
			"effect", "left the enrolled-work sweep; a new turn puts it back")
	}
	return true
}
