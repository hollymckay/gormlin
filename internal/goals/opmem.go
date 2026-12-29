package goals

import (
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// opMemory is the in-process half of goal state: which goal an operation was
// admitted under, why an operation was not attributed, and which inbox item
// carries a continuation. Operations and inbox items end with the process, so
// none of this is written to a file. Guarded by its own mu, held only for the map operation (opmem_access.go),
// never across a file read or write: reading or writing a goal's file never waits on it, and it never waits on a goal.
type opMemory struct {
	mu         sync.Mutex
	snapshots  map[seam.OpaqueID]seam.GoalExecutionSnapshot
	selections map[seam.OpaqueID]selectionRecord
	dagSources map[seam.OpaqueID]seam.DAGGoalSource
	// dagOrder is each Jobs source's put sequence (dagNext counts them): which worker was captured last is append order, not CapturedAt.
	dagOrder map[seam.OpaqueID]uint64
	dagNext  uint64
	bindings map[seam.OpaqueID]inboxBinding // by inbox item id
}

// selectionRecord is the result of selecting a goal for an operation when no
// goal snapshot was taken, with the reason.
type selectionRecord struct {
	PrincipalID     seam.OpaqueID
	StandingAgentID seam.OpaqueID
	ConversationID  seam.OpaqueID
	WorkRole        string
	ExplicitGoalID  seam.OpaqueID
	ExplicitGoalIDs []seam.OpaqueID
	Reason          string
}

type inboxBinding struct {
	GoalID       seam.OpaqueID
	DecisionID   seam.OpaqueID
	GoalRevision uint64
	Command      seam.OpaqueID
	InboxItemID  seam.OpaqueID
	CreatedAt    time.Time
}

func newOpMemory() *opMemory {
	return &opMemory{
		snapshots:  map[seam.OpaqueID]seam.GoalExecutionSnapshot{},
		selections: map[seam.OpaqueID]selectionRecord{},
		dagSources: map[seam.OpaqueID]seam.DAGGoalSource{},
		dagOrder:   map[seam.OpaqueID]uint64{},
		bindings:   map[seam.OpaqueID]inboxBinding{},
	}
}

// snapshotFor returns the stored snapshot with its activation receipt resolved
// from the goal file at the snapshot's accepted revision.
func (s *Store) snapshotFor(operation seam.OpaqueID) (seam.GoalExecutionSnapshot, bool, error) {
	snapshot, ok := s.ops.snapshot(operation)
	if !ok {
		return seam.GoalExecutionSnapshot{}, false, nil
	}
	g, err := s.loadForUpdate(snapshot.GoalID)
	if err != nil {
		return seam.GoalExecutionSnapshot{}, false, err
	}
	resolveSnapshotAuthority(g, &snapshot)
	return snapshot, true, nil
}

// resolveSnapshotAuthority reads, from the goal file, the activation receipt
// for the snapshot's revision and, for a goal an agent set itself, the create
// receipt's authority. A later operator resume does not remove that authority:
// the goal still runs at the tier it was created in, or narrower.
func resolveSnapshotAuthority(g *goal, snapshot *seam.GoalExecutionSnapshot) {
	snapshot.ActivationReceipt = activationReceipt(g, snapshot.GoalRevision)
	snapshot.AgentAuthority = nil
	for _, r := range g.body.Receipts {
		if r.Action == seam.GoalCreate && r.AgentAuthority != nil {
			authority := *r.AgentAuthority
			snapshot.AgentAuthority = &authority
			return
		}
	}
}

// activationReceipt finds the newest create or resume receipt at or before the
// revision that an operator (or a primary agent relaying a human message)
// issued, or the create a standing agent made through its checked goal tool
// (AgentAuthority set; the goal context then says the agent set it). Later
// pauses and resumes never rewrite an admitted operation.
func activationReceipt(g *goal, revision uint64) *seam.GoalReceipt {
	for i := len(g.body.Receipts) - 1; i >= 0; i-- {
		r := g.body.Receipts[i]
		if r.Revision > revision || r.State != seam.GoalActive || (r.Action != seam.GoalCreate && r.Action != seam.GoalResume) {
			continue
		}
		if r.Actor == seam.GoalActorOperator || (r.Actor == seam.GoalActorPrimaryAgent && (r.SourceHumanMessage != "" || r.AgentAuthority != nil)) {
			copy := r
			return &copy
		}
	}
	return nil
}
