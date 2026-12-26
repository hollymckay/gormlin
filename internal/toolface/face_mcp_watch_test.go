package toolface

import (
	"sync/atomic"
	"testing"
	"time"
)

// testWatchInterval is the retry delay these tests give the watch after a
// failed read (production doubles from roleRetryFirst), and the step quietFor
// samples at.
const testWatchInterval = 20 * time.Millisecond

// quietWindow is how long a test watches for reads that must not happen, and
// promptBound how soon a role write must reach a listening client.
const (
	quietWindow = 300 * time.Millisecond
	promptBound = time.Second
)

// quietFor watches the counters for d and fails at the first read. It observes
// an absence, so it has to wait; each test pairs it with a positive control
// showing a read appears at once when a client connects or the role is written.
func quietFor(t *testing.T, d time.Duration, what string, counters ...*atomic.Int64) {
	t.Helper()
	start := make([]int64, len(counters))
	for i, counter := range counters {
		start[i] = counter.Load()
	}
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(testWatchInterval / 4) {
		for i, counter := range counters {
			if got := counter.Load(); got != start[i] {
				t.Fatalf("%s: a counter moved from %d to %d", what, start[i], got)
			}
		}
	}
}
