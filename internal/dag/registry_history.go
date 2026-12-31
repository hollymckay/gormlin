package dag

import (
	"context"
	"sort"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type rowReader func(func([]*runRow) error) error

// readHistory projects the active catalog on explicit request only. Do not
// promote history into the scheduler or hold the registry lock while the
// jobs home builds its display index.
func (s *Store) readHistory(fn func([]*runRow) error) error {
	var notices []func()
	defer flushRunNotices(&notices)
	if err := s.loadRegistry(&notices); err != nil {
		return err
	}
	jobs, err := s.jobs()
	if err != nil {
		return err
	}
	list, err := jobs.ListSnapshots(kindDAG)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]*runRow, 0, len(list))
	for _, snap := range list {
		id := snap.Envelope().ID
		if row := s.reg.runs[seam.OpaqueID(id)]; row != nil {
			rows = append(rows, row)
			continue
		}
		entry := runIndex(snap)
		if entry.err != nil {
			notices = append(notices, func() {
				s.log.Error("dag run file unreadable", "module", "dag", "job_id", id, "error", entry.err.Error(), "effect", "run skipped in history")
			})
			continue
		}
		if entry.repair {
			job, err := jobs.ReadActiveExact(id)
			if jobfiles.IsMissing(err) {
				continue
			}
			if err != nil {
				return err
			}
			run, err := decodeRun(job)
			if err != nil {
				return err
			}
			entry.row = runHeader(run)
		}
		rows = append(rows, entry.row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Sequence < rows[j].Sequence })
	return fn(rows)
}

func (s *Store) ScanRuns(ctx context.Context, afterSequence int64, limit int) ([]seam.DAGRunSummary, bool, error) {
	return s.scanRows(afterSequence, limit, s.readHistory, func(*runRow) bool { return true })
}

func (s *Store) ScanRecoveryRuns(_ context.Context, afterSequence int64, limit int) ([]seam.DAGRunSummary, bool, error) {
	return s.scanRows(afterSequence, limit, s.readAll, func(r *runRow) bool { return r.execute })
}

func (s *Store) ScanEvidenceRuns(_ context.Context, afterSequence int64, limit int) ([]seam.DAGRunSummary, bool, error) {
	return s.scanRows(afterSequence, limit, s.readAll, func(r *runRow) bool { return r.evidence })
}

func (s *Store) scanRows(afterSequence int64, limit int, readRows rowReader, include func(*runRow) bool) ([]seam.DAGRunSummary, bool, error) {
	if afterSequence < 0 || limit < 0 || limit > maxPage {
		return nil, false, invalid("scan_bounds", "DAG run scan bounds are invalid")
	}
	if limit == 0 {
		limit = 25
	}
	out := []seam.DAGRunSummary{}
	more := false
	err := readRows(func(all []*runRow) error {
		for _, r := range all {
			if r.Sequence <= afterSequence || !include(r) {
				continue
			}
			if len(out) == limit {
				more = true
				break
			}
			out = append(out, r.summary())
		}
		return nil
	})
	return out, more, err
}
