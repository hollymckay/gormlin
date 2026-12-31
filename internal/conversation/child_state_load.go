package conversation

import (
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// loadChildren reads only assignments with recovery work and rebuilds the books
// from them (results, publications, quiet records, work origins). It returns
// when the state is complete; a caller that arrives during the load waits on
// loadMu, so no reader sees half of it. mu is held only while one child is
// adopted, never across the jobs read or a decode, because package-level
// lookups take mu and must not wait for the load.
func (s *Store) loadChildren(st *childState) (*childState, error) {
	if st.fullyLoaded() {
		return st, nil
	}
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return nil, err
	}
	st.loadMu.Lock()
	defer st.loadMu.Unlock()
	if st.fullyLoaded() {
		return st, nil
	}
	started := time.Now()
	if err = checkPendingChildCapturesForHome(root); err != nil {
		return nil, err
	}
	envelopes, err := s.homes.Jobs.ListRecoveryEnvelopes(childJobKind)
	if err != nil {
		return nil, fmt.Errorf("conversation: reading child assignment jobs: %w", err)
	}
	listed := time.Since(started)
	// Do not publish a partial work registry if a later job is unreadable.
	// Keep headers only while validating the remaining candidates.
	pending := make([]childOriginRecord, 0, len(envelopes))
	nResults, nPublications, nQuiet, nUnread := 0, 0, 0, 0
	for _, envelope := range envelopes {
		job, err := s.homes.Jobs.Read(envelope.ID)
		if err != nil {
			return nil, fmt.Errorf("conversation: read child recovery job %s: %w", envelope.ID, err)
		}
		rec, err := decodeChildAssignment(job)
		if err != nil {
			return nil, err
		}
		dropped := rec.collapseResultRows()
		if !childRecoveryPending(job, rec) {
			childLog(s).Debug("conversation.child.recovery_skipped", "module", "conversation", "job_id", job.ID, "state", job.State, "cause", "assignment already settled")
			continue
		}
		if dropped > 0 {
			childLog(s).Info("conversation.child.result_rows_collapsed", "module", "conversation", "job_id", job.ID, "rows_dropped", dropped,
				"effect", "a result written twice is read as its last row with any closeout marker; the next write of this job stores one row per result")
		}
		rec.Command.Input = seam.Content{}
		for i, obs := range rec.Results {
			rec.Results[i] = resultHeader(obs)
		}
		for i, p := range rec.PublicationProgress {
			rec.PublicationProgress[i] = p.header()
		}
		pending = append(pending, rec)
	}
	if err = checkPendingChildCapturesForHome(root); err != nil {
		return nil, err
	}
	for _, rec := range pending {
		st.mu.Lock()
		results, publications, unread := st.adoptChildRecords(&rec, true)
		if unread > 0 {
			childLog(s).Debug("conversation.child.progress_unread", "module", "conversation", "job_id", rec.Admission.WorkOriginID, "records", unread,
				"effect", "the child loads with its results; these publication records do not match them and are not used")
		}
		nResults, nPublications, nUnread = nResults+results, nPublications+publications, nUnread+unread
		nQuiet += st.adoptQuietRecords(&rec)
		registerChildWorkOrigin(rec)
		st.origins[rec.Admission.WorkOriginID] = rec
		st.indexGoalChildAdmission(rec.Admission)
		st.bootOrigins[rec.Admission.WorkOriginID] = struct{}{}
		recordChildWorkOrigin(rec.Admission)
		st.mu.Unlock()
	}
	st.mu.Lock()
	st.loaded = true
	children := len(st.origins)
	st.mu.Unlock()
	childLog(s).Info("conversation.child.assignments_loaded", "module", "conversation", "children", children, "recovery_candidates", len(envelopes),
		"results_rebuilt", nResults, "results_projected", nResults, "publications_rebuilt", nPublications, "quiet_rebuilt", nQuiet, "progress_unread", nUnread,
		"jobs_listed_ms", listed.Milliseconds(), "elapsed_ms", time.Since(started).Milliseconds())
	return st, nil
}

// fullyLoaded reports whether the load has finished.
func (st *childState) fullyLoaded() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.loaded
}
