package jobfiles

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	dagSummaryFile    = "jobs-index/dag-summary.json"
	dagSummaryMarker  = "jobs-index/dag-summary.pending"
	dagSummaryVersion = 2
)

type dagSummaryDoc struct {
	Version   int                  `json:"version"`
	Inventory string               `json:"inventory"`
	Rows      []seam.DAGRunSummary `json:"rows"`
}

type dagSummaryWork struct {
	generation uint64
	base       *dagSummaryView
	changes    map[string]bool
}

type dagSummaryReads struct {
	listed, opened, cached, bodyCount, problems int
	bodyBytes                                   int64
}

type dagSummaryInputError struct {
	id    string
	cause error
}

func (e *dagSummaryInputError) Error() string { return fmt.Sprintf("job %q: %v", e.id, e.cause) }
func (e *dagSummaryInputError) Unwrap() error { return e.cause }

func (s *Store) refreshDAGSummary(project dagSummaryProjector) {
	d := &s.dagSummary
	for {
		s.mu.Lock()
		d.project = project
		if s.dagWritesInFlightLocked() {
			d.running.Store(false)
			s.mu.Unlock()
			return
		}
		work := dagSummaryWork{generation: d.generation, base: d.base, changes: make(map[string]bool, len(d.changes))}
		for id, job := range d.changes {
			work.changes[id] = job
		}
		s.mu.Unlock()

		start := time.Now()
		// Capture the inventory before projecting. Even if a write supersedes
		// the save on disk, restart compares the earlier inventory to the files.
		inventory, inventoryErr := s.dagSummaryInventory()
		inventoryMS := time.Since(start).Milliseconds()
		rows, source, cause, reads, err := s.buildDAGSummary(work, project, inventory)
		var saveErr, markerErr error
		if err == nil && inventoryErr == nil && source != "disk" {
			s.mu.Lock()
			if d.generation != work.generation {
				s.mu.Unlock()
				s.logDAGSummarySuperseded(source, reads, start)
				continue
			}
			s.mu.Unlock()
			saveErr = s.files.WriteJSON(dagSummaryFile, dagSummaryDoc{Version: dagSummaryVersion, Inventory: inventory, Rows: rows})
			if saveErr == nil && source == "backfill" {
				// Retire the old marker after migration. Its presence cannot
				// authorize or invalidate a version 2 snapshot.
				markerErr = s.files.Remove(dagSummaryMarker)
			}
		}

		s.mu.Lock()
		if d.generation != work.generation {
			s.mu.Unlock()
			if saveErr != nil || markerErr != nil {
				s.log.Warn("superseded dag summary persistence failed", "module", "dag", "source", source,
					"save_error", saveErr, "legacy_marker_remove_error", markerErr)
			}
			s.logDAGSummarySuperseded(source, reads, start)
			continue
		}
		var failedID string
		if err == nil {
			view := &dagSummaryView{state: DAGSummaryReady, rows: rows}
			d.base, d.changes = view, nil
			d.published.Store(view)
		} else {
			d.base, d.changes = nil, nil
			var input *dagSummaryInputError
			if errors.As(err, &input) {
				failedID = input.id
			}
			d.failedID = failedID
			d.blocked.Store(true)
			d.published.Store(&dagSummaryView{state: DAGSummaryIncomplete, cause: err.Error()})
		}
		d.running.Store(false)
		s.mu.Unlock()

		log := s.log.Info
		if err != nil || saveErr != nil || markerErr != nil || inventoryErr != nil {
			log = s.log.Warn
		}
		log("dag summary refresh", "module", "dag", "source", source, "cause", cause,
			"error", err, "save_error", saveErr, "inventory_error", inventoryErr, "legacy_marker_remove_error", markerErr,
			"retry_on_run_change_or_reopen", err != nil, "failed_job_id", failedID, "inventory_ms", inventoryMS,
			"rows", len(rows), "files_listed", reads.listed,
			"files_opened", reads.opened, "files_cached", reads.cached, "body_count", reads.bodyCount, "body_bytes", reads.bodyBytes,
			"problems", reads.problems, "elapsed_ms", time.Since(start).Milliseconds())
		s.publishState(func(sink seam.StateChangeSink) {
			sink.Changed(seam.StateTopicDAG, seam.StateScopeGlobal, 0)
		})
		return
	}
}

func (s *Store) logDAGSummarySuperseded(source string, reads dagSummaryReads, start time.Time) {
	s.log.Debug("dag summary work superseded", "module", "dag", "source", source, "cause", "run_changed",
		"files_opened", reads.opened, "body_count", reads.bodyCount, "elapsed_ms", time.Since(start).Milliseconds())
}

func (s *Store) dagWritesInFlightLocked() bool {
	for _, entry := range s.writesInFlight {
		if entry.job.Kind == TrackedDAGKind {
			return true
		}
	}
	return false
}

func (s *Store) buildDAGSummary(work dagSummaryWork, project dagSummaryProjector, inventory string) ([]seam.DAGRunSummary, string, string, dagSummaryReads, error) {
	cause := "run_changed"
	if work.base != nil {
		rows, err := s.applyDAGSummaryChanges(work.base.rows, work.changes, project)
		return rows, "committed_changes", cause, dagSummaryReads{}, err
	}
	if work.generation == 0 {
		rows, err := s.loadDAGSummary(inventory)
		if err == nil {
			return rows, "disk", "", dagSummaryReads{}, nil
		}
		cause = err.Error()
	}
	rows, reads, err := s.backfillDAGSummary(project)
	return rows, "backfill", cause, reads, err
}

func (s *Store) loadDAGSummary(inventory string) ([]seam.DAGRunSummary, error) {
	if inventory == "" {
		return nil, errors.New("projection_inventory_unavailable")
	}
	var doc dagSummaryDoc
	if err := s.files.ReadJSON(dagSummaryFile, &doc); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = errors.New("projection_missing")
		}
		return nil, err
	}
	if doc.Version != dagSummaryVersion || doc.Rows == nil {
		return nil, errors.New("projection_version_or_rows_invalid")
	}
	if doc.Inventory != inventory {
		return nil, errors.New("projection_inventory_changed")
	}
	return doc.Rows, orderDAGSummary(doc.Rows)
}

func (s *Store) backfillDAGSummary(project dagSummaryProjector) ([]seam.DAGRunSummary, dagSummaryReads, error) {
	rows := []seam.DAGRunSummary{}
	var reads dagSummaryReads
	var firstProblem error
	_, counts, err := s.ScanRetainedHot(context.Background(), TrackedDAGKind, func(entry RetainedEntry) error {
		if entry.Problem != "" {
			reads.problems++
			if firstProblem == nil {
				firstProblem = &dagSummaryInputError{id: entry.ID, cause: fmt.Errorf("%s: %w", entry.Problem, entry.Err)}
			}
		} else if !entry.Archived && entry.Job.Kind == TrackedDAGKind {
			reads.bodyCount++
			reads.bodyBytes += int64(len(entry.Job.Body))
			row, err := project(entry.Job)
			if err != nil {
				reads.problems++
				if firstProblem == nil {
					firstProblem = &dagSummaryInputError{id: entry.Job.ID, cause: err}
				}
			} else {
				rows = append(rows, row)
			}
		}
		return nil
	})
	reads.listed, reads.opened, reads.cached = counts.Listed, counts.Read, counts.Kept
	if err == nil {
		err = firstProblem
	}
	if err == nil {
		err = orderDAGSummary(rows)
	}
	if err != nil {
		return nil, reads, err
	}
	return rows, reads, nil
}

func (s *Store) applyDAGSummaryChanges(base []seam.DAGRunSummary, changes map[string]bool, project dagSummaryProjector) ([]seam.DAGRunSummary, error) {
	rows := make([]seam.DAGRunSummary, 0, len(base)+len(changes))
	for _, row := range base {
		if _, changed := changes[string(row.RunID)]; !changed {
			rows = append(rows, row)
		}
	}
	for id, present := range changes {
		if !present {
			continue // removal
		}
		job, err := s.readActiveExactIn(KindFolder(TrackedDAGKind), id)
		if err != nil {
			return nil, &dagSummaryInputError{id: id, cause: err}
		}
		row, err := project(job)
		if err != nil {
			return nil, &dagSummaryInputError{id: id, cause: err}
		}
		rows = append(rows, row)
	}
	return rows, orderDAGSummary(rows)
}

func orderDAGSummary(rows []seam.DAGRunSummary) error {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Sequence != rows[j].Sequence {
			return rows[i].Sequence > rows[j].Sequence
		}
		return rows[i].RunID > rows[j].RunID
	})
	ids := make(map[seam.OpaqueID]struct{}, len(rows))
	for _, row := range rows {
		if !validID.MatchString(string(row.RunID)) || row.Sequence <= 0 || row.State == "" || row.Progress == nil {
			return fmt.Errorf("invalid summary for run %q", row.RunID)
		}
		if _, exists := ids[row.RunID]; exists {
			return fmt.Errorf("duplicate run id %q", row.RunID)
		}
		ids[row.RunID] = struct{}{}
	}
	return nil
}
