package jobfiles

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const dagSummaryPageSize = 32

type DAGSummaryState string

const (
	DAGSummaryReady      DAGSummaryState = "ready"
	DAGSummaryLoading    DAGSummaryState = "loading"
	DAGSummaryIncomplete DAGSummaryState = "incomplete"
)

type DAGSummaryPage struct {
	State              DAGSummaryState
	Cause              string
	Runs               []seam.DAGRunSummary
	HasMore            bool
	NextBeforeSequence int64
	NextBeforeRunID    seam.OpaqueID
}

type dagSummaryProjector func(Job) (seam.DAGRunSummary, error)

// The published view is immutable. Writers and the background worker share
// the rest under the root mutex. A false change is a removal; the worker
// reads a replacement from disk only when it needs to project that run.
type dagSummaryState struct {
	published  atomic.Pointer[dagSummaryView]
	running    atomic.Bool
	workers    sync.WaitGroup // a refresh this store started; Close waits for it
	blocked    atomic.Bool    // a failed refresh waits for a relevant run change or a fresh root
	project    dagSummaryProjector
	generation uint64
	failedID   string // under mu, empty if the failure cannot be attributed to a particular job
	base       *dagSummaryView
	changes    map[string]bool
}

type dagSummaryView struct {
	state DAGSummaryState
	cause string
	rows  []seam.DAGRunSummary // descending (sequence, run ID)
}

// ReadDAGSummaryPage reads only the published compact catalog. A missing
// catalog starts one background load or backfill per root; readers never join
// that work or the full index. project is DAG's own projection of a run body.
func (s *Store) ReadDAGSummaryPage(ctx context.Context, before int64, beforeRunID seam.OpaqueID, project func(Job) (seam.DAGRunSummary, error)) (DAGSummaryPage, error) {
	start := time.Now()
	if ctx == nil || project == nil || before < 0 || (beforeRunID != "" && (before == 0 || !validID.MatchString(string(beforeRunID)))) {
		return DAGSummaryPage{}, errors.New("DAG summary requires a context, projector and valid cursor")
	}
	if err := ctx.Err(); err != nil {
		return DAGSummaryPage{}, err
	}
	finish, err := s.beginUse()
	if err != nil {
		return DAGSummaryPage{}, err
	}
	defer finish()
	view := s.dagSummary.published.Load()
	if view == nil {
		view = &dagSummaryView{state: DAGSummaryLoading, cause: "opening_projection"}
	}
	out := DAGSummaryPage{State: view.state, Cause: view.cause}
	lookahead := 0
	if view.state == DAGSummaryReady {
		first := sort.Search(len(view.rows), func(i int) bool {
			row := view.rows[i]
			return before == 0 || row.Sequence < before || (row.Sequence == before && row.RunID < beforeRunID)
		})
		end := min(first+dagSummaryPageSize+1, len(view.rows))
		out.HasMore = end-first > dagSummaryPageSize
		if out.HasMore {
			end--
			lookahead = 1
			out.NextBeforeSequence = view.rows[end-1].Sequence
			out.NextBeforeRunID = view.rows[end-1].RunID
		}
		out.Runs = make([]seam.DAGRunSummary, 0, end-first)
		for _, row := range view.rows[first:end] {
			if row.Progress != nil {
				progress := *row.Progress
				row.Progress = &progress
			}
			if row.EndedAt != nil {
				ended := *row.EndedAt
				row.EndedAt = &ended
			}
			out.Runs = append(out.Runs, row)
		}
	} else {
		s.kickDAGSummary(project)
	}
	s.log.Debug("dag summary page read", "module", "dag", "state", out.State, "cause", out.Cause,
		"before_sequence", before, "before_run_id", beforeRunID, "rows", len(out.Runs), "lookahead", lookahead, "body_opens", 0,
		"elapsed_us", time.Since(start).Microseconds())
	return out, nil
}

func (s *Store) kickDAGSummary(project dagSummaryProjector) {
	d := &s.dagSummary
	if project == nil || !d.running.CompareAndSwap(false, true) {
		return
	}
	if d.blocked.Load() {
		d.running.Store(false)
		return
	}
	if !s.beginSummaryWork() {
		d.running.Store(false)
		return
	}
	go func() {
		defer d.workers.Done()
		s.refreshDAGSummary(project)
	}()
}

// dagSummaryChangedLocked receives only committed active placements from
// indexPut/indexRemove. A burst keeps only the latest change per id.
func (s *Store) dagSummaryChangedLocked(id string, job Job) {
	d := &s.dagSummary
	d.generation++
	if !d.retryAfterChange(id) {
		return
	}
	if d.base != nil {
		if d.changes == nil {
			d.changes = make(map[string]bool)
		}
		d.changes[id] = job.Kind != ""
	}
	d.published.Store(&dagSummaryView{state: DAGSummaryLoading, cause: "run_changed"})
	s.kickDAGSummary(d.project)
}

func (s *Store) dagSummaryUncertainLocked(id, cause string) {
	d := &s.dagSummary
	d.generation++
	if !d.retryAfterChange(id) {
		return
	}
	d.base, d.changes = nil, nil
	d.published.Store(&dagSummaryView{state: DAGSummaryIncomplete, cause: cause})
	s.kickDAGSummary(d.project)
}

// retryAfterChange runs under mu. A known bad envelope can be retried after
// its own change, while unrelated run traffic leaves the failure latched.
func (d *dagSummaryState) retryAfterChange(id string) bool {
	if d.failedID != "" && !strings.EqualFold(d.failedID, id) {
		return false
	}
	d.failedID = ""
	d.blocked.Store(false)
	return true
}
