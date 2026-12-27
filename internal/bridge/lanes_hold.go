package bridge

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/depwait"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A keyed job holds every request queued behind its key for as long as it
// runs; an immediate job holds nobody. Either one that runs this long is
// reported without any debug module.
const laneHoldReceipt = 500 * time.Millisecond

// reportHold is the one receipt of a job that ran laneHoldReceipt or longer,
// keyed or immediate: which request (schema, key, correlation id), how long it
// queued and ran, how many requests were queued behind it when it finished,
// and the slow calls it made (depwait), so a slow press or stalled read is
// explained by the log alone.
func (l *Lanes) reportHold(j laneJob, startedAt time.Time, waits *depwait.Recorder, watch *holdWatch) {
	held := time.Since(startedAt)
	if held < laneHoldReceipt {
		return
	}
	behind := 0
	if !j.immediate {
		l.mu.Lock()
		behind = l.waitingLocked(j.key)
		l.mu.Unlock()
	}
	// What the handler reported, else where it stood once the hold reached
	// laneHoldReceipt (the lock or channel it was blocked on, by function).
	blockedAt := watch.at()
	waitedOn := waits.Summary()
	if waitedOn == "" {
		waitedOn = blockedAt
	}
	if waitedOn == "" {
		waitedOn = "its own work; the handler reported no stage or call"
	}
	schema := j.schema
	if schema == "" {
		schema = "unrecorded"
	}
	effect := "every request queued under this key waited for this job"
	if j.immediate {
		effect = "this request ran on its own goroutine; no other request waited for it"
	}
	attrs := []any{seam.LogKeyModule, string(seam.ModuleBridge), "receipt", true, "lane", string(j.lane),
		"schema", schema, "key", keyLabel(j.key), "correlation_id", j.corr, "request_module", j.logModule(),
		"held_ms", held.Milliseconds(), "queue_ms", startedAt.Sub(j.enqueuedAt).Milliseconds(),
		"queued_behind", behind, "waited_on", waitedOn, "effect", effect}
	if blockedAt != "" && blockedAt != waitedOn {
		attrs = append(attrs, "blocked_at", blockedAt)
	}
	l.log.Info("bridge: lane held", attrs...)
}
