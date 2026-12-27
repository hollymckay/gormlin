package usage

import (
	"sort"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

// attemptState is everything the process knows about one provider request.
// A request that reached the provider is appended to the usage log when it
// finishes; until then, and for requests that never left (held, refused), it
// is in-process state that ends with the process.
type attemptState struct {
	view seam.UsageAttemptView
	// baseline and cumulative are a native thread's lifetime counters before
	// this request and as of its latest observation.
	baseline, cumulative *seam.UsageCounters
	// reserved: the request holds a request-count slot until it reaches the
	// provider or is released as never sent.
	reserved     bool
	effectMarked bool
	released     bool
}

// book is the in-memory set of attempts, readable by many and written one
// operation at a time (Store.opMu).
type book struct {
	mu          sync.RWMutex
	attempts    map[seam.OpaqueID]attemptState
	byOperation map[seam.OpaqueID][]seam.OpaqueID
	latestRoute map[ProviderRouteAttemptCoordinate]ProviderRouteAttempt
}

func newBook() *book {
	return &book{
		attempts:    make(map[seam.OpaqueID]attemptState),
		byOperation: make(map[seam.OpaqueID][]seam.OpaqueID),
		latestRoute: make(map[ProviderRouteAttemptCoordinate]ProviderRouteAttempt),
	}
}

func (b *book) get(id seam.OpaqueID) (attemptState, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	st, ok := b.attempts[id]
	return cloneAttemptState(st), ok
}

// identity returns the attempt's operation and trace ids without the deep
// copy get makes; both are fixed at admission.
func (b *book) identity(id seam.OpaqueID) (operation, trace seam.OpaqueID, ok bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	st, ok := b.attempts[id]
	return st.view.Attribution.OperationID, st.view.Attribution.TraceID, ok
}

func (b *book) indexOperation(operation, id seam.OpaqueID) {
	b.byOperation[operation] = append(b.byOperation[operation], id)
}

func (b *book) put(st attemptState) {
	b.mu.Lock()
	a := &st.view.Attribution
	// Operation identity is fixed at admission. Updates replace only the state.
	if _, exists := b.attempts[a.AttemptID]; !exists {
		b.indexOperation(a.OperationID, a.AttemptID)
	}
	b.attempts[a.AttemptID] = cloneAttemptState(st)
	b.indexRoute(&st.view)
	b.mu.Unlock()
}

// matching returns detached copies for which the read-only predicate is true,
// newest admission first (ties by attempt id, descending). The predicate must
// not retain pointers: only matching results leave this book read.
func (b *book) matching(keep func(*attemptState) bool) []attemptState {
	return b.collect(keep, cloneAttemptState)
}

// matchingShared selects the same states as matching without detaching them.
// A summary read needs every attempt in its window and the account's whole
// history, and deep-cloning all of that per read is what the 2026-11-29
// cpu-high profile showed at 37% of idle CPU. Sharing is safe because a stored
// state is frozen: put stores its own deep copy, and every writer mutates a
// get/load copy and puts it back. The returned states, their views and
// everything the views point at must be treated as read-only; a caller that
// keeps or modifies them uses matching instead.
func (b *book) matchingShared(keep func(*attemptState) bool) []attemptState {
	return b.collect(keep, func(st attemptState) attemptState { return st })
}

func (b *book) collect(keep func(*attemptState) bool, detach func(attemptState) attemptState) []attemptState {
	b.mu.RLock()
	out := make([]attemptState, 0)
	// One copy outside the loop: the predicate takes its address, so a
	// per-iteration copy would allocate a whole state per visited attempt.
	var st attemptState
	for _, stored := range b.attempts {
		st = stored
		if keep(&st) {
			out = append(out, detach(st))
		}
	}
	b.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		a, c := out[i].view.Attribution, out[j].view.Attribution
		if !a.AdmittedAt.Equal(c.AdmittedAt) {
			return a.AdmittedAt.After(c.AdmittedAt)
		}
		return a.AttemptID > c.AttemptID
	})
	return out
}

// scan visits every stored state that passes the read-only predicate without
// collecting or copying the matching states, for a read whose answer is a fold
// over the history rather than a list of it. The visit runs under the book's
// read lock and must be quick and self-contained: it must not call back into
// the book (no get, put, matching or scan) and must not modify a state, its
// view, or anything the view points at.
func (b *book) scan(keep func(*attemptState) bool, visit func(*attemptState)) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var st attemptState
	for _, stored := range b.attempts {
		st = stored
		if keep(&st) {
			visit(&st)
		}
	}
}

func views(states []attemptState) []seam.UsageAttemptView {
	out := make([]seam.UsageAttemptView, len(states))
	for i := range states {
		out[i] = states[i].view
	}
	return out
}

// replay fills a private book before NewStore shares it with readers.
func (b *book) replay(log *usagelog.Log) (lines int, coverage usagelog.ReplayCoverage) {
	share := newReplayShare()
	gaps := 0
	coverage = log.ReplayWithCoverage(func(line usagelog.Line) {
		if line.Kind == usagelog.KindObservation {
			late := line.Late
			st, ok := b.attempts[late.Attempt]
			if !ok || st.view.Attribution.OperationID != late.Operation || validateLateObservation(st.view, late.Observation) != nil {
				gaps++
				return
			}
			applyLate(&st.view, late)
			b.attempts[late.Attempt] = st
			return
		}
		if line.Kind != usagelog.KindRequest || line.Request == nil {
			return
		}
		share.request(line.Request)
		state := stateFromLine(line)
		share.state(&state)
		b.attempts[line.Attempt] = state
		lines++
	})
	if gaps > 0 {
		coverage.UnreadableLines += gaps
		coverage.Complete = false
	}
	// Index the final state per ID, not intermediate records during replay.
	for id, st := range b.attempts {
		b.indexOperation(st.view.Attribution.OperationID, id)
		b.indexRoute(&st.view)
	}
	return lines, coverage
}
