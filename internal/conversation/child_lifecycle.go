package conversation

import (
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ChildJobKind is the jobs-home kind of a child agent's assignment.
const ChildJobKind = childJobKind

// JobDropped forgets an archived or deleted child assignment so the worker
// roster no longer lists it. Every in-process copy goes with it: the origin in
// the work registry and live control, and the child's results, publications,
// refusals and stop receipt. JobRestored brings back the assignment and its
// origin and all retained result/publication dispositions from its job file.
func (s *Store) JobDropped(id string, _ bool) error {
	notify, err := s.JobDroppedDeferred(id, false)
	if notify != nil {
		notify()
	}
	return err
}

// JobDroppedDeferred updates the child projection before returning its
// notifications, so job placement can release its lease before callbacks.
func (s *Store) JobDroppedDeferred(id string, _ bool) (func(), error) {
	st, err := s.children()
	if err != nil {
		childLog(s).Error("conversation.child.drop_failed", "module", "conversation", "job_id", id, "cause", err.Error())
		return nil, err
	}
	st.publishMu.Lock()
	defer st.publishMu.Unlock()
	origin := seam.OpaqueID(id)
	st.mu.Lock()
	changedParents := make(map[seam.OpaqueID]struct{})
	for _, r := range st.origins[origin].CaptureRefusals {
		changedParents[r.ParentConversationID] = struct{}{}
	}
	delete(st.origins, origin)
	delete(st.bootOrigins, origin)
	delete(st.recoveredOrigins, origin)
	st.dropChildResults(origin)
	kept := st.refusals[:0]
	for _, r := range st.refusals {
		if r.ChildWorkOriginID != origin {
			kept = append(kept, r)
		} else {
			changedParents[r.ParentConversationID] = struct{}{}
		}
	}
	st.refusals = kept
	refusalSeq := st.refusalSeq
	delete(st.stops, origin)
	st.mu.Unlock()
	forgetWorkOrigin(origin)
	childLog(s).Info("conversation.child.assignment_dropped", "module", "conversation", "job_id", id)
	return func() {
		for parent := range changedParents {
			notifyState(seam.StateTopicCaptureRefusals, string(parent), refusalSeq)
		}
	}, nil
}

// Caller holds st.mu. A recovered archive projection also goes away on
// restore; history is read from the newly active job, not the old projection.
func (st *childState) dropChildResults(origin seam.OpaqueID) {
	for rid, r := range st.results {
		if r.ChildWorkOriginID == origin {
			delete(st.results, rid)
			delete(st.earlier, rid)
			delete(st.published, rid)
			delete(st.quiet, rid)
			delete(st.progress, rid)
		}
	}
}

// JobRestored lists an unarchived child assignment in the roster again.
func (s *Store) JobRestored(job jobfiles.Job) error {
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return err
	}
	if err = checkPendingChildCaptureOrigin(root, seam.OpaqueID(job.ID)); err != nil {
		return err
	}
	st, err := s.children()
	if err != nil {
		return err
	}
	var rec childOriginRecord
	if err := json.Unmarshal(job.Body, &rec); err != nil || rec.Admission.WorkOriginID == "" {
		return fmt.Errorf("child assignment %s is unreadable: %v", job.ID, err)
	}
	if string(rec.Admission.WorkOriginID) != job.ID {
		return fmt.Errorf("child assignment %s has a different origin identity", job.ID)
	}
	if err = checkPendingChildCaptureOrigin(root, rec.Admission.WorkOriginID); err != nil {
		return err
	}
	st.publishMu.Lock()
	defer st.publishMu.Unlock()
	st.mu.Lock()
	rec.collapseResultRows()
	if !childRecoveryPending(job, rec) {
		if _, recovered := st.recoveredOrigins[rec.Admission.WorkOriginID]; recovered {
			st.dropChildResults(rec.Admission.WorkOriginID)
		}
		delete(st.recoveredOrigins, rec.Admission.WorkOriginID)
		st.mu.Unlock()
		childLog(s).Info("conversation.child.assignment_restored", "module", "conversation", "job_id", job.ID, "historical", true)
		return nil
	}
	st.adoptChildRecords(&rec, true)
	st.adoptQuietRecords(&rec)
	delete(st.recoveredOrigins, rec.Admission.WorkOriginID)
	registerChildWorkOrigin(rec)
	st.origins[rec.Admission.WorkOriginID] = rec
	st.indexGoalChildAdmission(rec.Admission)
	st.mu.Unlock()
	recordChildWorkOrigin(rec.Admission)
	childLog(s).Info("conversation.child.assignment_restored", "module", "conversation", "job_id", job.ID)
	return nil
}
