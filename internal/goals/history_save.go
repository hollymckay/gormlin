package goals

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// historyPlan is what a save appends to the sidecar: the records that are new or changed since the last save.
type historyPlan struct {
	positions []appendedPosition
	lines     []byte
	records   int
	// nonFact is true when any record is not a usage membership: the goal file must then be written, to commit them.
	nonFact bool
	hashes  map[string][]uint64
}

// plan finds the records of h that are not in the sidecar yet. An append-only list is cut at the count already
// written; a mutable list is compared record by record with the hash of what was written. The cost is the
// size of the change, plus one hash of each record of the few mutable lists.
func (e *cachedHistory) plan(h *goalHistory) (historyPlan, error) {
	e.mu.Lock()
	counts, hashes, memberships := e.counts, e.hashes, e.h.Memberships
	e.mu.Unlock()
	p := historyPlan{hashes: map[string][]uint64{}}
	for _, l := range histLists {
		n, base := l.count(h), counts[l.name]
		var next []uint64
		if l.mutable {
			next = append([]uint64(nil), hashes[l.name]...)
		}
		for i := 0; i < n; i++ {
			if i < base && !l.mutable && (!l.fact || h.Memberships[i].OriginID == memberships[i].OriginID) {
				continue
			}
			raw, err := json.Marshal(l.record(h, i))
			if err != nil {
				return p, fmt.Errorf("goals: encode history %s %d: %w", l.name, i, err)
			}
			if i < base && i < len(next) && recordHash(raw) == next[i] {
				continue
			}
			line, err := lineOf(l.name, i, raw)
			if err != nil {
				return p, fmt.Errorf("goals: encode history %s %d: %w", l.name, i, err)
			}
			if l.mutable {
				if i < len(next) {
					next[i] = recordHash(raw)
				} else {
					next = append(next, recordHash(raw))
				}
			}
			p.positions = append(p.positions, appendedPosition{l.name, i, historyPosition{int64(len(p.lines)), int64(len(line))}})
			p.lines = append(p.lines, line...)
			p.records++
			p.nonFact = p.nonFact || !l.fact
		}
		if l.mutable {
			p.hashes[l.name] = next
		}
	}
	return p, nil
}

// entryState is the part of a cachedHistory a save replaces; a failed goal file write puts the old one back.
type entryState struct {
	h               goalHistory
	counts          map[string]int
	hashes          map[string][]uint64
	size, committed int64
	legacy          bool
}

func (e *cachedHistory) state() entryState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return entryState{e.h, e.counts, e.hashes, e.size, e.committed, e.legacy}
}

func (e *cachedHistory) restore(s entryState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.h, e.counts, e.hashes, e.size, e.committed, e.legacy = s.h, s.counts, s.hashes, s.size, s.committed, s.legacy
}

// commit records that plan reached the sidecar (and, when wrote is true, that the goal file recording its length is
// being written). It builds new maps and swaps them in, so state() before it can be restored. A reader that runs
// inside the goal file's write (a jobs state callback) already sees the new history, as it sees the new file.
func (e *cachedHistory) commit(p historyPlan, h *goalHistory, wrote bool) {
	counts := make(map[string]int, len(histLists))
	hashes := make(map[string][]uint64, len(p.hashes))
	for _, l := range histLists {
		counts[l.name] = l.count(h)
		if l.mutable {
			hashes[l.name] = p.hashes[l.name]
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.h, e.counts, e.hashes = h.share(), counts, hashes
	e.h.dropReplacedRequests() // they are in the sidecar now
	if e.legacy {
		e.size = 0
	}
	e.size += int64(len(p.lines))
	if wrote {
		e.committed, e.legacy = e.size, false
	}
}

// saveOutcome says what one save did, for the caller's log line.
type saveOutcome struct {
	skipped      bool // no new records or goal body
	fileWritten  bool
	fileBytes    int
	records      int   // history records appended
	appended     int   // history bytes appended
	historyBytes int64 // the sidecar's length after the save
}

// saveHistory writes one goal: the records that changed go to the end of its sidecar, then the small goal file is
// replaced. The caller holds the goal's lock. A save whose only change is usage memberships appends them and
// leaves the goal file alone (nothing else changed, so there is nothing to commit); a crash then loses nothing,
// because a membership past the file's recorded length is kept at load (history_entry.go). When the goal file
// write fails the appended lines are left; the next save cuts them back before it appends (appendSidecar).
func (s *Store) saveHistory(jobs *jobfiles.Store, g *goal) (out saveOutcome, err error) {
	hs := s.hist
	e := g.hist
	if e == nil {
		// A goal created in this process: no file and no sidecar yet.
		e = hs.entry(string(g.id()))
		if err = e.ensure(context.Background(), hs, g); err != nil {
			return out, err
		}
		g.hist = e
	}
	p, err := e.plan(&g.body.goalHistory)
	if err != nil {
		return out, err
	}
	e.mu.Lock()
	committed, size, legacy := e.committed, e.size, e.legacy
	e.mu.Unlock()
	g.body.HistoryBytes = committed
	job, err := g.encode()
	if err != nil {
		return out, err
	}
	if err = saveGoalLinks(hs.files, g, p.positions, legacy || g.read.State != jobfiles.StateDone && g.read.State != jobfiles.StateCancelled); err != nil {
		s.logWarn("goal lookup links not saved", "goal_id", g.id(), "cause", err.Error(), "effect", "goal save refused before history append")
		return out, err
	}
	out.records = p.records
	path, err := historyPath(hs.files, e.id)
	if err != nil {
		return out, err
	}
	// A detached reader may have raced an append. Never truncate while
	// reading; only the writer, under this goal's lock, can discard a tail.
	if e.repair != nil {
		if err = s.repairSidecar(g, path, committed, e.repair); err != nil {
			return out, err
		}
		e.repair = nil
	}
	if !p.nonFact && !legacy && unchangedOnDisk(g.read, job) {
		if p.records == 0 {
			out.skipped, out.historyBytes = true, size
			return out, nil
		}
		if err = g.advanceLayout(p); err != nil {
			return out, err
		}
		if err = appendSidecar(path, p.lines, size, false); err != nil {
			return out, err
		}
		e.commit(p, &g.body.goalHistory, false)
		out.appended, out.historyBytes, out.fileBytes = len(p.lines), size+int64(len(p.lines)), len(job.Body)
		return out, nil
	}
	base := size
	if legacy {
		base = 0
	}
	g.body.HistoryBytes = base + int64(len(p.lines))
	if err = g.advanceLayout(p); err != nil {
		return out, err
	}
	if job, err = g.encode(); err != nil {
		g.body.HistoryBytes = committed
		return out, err
	}
	before := len(g.read.Body)
	if len(p.lines) > 0 {
		if err = appendSidecar(path, p.lines, base, legacy); err != nil {
			g.body.HistoryBytes = committed
			return out, err
		}
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
		g.job.CreatedAt = job.CreatedAt
	}
	job.UpdatedAt = time.Now().UTC()
	prev := e.state()
	e.commit(p, &g.body.goalHistory, true)
	if err = jobs.Write(job); err != nil {
		e.restore(prev)
		g.body.HistoryBytes = committed
		return out, err
	}
	g.job.UpdatedAt, g.read = time.Now().UTC(), job
	out.fileWritten, out.fileBytes, out.appended, out.historyBytes = true, len(job.Body), len(p.lines), base+int64(len(p.lines))
	if legacy {
		hs.log.Info("goal history moved to sidecar", "module", "goals", "goal_id", e.id, "records", p.records, "bytes_before", before,
			"bytes_after", int64(len(job.Body))+out.historyBytes, "file_bytes", len(job.Body), "history_bytes", out.historyBytes,
			"repairs_dropped", e.migration.dropped, "repairs_folded_into_memberships", e.migration.folded)
	}
	return out, nil
}
