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
//
// A stored state is frozen: put stores a fresh deep copy, replay builds one
// fresh state per logged line, and every writer loads a get copy, mutates it
// and puts it back. Readers therefore share the stored pointers instead of
// deep-copying whole histories per read; a reader that keeps or modifies a
// state, its view or anything the view points at takes the detached copy that
// matching returns.
type book struct {
	mu          sync.RWMutex
	attempts    map[seam.OpaqueID]*attemptState
	byOperation map[seam.OpaqueID][]seam.OpaqueID
	latestRoute map[ProviderRouteAttemptCoordinate]ProviderRouteAttempt
}

func newBook() *book {
	return &book{
		attempts:    make(map[seam.OpaqueID]*attemptState),
		byOperation: make(map[seam.OpaqueID][]seam.OpaqueID),
		latestRoute: make(map[ProviderRouteAttemptCoordinate]ProviderRouteAttempt),
	}
}

func (b *book) get(id seam.OpaqueID) (attemptState, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	st, ok := b.attempts[id]
	if !ok {
		return attemptState{}, false
	}
	return cloneAttemptState(*st), true
}

// identity returns the attempt's operation and trace ids without the deep
// copy get makes; both are fixed at admission.
func (b *book) identity(id seam.OpaqueID) (operation, trace seam.OpaqueID, ok bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	st, ok := b.attempts[id]
	if !ok {
		return "", "", false
	}
	return st.view.Attribution.OperationID, st.view.Attribution.TraceID, true
}

func (b *book) indexOperation(operation, id seam.OpaqueID) {
	b.byOperation[operation] = append(b.byOperation[operation], id)
}

func (b *book) put(st attemptState) {
	// Clone before the lock: the stored state must never alias the caller's
	// copy, and updates replace the pointer rather than mutate it.
	frozen := cloneAttemptState(st)
	b.mu.Lock()
	a := &frozen.view.Attribution
	// Operation identity is fixed at admission. Updates replace only the state.
	if _, exists := b.attempts[a.AttemptID]; !exists {
		b.indexOperation(a.OperationID, a.AttemptID)
	}
	b.attempts[a.AttemptID] = &frozen
	b.indexRoute(&frozen.view)
	b.mu.Unlock()
}

// matching returns deep detached copies for which the read-only predicate is
// true, newest admission first (ties by attempt id, descending). A caller that
// keeps a state or modifies it, including anything its view points at, uses
// this instead of matchingShared.
func (b *book) matching(keep func(*attemptState) bool) []*attemptState {
	shared := b.matchingShared(keep)
	out := make([]*attemptState, len(shared))
	for i, st := range shared {
		detached := cloneAttemptState(*st)
		out[i] = &detached
	}
	return out
}

// matchingShared selects the same states as matching without detaching them,
// newest admission first (ties by attempt id, descending). A summary read
// needs every attempt in its window and the account's whole history, and
// deep-cloning all of that per read is what the 2026-11-29 cpu-high profile
// showed at 37% of idle CPU.
//
// The predicate and the caller receive the frozen stored pointers, so the
// states are gathered under the read lock and only the pointer slice is sorted
// after it is released. Sharing is safe because a stored state is frozen (see
// book); the returned pointers, their views and everything the views point at
// must be treated as read-only, and a caller that keeps or modifies them uses
// matching instead.
func (b *book) matchingShared(keep func(*attemptState) bool) []*attemptState {
	b.mu.RLock()
	out := make([]*attemptState, 0)
	for _, st := range b.attempts {
		if keep(st) {
			out = append(out, st)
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

// scan visits every frozen stored state that passes the read-only predicate
// without collecting or copying the matching states, for a read whose answer is
// a fold over the history rather than a list of it. The visit runs under the
// book's read lock and must be quick and self-contained: it must not call back
// into the book (no get, put, matching or scan) and must not modify a state, its
// view, or anything the view points at.
func (b *book) scan(keep func(*attemptState) bool, visit func(*attemptState)) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, st := range b.attempts {
		if keep(st) {
			visit(st)
		}
	}
}

// views copies each state's view value in order, exactly as before: the copy is
// shallow, so the views share what they point at, which stays frozen for the
// read.
func views(states []*attemptState) []seam.UsageAttemptView {
	out := make([]seam.UsageAttemptView, len(states))
	for i := range states {
		out[i] = states[i].view
	}
	return out
}

// replay fills a private book before NewStore shares it with readers.
func (b *book) replay(log *usagelog.Log) (lines int, coverage usagelog.ReplayCoverage) {
	share := newReplayShare()
	coverage = log.ReplayWithCoverage(func(line usagelog.Line) {
		if line.Kind != usagelog.KindRequest || line.Request == nil {
			return
		}
		share.request(line.Request)
		// Each line gets its own state, and the shared value is settled before
		// the book takes its address.
		state := stateFromLine(line)
		share.state(&state)
		b.attempts[line.Attempt] = &state
		lines++
	})
	// Index the final state per ID, not intermediate records during replay.
	for id, st := range b.attempts {
		b.indexOperation(st.view.Attribution.OperationID, id)
		b.indexRoute(&st.view)
	}
	return lines, coverage
}
