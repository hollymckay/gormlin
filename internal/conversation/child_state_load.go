package conversation

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// loadChildren reads every child assignment job once and rebuilds the books
// from them (results, publications, quiet records, work origins). It returns
// when the state is complete; a caller that arrives during the load waits on
// loadMu, so no reader sees half of it. mu is held only while one child is
// adopted, never across the jobs read or a decode, because package-level
// lookups (child_light.go) take mu and must not wait for the load.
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
	// Each snapshot is retained immutable, so a row whose run is not read here
	// can be read on demand from the snapshot the load already holds instead of
	// keeping a second copy of the run in memory. The job a snapshot describes is
	// detached fresh each call and read off st.mu.
	snapshots, err := s.homes.Jobs.ListSnapshots(childJobKind)
	if err != nil {
		return nil, fmt.Errorf("conversation: reading child assignment jobs: %w", err)
	}
	listed := time.Since(started)
	if err = checkPendingChildCapturesForHome(root); err != nil {
		return nil, err
	}
	nResults, nPublications, nQuiet, nUnread, nBacked := 0, 0, 0, 0, 0
	for _, snapshot := range snapshots {
		job := snapshot.Job()
		var rec childOriginRecord
		if err := json.Unmarshal(job.Body, &rec); err != nil || rec.Admission.WorkOriginID == "" {
			childLog(s).Error("conversation.child.job_unreadable", "module", "conversation", "job_id", job.ID, "state", job.State)
			continue
		}
		if dropped := rec.collapseResultRows(); dropped > 0 {
			childLog(s).Info("conversation.child.result_rows_collapsed", "module", "conversation", "job_id", job.ID, "rows_dropped", dropped,
				"effect", "a result written twice is read as its last row with any closeout marker; the next write of this job stores one row per result")
		}
		// Every result read here was captured by an earlier process, so a row
		// whose run could be cut at capture is projected small: the run stays in
		// this snapshot and only the observation is held. No closeout marker is
		// invented; a row that is already cut keeps its reference as it is.
		backed := make([]seam.OpaqueID, 0, len(rec.Results))
		for i := range rec.Results {
			if !childRunSlimmable(rec.Results[i]) {
				continue
			}
			backed = append(backed, rec.Results[i].ResultID)
			rec.Results[i].Response = nil
		}
		st.mu.Lock()
		results, publications, unread := st.adoptChildRecords(&rec, true)
		if len(backed) > 0 {
			// Installed after adoption: setResultLocked drops any snapshot backing
			// for a row it assigns, so the backing is recorded only once the row is
			// in st.results.
			if st.runs == nil {
				st.runs = make(map[seam.OpaqueID]*jobfiles.JobSnapshot, len(backed))
			}
			for _, id := range backed {
				st.runs[id] = snapshot
			}
			nBacked += len(backed)
		}
		if unread > 0 {
			childLog(s).Debug("conversation.child.progress_unread", "module", "conversation", "job_id", job.ID, "records", unread,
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
	st.loaded, st.light = true, nil
	children := len(st.origins)
	st.mu.Unlock()
	childLog(s).Info("conversation.child.assignments_loaded", "module", "conversation", "children", children,
		"results_rebuilt", nResults, "results_projected", nBacked, "publications_rebuilt", nPublications, "quiet_rebuilt", nQuiet, "progress_unread", nUnread,
		"jobs_listed_ms", listed.Milliseconds(), "elapsed_ms", time.Since(started).Milliseconds())
	return st, nil
}

// fullyLoaded reports whether the full load has finished.
func (st *childState) fullyLoaded() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.loaded
}
