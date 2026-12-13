package conversation

import (
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// workRegistry is the in-process state of work items: origins, execution
// enrollments and plans, admission decisions, invocations, operator stops and
// working turns (frames are in frame_store.go). It lives only as long as the process
// (work items are not a durable home). It is global because the
// readers other files use are free functions without a Store.
type workRegistry struct {
	mu               sync.Mutex
	origins          map[seam.OpaqueID]workOriginEntry
	enrollments      map[seam.OpaqueID]workEnrollEntry
	enrollOrder      []seam.OpaqueID
	abandoned        map[seam.OpaqueID]seam.WorkExecutionAbandoned // enrollments the executor stopped retrying
	plans            map[seam.OpaqueID][]seam.WorkDispatchCommand
	planCommands     map[seam.OpaqueID]seam.OpaqueID // plan command id -> origin
	decisions        map[workDecisionKey]seam.WorkAdmissionDecision
	pendingDecisions map[seam.OpaqueID]*pendingWorkDecision
	decided          map[seam.OpaqueID]seam.OpaqueID // decided command id -> origin
	invocations      map[seam.OpaqueID][]workInvocationStored
	stops            map[seam.OpaqueID]workStopEntry
	turns            map[seam.OpaqueID][]storedWorkingTurn
	publications     map[seam.OpaqueID]seam.JobResultPublication
}

type workOriginEntry struct {
	revision int64
	origin   dispatchOrigin
	producer seam.WorkProducerIdentity
}

type workEnrollEntry struct {
	enrollment seam.WorkExecutionEnrollment
}

type workStopEntry struct {
	receipt seam.WorkOperatorStopReceipt
	// journalMark is the stopped operation's conversation journal sequence when the stop was recorded
	// (child_result_stop.go): a result frame at or below it came before the stop.
	journalMark int64
}

type workDecisionKey struct{ origin, command seam.OpaqueID }

type workFrameKey struct {
	operation seam.OpaqueID
	event     string
}

type storedWorkingTurn struct {
	turn        seam.WorkingTurn
	frameCutoff int64
}

var work = newWorkRegistry()

// workAdmitMu serializes work admission steps (dispatch, decision, enrollment,
// plan, operator stop) that read and then write the registry, standing in for
// the single writer they used to share.
var workAdmitMu sync.Mutex

func newWorkRegistry() *workRegistry {
	return &workRegistry{
		origins:          map[seam.OpaqueID]workOriginEntry{},
		enrollments:      map[seam.OpaqueID]workEnrollEntry{},
		abandoned:        map[seam.OpaqueID]seam.WorkExecutionAbandoned{},
		plans:            map[seam.OpaqueID][]seam.WorkDispatchCommand{},
		planCommands:     map[seam.OpaqueID]seam.OpaqueID{},
		decisions:        map[workDecisionKey]seam.WorkAdmissionDecision{},
		pendingDecisions: map[seam.OpaqueID]*pendingWorkDecision{},
		decided:          map[seam.OpaqueID]seam.OpaqueID{},
		invocations:      map[seam.OpaqueID][]workInvocationStored{},
		stops:            map[seam.OpaqueID]workStopEntry{},
		turns:            map[seam.OpaqueID][]storedWorkingTurn{},
		publications:     map[seam.OpaqueID]seam.JobResultPublication{},
	}
}

// workOriginRevision returns the producer revision an origin was admitted at.
func workOriginRevision(id seam.OpaqueID) (int64, bool) {
	work.mu.Lock()
	defer work.mu.Unlock()
	entry, ok := work.origins[id]
	return entry.revision, ok
}

// latestInvocationLocked returns the last recorded invocation of an origin.
// The caller holds work.mu.
func (r *workRegistry) latestInvocationLocked(origin seam.OpaqueID) (workInvocationStored, bool) {
	list := r.invocations[origin]
	if len(list) == 0 {
		return workInvocationStored{}, false
	}
	return list[len(list)-1], true
}
