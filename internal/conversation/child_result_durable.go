package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// childJobMu serializes read-modify-write of a child's jobs/<origin>.json.
var childJobMu sync.Mutex

// updateChildJobBody rewrites the childOriginRecord body of a child's job file
// through the jobs home writer, refreshing the recovery bit with the body.
func (s *Store) updateChildJobBody(origin seam.OpaqueID, mutate func(*childOriginRecord)) error {
	return s.updateChildJobBodyChecked(origin, func(rec *childOriginRecord) error {
		mutate(rec)
		return nil
	})
}

func (s *Store) updateChildJobBodyChecked(origin seam.OpaqueID, mutate func(*childOriginRecord) error) error {
	return s.updateChildJobBodyCheckedContext(context.Background(), origin, mutate)
}

// Publication passes a notification scope so sinks run after its outer locks.
// A job that changed between the read and the write is returned as such, never
// blindly overwritten.
func (s *Store) updateChildJobBodyCheckedContext(ctx context.Context, origin seam.OpaqueID, mutate func(*childOriginRecord) error) error {
	return s.updateChildJobBodyPrepared(ctx, origin, mutate, nil)
}

func (s *Store) updateChildJobBodyPrepared(ctx context.Context, origin seam.OpaqueID, mutate func(*childOriginRecord) error, beforeWrite func(jobfiles.Job) error) error {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	childJobMu.Lock()
	defer childJobMu.Unlock()
	// A record that changed between the read and the write is read again and the
	// change made on what is there now; only a record that keeps changing under
	// this call is returned as changed.
	for attempt := 0; ; attempt++ {
		retry, err := s.updateChildJobBodyOnce(ctx, origin, mutate, beforeWrite)
		if !retry || err != nil {
			return err
		}
		if attempt >= 2 {
			return journalError(seam.CodeRouteUnavailable, "child_job_changed", "The child assignment kept changing during publication; retry.")
		}
	}
}

// updateChildJobBodyOnce reads the child record, applies mutate and writes it.
// retry is true when the file changed between the read and the write. The
// caller holds childJobMu.
func (s *Store) updateChildJobBodyOnce(ctx context.Context, origin seam.OpaqueID, mutate func(*childOriginRecord) error, beforeWrite func(jobfiles.Job) error) (retry bool, err error) {
	job, archived, err := s.homes.Jobs.ReadRetained(string(origin))
	if err != nil {
		return false, fmt.Errorf("conversation: reading child job %s: %w", origin, err)
	}
	if archived {
		return false, journalError(seam.CodeRouteUnavailable, "child_job_archived", "The child assignment is archived; retry after recovery.")
	}
	var rec childOriginRecord
	if err = json.Unmarshal(job.Body, &rec); err != nil {
		return false, fmt.Errorf("conversation: decoding child job %s: %w", origin, err)
	}
	if dropped := rec.collapseResultRows(); dropped > 0 {
		childLog(s).Info("conversation.child.result_rows_collapsed", "module", "conversation", "child_origin_id", safeLogID(origin), "rows_dropped", dropped,
			"effect", "a result written twice is kept as its last row with any closeout marker; this write stores one row per result")
	}
	if err = mutate(&rec); err != nil {
		return false, err
	}
	next := job
	if next.Body, err = json.Marshal(rec); err != nil {
		return false, fmt.Errorf("conversation: encoding child job %s: %w", origin, err)
	}
	next.RecoveryPending = childRecoveryPending(next, rec)
	next = jobfiles.PrepareActiveReplacement(next)
	if beforeWrite != nil {
		if err = beforeWrite(next); err != nil {
			return false, err
		}
	}
	matched, _, notify, err := s.homes.Jobs.ReplaceActiveIfUnchangedDeferred(ctx, job, next)
	if notify != nil {
		finishAfterStateNotifications(ctx, notify)
	}
	if err != nil {
		return false, fmt.Errorf("conversation: writing child job %s: %w", origin, err)
	}
	if !matched {
		// The record changed between the read and the write: read it again.
		return true, nil
	}
	return false, nil
}

func (s *Store) updateChildJobBodyContext(ctx context.Context, origin seam.OpaqueID, mutate func(*childOriginRecord)) error {
	return s.updateChildJobBodyCheckedContext(ctx, origin, func(rec *childOriginRecord) error { mutate(rec); return nil })
}

// recordChildResultDurable keeps a captured result in the child's job file:
// the one durable copy, from which children() refills the in-process books.
func (s *Store) recordChildResultDurable(obs seam.ChildResultObservation) error {
	return s.updateChildJobBody(obs.ChildWorkOriginID, func(rec *childOriginRecord) {
		for i := range rec.Results {
			if rec.Results[i].ResultID == obs.ResultID {
				rec.Results[i] = obs
				return
			}
		}
		rec.Results = append(rec.Results, obs)
	})
}

// recordChildPublicationDurable keeps a result's publication receipt in the
// child's job file.
func (s *Store) recordChildPublicationDurable(ctx context.Context, origin seam.OpaqueID, pub seam.ChildResultPublication) error {
	return s.updateChildJobBodyContext(ctx, origin, func(rec *childOriginRecord) {
		for i := range rec.Publications {
			if rec.Publications[i].ResultID == pub.ResultID {
				rec.Publications[i] = pub
				return
			}
		}
		rec.Publications = append(rec.Publications, pub)
	})
}

// adoptChildRecords moves the results and publications stored in a job body
// into the in-process books; the origin book keeps only the assignment. A
// result written twice is read as one row (collapseResultRows); otherwise the
// record is read as it is: a publication progress record with no captured
// result is not used (counted as unread), and the child and its results load
// either way. Results of a job loaded at start (earlier), or of a
// child settled at an earlier start, belong to an earlier process: they stay
// available on the child and this process never delivers them to a parent.
func (st *childState) adoptChildRecords(rec *childOriginRecord, earlier bool) (results, publications, unread int) {
	rec.collapseResultRows()
	rec.Command.Input = seam.Content{}
	if st.earlier == nil {
		st.earlier = make(map[seam.OpaqueID]struct{})
	}
	incoming := make(map[seam.OpaqueID]struct{}, len(rec.Results))
	for _, obs := range rec.Results {
		incoming[obs.ResultID] = struct{}{}
		st.results[obs.ResultID] = resultHeader(obs)
		if obs.ResultSequence > st.resultSeq {
			st.resultSeq = obs.ResultSequence
		}
		if earlier || rec.RestartSettled != nil {
			st.earlier[obs.ResultID] = struct{}{}
		}
		results++
	}
	for _, progress := range rec.PublicationProgress {
		if _, exists := incoming[progress.Publication.ResultID]; !exists {
			unread++
			continue
		}
		st.progress[progress.Publication.ResultID] = progress.header()
	}
	rec.PublicationProgress = nil
	for _, pub := range rec.Publications {
		st.published[pub.ResultID] = pub
		publications++
	}
	rec.Results, rec.Publications = nil, nil
	return results, publications, unread
}
