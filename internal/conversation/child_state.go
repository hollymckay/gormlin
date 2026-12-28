package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// childJobKind is the jobfiles kind of a child's assignment. The envelope's
// Body is a childOriginRecord; everything else about a child lives in this
// process.
const childJobKind = "child"

// childOriginRecord is one admitted child: its admission and the command that
// asked for it (kept in canonical form so the hidden endpoint survives).
type childOriginRecord struct {
	Admission  seam.ChildAdmission   `json:"admission"`
	Command    canonicalChildCommand `json:"command"`
	loadedRoot string                // process-local scope for checked global lookups
	// Delivery is the parent result selection the work executor enrolled the
	// child with; a child that ends with the host is delivered with it.
	Delivery *seam.WorkExecutionEnroll `json:"delivery,omitempty"`
	// Results and Publications are the child's captured results and their
	// parent publications, kept in the job file; children() refills the
	// in-process books from them.
	Results      []seam.ChildResultObservation `json:"results,omitempty"`
	Publications []seam.ChildResultPublication `json:"publications,omitempty"`
	// Quiet are the results recorded without waking the parent.
	Quiet               []childQuietResult         `json:"quiet,omitempty"`
	PublicationProgress []childPublicationProgress `json:"publication_progress,omitempty"`
	// CaptureRefusals are the child's durable source-qualification failures.
	CaptureRefusals []seam.ChildResultCaptureRefusal `json:"capture_refusals,omitempty"`
	// RestartSettled is written once, by the first start after the process
	// that ran the child ended (child_start_settle.go).
	RestartSettled *childRestartSettlement `json:"restart_settled,omitempty"`
	// InputKept is set when Command.Input was replaced by a stub because the
	// brief is kept in the child's transcript (child_command_match.go).
	InputKept *childInputKept `json:"input_kept,omitempty"`
}

// childState is a Store's in-process child bookkeeping. The assignment, its
// captured results and their publications are written to jobs/<origin>.json
// and rebuilt from it at boot. Refusal facts are stored on their child jobs;
// the in-memory list is a live notification projection. Stops end with the process.
type childState struct {
	root        string // immutable canonical profile scope
	authorityID string // immutable Jobs owner generation for this projection
	mu          sync.Mutex
	publishMu   sync.Mutex
	progress    map[seam.OpaqueID]childPublicationProgress
	loaded      bool
	// loadMu serializes the full load of the assignment jobs (loadChildren) without
	// holding mu, which package-level lookups take: they never wait for a load.
	loadMu              sync.Mutex
	lightMu             sync.Mutex
	lightLoaded         bool
	goalChildAdmissions map[seam.OpaqueID]map[seam.OpaqueID]seam.ChildAdmission
	// light holds the admitted children read before the full load (child_light.go):
	// the assignment and the command only, no results. Guarded by mu; dropped when
	// the full load finishes.
	light       map[seam.OpaqueID]childOriginRecord
	bootOrigins map[seam.OpaqueID]struct{}
	origins     map[seam.OpaqueID]childOriginRecord
	// recoveredOrigins are archived jobs projected for exact recovery reads only.
	// They are not active roster entries or candidates for new delivery.
	recoveredOrigins map[seam.OpaqueID]childOriginRecord
	results          map[seam.OpaqueID]seam.ChildResultObservation
	runs             map[seam.OpaqueID]*jobfiles.JobSnapshot // per-result job-file snapshot backing a projection; guarded by mu (child_state_load.go)
	earlier          map[seam.OpaqueID]struct{}              // results of an earlier process: never delivered by this one
	resultSeq        int64
	resultSeqInitMu  sync.Mutex
	resultSeqReady   bool
	published        map[seam.OpaqueID]seam.ChildResultPublication
	quiet            map[seam.OpaqueID]childQuietResult
	refusals         []seam.ChildResultCaptureRefusal
	// refusalSeq is a process-lifetime high-water mark. Removing archived or
	// deleted children must never reuse a sequence already given to a reader.
	refusalSeq int64
	stops      map[seam.OpaqueID]seam.ChildStopReceipt
}

var childStates = struct {
	mu      sync.Mutex
	byStore map[*Store]*childState
	byRoot  map[string]*childState
}{byStore: map[*Store]*childState{}, byRoot: map[string]*childState{}}

func childLog(s *Store) *slog.Logger {
	if s != nil && s.log != nil {
		return s.log
	}
	return slog.Default()
}

// children returns the store's child state, reading its assignment jobs on
// first use (loadChildren). A job file that cannot be read is an error at the
// point of cause.
func (s *Store) children() (*childState, error) {
	st, err := s.childStateEntry()
	if err != nil {
		return nil, err
	}
	return s.loadChildren(st)
}

// childStateEntry returns the store's child state, creating it empty, without
// loading anything.
func (s *Store) childStateEntry() (*childState, error) {
	if s == nil || s.homes == nil || s.homes.Jobs == nil {
		return nil, admissionProtocol("child_state_unavailable", "The child assignment store is not available.")
	}
	authorityID := s.homes.Jobs.AuthorityID()
	if authorityID == "" {
		return nil, admissionProtocol("child_state_authority_unavailable", "The child assignment authority is not available.")
	}
	childStates.mu.Lock()
	st := childStates.byStore[s]
	if st != nil && st.authorityID != authorityID {
		childStates.mu.Unlock()
		return nil, journalError(seam.CodeRouteUnavailable, "child_state_authority_changed", "The child assignment store was reopened under this one; retry.")
	}
	childStates.mu.Unlock()
	if st == nil {
		root, err := s.childCapturePendingRoot()
		if err != nil {
			return nil, err
		}
		childStates.mu.Lock()
		st = childStates.byStore[s]
		if st != nil && st.authorityID != authorityID {
			childStates.mu.Unlock()
			return nil, journalError(seam.CodeRouteUnavailable, "child_state_authority_changed", "The child assignment store was reopened under this one; retry.")
		}
		if st == nil {
			st = childStates.byRoot[root]
			if st != nil && st.authorityID != authorityID {
				childStates.mu.Unlock()
				return nil, journalError(seam.CodeRouteUnavailable, "child_state_authority_changed", "The child assignment store was reopened under this one; retry.")
			}
			if st == nil {
				st = &childState{root: root, authorityID: authorityID, origins: map[seam.OpaqueID]childOriginRecord{}, recoveredOrigins: map[seam.OpaqueID]childOriginRecord{}, results: map[seam.OpaqueID]seam.ChildResultObservation{}, earlier: map[seam.OpaqueID]struct{}{},
					published: map[seam.OpaqueID]seam.ChildResultPublication{}, progress: map[seam.OpaqueID]childPublicationProgress{}, quiet: map[seam.OpaqueID]childQuietResult{},
					bootOrigins: map[seam.OpaqueID]struct{}{}, stops: map[seam.OpaqueID]seam.ChildStopReceipt{}}
				childStates.byRoot[root] = st
			}
			childStates.byStore[s] = st
		}
		childStates.mu.Unlock()
	}
	return st, nil
}

// LoadChildOrigins reads every child assignment job in full (loadChildren). Boot
// calls it after the first window is published, off the path to the chat; any
// reader of the child books that comes first loads them itself.
func (s *Store) LoadChildOrigins() error {
	_, err := s.children()
	return err
}

// childOrigin returns the admitted child with this origin id.
func (s *Store) childOrigin(id seam.OpaqueID) (childOriginRecord, bool, error) {
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return childOriginRecord{}, false, err
	}
	if err = checkPendingChildCaptureOrigin(root, id); err != nil {
		return childOriginRecord{}, false, err
	}
	st, err := s.children()
	if err != nil {
		return childOriginRecord{}, false, err
	}
	st.mu.Lock()
	rec, ok := st.origins[id]
	st.mu.Unlock()
	if err = checkPendingChildCaptureOrigin(root, id); err != nil {
		return childOriginRecord{}, false, err
	}
	return rec, ok, nil
}

// childOriginByOperation finds a child by its admission operation id.
func (s *Store) childOriginByOperation(op seam.OpaqueID) (childOriginRecord, bool, error) {
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return childOriginRecord{}, false, err
	}
	st, err := s.children()
	if err != nil {
		return childOriginRecord{}, false, err
	}
	st.mu.Lock()
	var found childOriginRecord
	var ok bool
	for _, rec := range st.origins {
		if rec.Admission.OperationID == op {
			found, ok = rec, true
			break
		}
	}
	st.mu.Unlock()
	if ok {
		if err = checkPendingChildCaptureOrigin(root, found.Admission.WorkOriginID); err != nil {
			return childOriginRecord{}, false, err
		}
	}
	return found, ok, nil
}

// childOriginList returns the admitted children ordered by creation.
func (s *Store) childOriginList() ([]childOriginRecord, error) {
	st, err := s.children()
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return sortedChildOrigins(st), nil
}

// saveChildOrigin records an admitted child in the process and writes its
// assignment job.
func (s *Store) saveChildOrigin(rec childOriginRecord) error {
	return s.saveChildOriginContext(context.Background(), rec)
}

func (s *Store) saveChildOriginContext(ctx context.Context, rec childOriginRecord) error {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	var notify func()
	defer func() {
		if notify != nil {
			finishAfterStateNotifications(ctx, notify)
		}
	}()
	st, err := s.children()
	if err != nil {
		return err
	}
	body, err := json.Marshal(rec)
	if err != nil {
		return admissionProtocol("child_job_encoding", "The child assignment could not be encoded.")
	}
	adm := rec.Admission
	job := jobfiles.Job{ID: string(adm.WorkOriginID), Kind: childJobKind, Title: rec.Command.Title, State: jobfiles.StateRunning,
		Owner:     jobfiles.Owner{ConversationID: string(adm.Source.ConversationID), StandingAgentID: string(adm.Child.StandingAgentID)},
		CreatedAt: adm.CreatedAt, Body: body}
	created, err := s.homes.Jobs.WriteIfAbsentDeferred(job, &notify)
	if err != nil {
		return fmt.Errorf("conversation: writing child assignment job %s: %w", job.ID, err)
	}
	if !created {
		return admissionConflict("child_assignment_exists", "The child assignment already exists; its saved facts were preserved.")
	}
	registerChildWorkOrigin(rec)
	st.mu.Lock()
	st.origins[adm.WorkOriginID] = rec
	st.indexGoalChildAdmission(adm)
	st.mu.Unlock()
	recordChildWorkOrigin(adm)
	return nil
}

// recordChildWorkOrigin gives live controls the producer authority of an
// admitted child (DAG workers are children of a dag.run producer).
func recordChildWorkOrigin(adm seam.ChildAdmission) {
	RecordWorkOrigin(adm.WorkOriginID, string(adm.Producer.Kind), "child", string(adm.OperationID), adm.Producer)
}
