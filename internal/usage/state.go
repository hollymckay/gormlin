package usage

import (
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/seam"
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

// The writer swaps immutable pointers. The lock protects only selection:
// open requests and unlogged outcomes live here, finalized requests are
// offsets into append-only month files. A read owns its decoded views.
type book struct {
	mu           sync.RWMutex
	today        dayRequests
	readings     map[*entry]*seam.Allowance
	files        *filestore.Store
	log          *slog.Logger
	attempts     map[seam.OpaqueID]*attemptState
	closed       map[seam.OpaqueID]*entry
	byOperation  map[seam.OpaqueID][]seam.OpaqueID
	latestRoute  map[ProviderRouteAttemptCoordinate]ProviderRouteAttempt
	days         map[dayLane]*dayCount
	destinations map[rateKey]*entry
	samples      map[rateKey][]sample
	allowances   map[seam.OpaqueID]*entry
	labels       map[seam.OpaqueID]*entry
}

func newBook() *book {
	return &book{
		today: localDay(), readings: map[*entry]*seam.Allowance{},
		attempts:     map[seam.OpaqueID]*attemptState{},
		closed:       map[seam.OpaqueID]*entry{},
		byOperation:  map[seam.OpaqueID][]seam.OpaqueID{},
		latestRoute:  map[ProviderRouteAttemptCoordinate]ProviderRouteAttempt{},
		days:         map[dayLane]*dayCount{},
		destinations: map[rateKey]*entry{},
		samples:      map[rateKey][]sample{},
		allowances:   map[seam.OpaqueID]*entry{},
		labels:       map[seam.OpaqueID]*entry{},
	}
}

func (b *book) get(id seam.OpaqueID) (attemptState, bool) {
	st, ok, err := b.lookup(id)
	if err != nil {
		b.log.Error("usage: reading request", "attempt_id", id, "cause", err)
	}
	return st, ok
}

func (b *book) identity(id seam.OpaqueID) (operation, trace seam.OpaqueID, ok bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if e := b.closed[id]; e != nil {
		if e.local != nil {
			return e.Operation, e.local.Trace, true
		}
		return e.Operation, "", true
	}
	st := b.attempts[id]
	if st == nil {
		return "", "", false
	}
	return st.view.Attribution.OperationID, st.view.Attribution.TraceID, true
}

func (b *book) indexOperation(operation, id seam.OpaqueID) {
	b.byOperation[operation] = append(b.byOperation[operation], id)
}

func (b *book) put(st attemptState) {
	frozen := cloneAttemptState(st)
	b.mu.Lock()
	defer b.mu.Unlock()
	a := &frozen.view.Attribution
	if e := b.closed[a.AttemptID]; e != nil {
		// Late native evidence changes the context reading, never a budget or
		// request count. The line stays closed and the new pointer pins this read.
		updated := *e
		updated.late = lateFieldsFor(frozen.view)
		updated.HasInput = completedInputObservation(frozen.view.LastObservation)
		updated.AllowanceAt = nil
		if o := frozen.view.LastObservation; o != nil && o.Allowance != nil {
			at := o.ObservedAt
			updated.AllowanceAt = &at
		}
		delete(b.today.rows, e)
		b.closed[e.ID] = &updated
		b.remember(&updated, &frozen)
		b.refreshAllowance(updated.lane.Binding.AccountID)
		return
	}
	if _, exists := b.attempts[a.AttemptID]; !exists {
		b.indexOperation(a.OperationID, a.AttemptID)
	}
	b.attempts[a.AttemptID] = &frozen
	b.indexRoute(&frozen.view)
}

func views(states []*attemptState) []seam.UsageAttemptView {
	out := make([]seam.UsageAttemptView, len(states))
	for i := range states {
		out[i] = states[i].view
	}
	return out
}
