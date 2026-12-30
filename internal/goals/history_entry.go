package goals

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/jeffpierce/gormlin/internal/jobfiles"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// historyStore caches only working goals; finished reads own their data.
type historyStore struct {
	files  *filestore.Store
	log    *slog.Logger
	mu     sync.Mutex
	byGoal map[string]*cachedHistory
}

func newHistoryStore(files *filestore.Store, log *slog.Logger) *historyStore {
	if log == nil {
		log = slog.Default()
	}
	return &historyStore{files: files, log: log, byGoal: map[string]*cachedHistory{}}
}

// processHistory is the history store of the goal Store built last in this process. The functions the jobs
// lifecycle and storage sweep call with only a job file in hand (JobReferences, AllChildHolds) read a retained
// goal's history through it; they have no Store to ask.
var processHistory atomic.Pointer[historyStore]

// decodeProcessGoal decodes a retained goal's file and its history for a caller with no Store.
func decodeProcessGoal(job jobfiles.Job) (*goal, error) {
	hs := processHistory.Load()
	if hs == nil {
		return nil, fmt.Errorf("goals: authority unavailable")
	}
	return hs.selected(context.Background(), job, "children")
}

// cachedHistory is one goal's history as last read from or written to the sidecar.
type cachedHistory struct {
	id string
	// loadMu serializes the first load; mu guards the fields below it. A reader never waits for a sidecar write:
	// the writer takes mu only to swap in what it wrote.
	loadMu sync.Mutex
	mu     sync.Mutex
	ready  bool
	// legacy: the history came from an older goal file that held it inline, and has not been written to the
	// sidecar yet. The goal's next save writes all of it (history_migrate.go).
	legacy bool
	h      goalHistory
	// counts is how many records of each list the sidecar holds; hashes is the JSON hash of each record of a mutable list.
	counts map[string]int
	hashes map[string][]uint64
	// size is the sidecar's length; committed is the length the goal file records. Lines between them are usage
	// memberships appended without a goal file write.
	size, committed int64
	// What the move of a legacy file dropped or folded, for its log line.
	migration migrationInfo
	// repair is the membership tail to restore under the writer lock before the next append.
	repair []byte
}

func (hs *historyStore) entry(id string) *cachedHistory {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	e, known := hs.byGoal[id]
	if e == nil {
		e = &cachedHistory{id: id}
		if !known {
			hs.byGoal[id] = e
		} // a stale reader cannot repopulate a finished goal
	}
	return e
}

// attach lays the goal's history over the body just read from its file. keep says whether the process
// remembers it (the goals this store works with); a goal read only from the archive is read and let go.
func (hs *historyStore) attach(ctx context.Context, g *goal, keep bool) error {
	if hs == nil {
		return fmt.Errorf("goals: authority unavailable")
	}
	e := &cachedHistory{id: string(g.id())}
	if keep {
		e = hs.entry(e.id)
	} else {
		hs.mu.Lock()
		if known := hs.byGoal[e.id]; known != nil {
			e = known
		}
		hs.mu.Unlock()
	}
	if err := e.ensure(ctx, hs, g); err != nil {
		return err
	}
	e.mu.Lock()
	g.body.goalHistory = e.h.share()
	e.mu.Unlock()
	g.hist = e
	return nil
}

// ensure reads the goal's history once: from the older inline layout of the goal file, or from the sidecar.
func (e *cachedHistory) ensure(ctx context.Context, hs *historyStore, g *goal) error {
	e.loadMu.Lock()
	defer e.loadMu.Unlock()
	if e.ready {
		return nil
	}
	if inline, legacy, err := legacyHistory(g.job.Body); err != nil {
		return fmt.Errorf("goals: goal file %s has an unreadable body: %w", e.id, err)
	} else if legacy {
		e.migration = foldLegacyRepairs(&inline)
		e.install(inline, 0, 0, true)
		return nil
	}
	return e.scanSidecar(ctx, hs, g.body.HistoryBytes)
}

// legacyHistory reads the history out of a goal file that still holds it inline.
func legacyHistory(body []byte) (goalHistory, bool, error) {
	var h goalHistory
	if !bytes.Contains(body, []byte(`"specs"`)) {
		return h, false, nil
	}
	if err := json.Unmarshal(body, &h); err != nil {
		return h, false, err
	}
	return h, h.records() > 0, nil
}

// install makes h the entry's history. A legacy entry has written nothing yet, so it counts no record as stored.
func (e *cachedHistory) install(h goalHistory, size, committed int64, legacy bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.h, e.size, e.committed, e.legacy = h, size, committed, legacy
	e.counts, e.hashes = map[string]int{}, map[string][]uint64{}
	if !legacy {
		for _, l := range histLists {
			e.counts[l.name] = l.count(&h)
			if l.mutable {
				hs := make([]uint64, 0, l.count(&h))
				for i := 0; i < l.count(&h); i++ {
					raw, _ := json.Marshal(l.record(&h, i))
					hs = append(hs, recordHash(raw))
				}
				e.hashes[l.name] = hs
			}
		}
	}
	e.ready = true
}

// loadSidecar reads the sidecar up to the length the goal file records, plus any usage memberships appended
// after it. A line past that length that is not a membership belongs to a save whose goal file never landed
// (the process died between the two writes); it is ignored and the next writer cuts it back before it can
// make it count.
func (e *cachedHistory) loadSidecar(hs *historyStore, committed int64) error {
	return e.scanSidecar(context.Background(), hs, committed)
}

func (e *cachedHistory) scanSidecar(ctx context.Context, hs *historyStore, committed int64) error {
	path, err := historyPath(hs.files, e.id)
	if err != nil {
		return err
	}
	var h goalHistory
	var tail []byte
	end, lastEnd, dropped, kept := int64(0), int64(0), 0, 0
	size, err := readSidecar(ctx, path, func(ln histLine, at int64) error {
		lastEnd = at
		l, ok := histListNamed(ln.List)
		if !ok {
			return fmt.Errorf("goals: history of goal %s names an unknown list %q", e.id, ln.List)
		}
		if at > committed && !l.fact {
			dropped++
			return nil
		}
		if err := applyLine(&h, ln); err != nil {
			return fmt.Errorf("goals: history of goal %s: %w", e.id, err)
		}
		if ln.List == accountingList {
			h.dropReplacedRequests() // at each line: together the requests can be most of a gigabyte
		}
		if at <= committed {
			end = at
			return nil
		}
		raw, _ := json.Marshal(ln)
		tail = append(tail, append(raw, '\n')...)
		kept++
		return nil
	})
	if err != nil {
		return err
	}
	restored, without, err := h.restoreNewestRequests(ctx, path, committed)
	if err != nil {
		return fmt.Errorf("goals: history of goal %s: %w", e.id, err)
	}
	if without > 0 || restored > 0 {
		hs.log.Info("goal usage records loaded without their requests", "module", "goals", "goal_id", e.id, "cause", "a newer record of the same completion",
			"records", without, "of", len(h.Accounting), "read_again", restored, "history_bytes", size, "effect", "the full records stay in the history file")
	}
	if end < committed {
		hs.log.Warn("goal history is shorter than the goal file records", "module", "goals", "goal_id", e.id, "file_records_bytes", committed,
			"history_bytes", end, "effect", "the goal continues with the history that is there")
		committed = end
	}
	if torn := size - lastEnd; dropped > 0 || torn > 0 {
		e.repair = append([]byte{}, tail...)
		hs.log.Warn("goal history: an unfinished save was dropped", "module", "goals", "goal_id", e.id, "dropped_records", dropped,
			"kept_usage_rows", kept, "torn_bytes", torn, "effect", "usage rows are kept; the state change of the interrupted save did not happen")
		size = committed + int64(len(tail))
	}
	e.install(h, size, committed, false)
	return nil
}
