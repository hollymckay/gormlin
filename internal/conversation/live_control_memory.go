package conversation

import (
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// liveRecord is one live-control command in process. Controls steer or stop a
// running turn; they have no meaning after the process exits.
type liveRecord struct {
	cmd         seam.LiveControlCommand
	principal   seam.OpaqueID
	transitions []liveTransition
}

// liveTransition is a diagnostic trail of one command's state changes.
type liveTransition struct {
	From, To, Kind string
	At             time.Time
}

func (r *liveRecord) addTransition(command seam.LiveControlCommand, from, to, kind string, _ *seam.LiveControlResult) {
	r.transitions = append(r.transitions, liveTransition{From: from, To: to, Kind: kind, At: time.Now().UTC()})
}

// Accepted-operation facts a live control must be qualified against. The
// dispatch owner records them when it accepts an operation and drops them when
// the operation ends; nothing here outlives the process.
// The acceptance itself lives in the dispatch-intent book and the attempt
// attribution in the usage store; only started tool calls are kept here.
type operationFacts struct {
	tools map[string]bool
}

type workOriginFacts struct {
	producerKind, originKind, operationID string
	producer                              seam.WorkProducerIdentity
}

var (
	factsMu          sync.Mutex
	opFacts          = map[seam.OpaqueID]*operationFacts{}
	workOriginsKnown = map[seam.OpaqueID]workOriginFacts{}
)

func factsFor(operation seam.OpaqueID) *operationFacts {
	f := opFacts[operation]
	if f == nil {
		f = &operationFacts{tools: map[string]bool{}}
		opFacts[operation] = f
	}
	return f
}

// RecordToolStarted notes that an operation durably started a tool call.
func RecordToolStarted(operation seam.OpaqueID, toolCallID string) {
	factsMu.Lock()
	defer factsMu.Unlock()
	factsFor(operation).tools[toolCallID] = true
}

// RecordWorkOrigin notes the producer authority of an accepted work origin.
func RecordWorkOrigin(originID seam.OpaqueID, producerKind, kind, operationID string, producer seam.WorkProducerIdentity) {
	factsMu.Lock()
	defer factsMu.Unlock()
	workOriginsKnown[originID] = workOriginFacts{producerKind: producerKind, originKind: kind, operationID: operationID, producer: producer}
}

// ForgetOperation drops an ended operation's live-control facts.
func ForgetOperation(operation seam.OpaqueID) {
	factsMu.Lock()
	defer factsMu.Unlock()
	delete(opFacts, operation)
}

// forgetWorkOrigin drops an origin from the work registry and from live
// control, so an archived or deleted child is no longer a known producer.
func forgetWorkOrigin(originID seam.OpaqueID) {
	work.mu.Lock()
	delete(work.origins, originID)
	work.mu.Unlock()
	factsMu.Lock()
	delete(workOriginsKnown, originID)
	factsMu.Unlock()
}
