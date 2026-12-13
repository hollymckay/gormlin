package palace

// engine_published.go — the published engine and the Store's record of the
// files behind it (gormlin_bugs:580, jeff:227 option C).
//
// A PUBLISHED ENGINE IS IMMUTABLE. The *snapshotData in s.engines[db], and
// every *Memory, *Edge, slice and map it reaches, is never written after it
// is published. A mutation builds the next engine copy-on-write (a hot path
// shares every map and copies only the maps it writes, engine_cow.go; the
// rare whole-snapshot paths use cloneSnapshot, which copies the top-level
// maps), replaces only what it changes, persists it, and only then is it
// published. A failed persist publishes nothing.
//
// Writers and views therefore share one decoded engine per database. The
// Store keeps, beside it, the identity of <db>.gob and <db>.gob.wal (size,
// modification time and file identity) as of its own last read or write. While
// the disk still matches that record a writer or a view reuses the published
// engine with no read at all; any mismatch (someone else changed the files) or
// a dropped engine reloads from disk once and logs one INFO naming the cause.

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	engineSourcePublished = "published"
	engineSourceReloaded  = "reloaded"
)

var errSnapshotNotRegular = fmt.Errorf("Palace snapshot is not a regular file: %w", os.ErrInvalid)

// engineFiles is the identity of a database's two files; journal is nil when
// the database has no journal (a legacy snapshot).
type engineFiles struct{ snapshot, journal os.FileInfo }

func statEngineFiles(dir, database string) (engineFiles, error) {
	snapshot, err := os.Stat(filepath.Join(dir, database+".gob"))
	if err != nil {
		return engineFiles{}, err
	}
	if !snapshot.Mode().IsRegular() {
		return engineFiles{}, errSnapshotNotRegular
	}
	journal, err := os.Stat(journalPath(dir, database))
	if errors.Is(err, os.ErrNotExist) {
		journal = nil
	} else if err != nil {
		return engineFiles{}, err
	}
	return engineFiles{snapshot: snapshot, journal: journal}, nil
}

// pin loads each file's identity now. On Windows os.SameFile reads the file
// index lazily by path, so a record left unpinned would later read whatever
// file the path names by then and could never see a replacement.
func (f engineFiles) pin() engineFiles {
	for _, info := range []os.FileInfo{f.snapshot, f.journal} {
		if info != nil {
			os.SameFile(info, info)
		}
	}
	return f
}

// changed names the first file whose identity differs from now, or "".
func (f engineFiles) changed(now engineFiles) string {
	if !sameFileStamp(f.snapshot, now.snapshot) {
		return "snapshot"
	}
	if !sameFileStamp(f.journal, now.journal) {
		return "journal"
	}
	return ""
}

func sameFileStamp(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && os.SameFile(a, b)
}

// publishedEngine is one published engine with the record it was published
// under. order is built at most once, by the first view that walks it.
type publishedEngine struct {
	snap    *snapshotData
	files   engineFiles
	digests engineDigests
	token   string
	order   *engineOrder
	// chain is shared by every record published by plain appends to one
	// journal file, so an off-lock checkpoint can tell that nothing but appends
	// happened while it encoded; stateFrames counts the state frames that
	// journal holds (journal_checkpoint_offlock.go).
	chain       *journalChain
	stateFrames int
}

// journalChain is an identity only; it has a field so that two chains never
// share an address.
type journalChain struct{ _ byte }

func newPublishedEngine(snap *snapshotData, files engineFiles, digests engineDigests) *publishedEngine {
	return &publishedEngine{snap: snap, files: files.pin(), digests: digests, token: digests.token(), order: &engineOrder{},
		chain: &journalChain{}}
}

// engineOrder is a published engine's ascending memory order and edge count,
// shared by every view of that engine and built by the first one that walks
// it, outside the Store lock. A row whose stored ID disagrees with its key, or
// a nil row, is left out of the walk and counted; the count is logged once
// per engine, because handing a projection a record whose identity
// contradicts its own index would put a wrong memory ID into derived state.
type engineOrder struct {
	once             sync.Once
	ids              []int64
	edges, malformed int
}

func (o *engineOrder) of(snap *snapshotData, log *slog.Logger, database string) *engineOrder {
	o.once.Do(func() {
		o.ids = make([]int64, 0, len(snap.Memories))
		for id, memory := range snap.Memories {
			if memory == nil || memory.ID != id {
				o.malformed++
				continue
			}
			o.ids = append(o.ids, id)
		}
		sort.Slice(o.ids, func(i, j int) bool { return o.ids[i] < o.ids[j] })
		for _, edges := range snap.OutEdges {
			for _, edge := range edges {
				if edge != nil {
					o.edges++
				}
			}
		}
		if o.malformed > 0 && log != nil {
			log.Warn("palace projection view left out malformed memory rows", "module", "palace", "operation", "projection_order",
				"database", database, "memories", len(o.ids), "edges", o.edges, "malformed_rows", o.malformed,
				"effect", "rows whose stored id disagrees with their key are not walked by any projection")
		}
	})
	return o
}

// publishedLocked returns database's published engine and where it came
// from: published (the files still match the Store's record, nothing read) or
// reloaded (read from disk now, with one INFO saying why).
func (s *Store) publishedLocked(database string) (*publishedEngine, string, error) {
	files, err := statEngineFiles(s.dir, database)
	if err != nil {
		s.forgetEngineLocked(database, "")
		return nil, "", err
	}
	cause, changed := s.reloadCause[database], ""
	if p := s.published[database]; p != nil {
		switch changed = p.files.changed(files); {
		case p.snap != s.engines[database]:
			cause, changed = "engine_unrecorded", ""
		case changed == "":
			return p, engineSourcePublished, nil
		default:
			cause = changed + "_changed"
		}
	}
	if cause == "" {
		cause = "not_loaded"
	}
	p, err := s.loadPublishedLocked(database, files, cause, changed)
	if err != nil {
		s.forgetEngineLocked(database, "load_failed")
		return nil, "", err
	}
	return p, engineSourceReloaded, nil
}

// loadPublishedLocked reads, decodes (once) and replays database, then
// publishes the result with the record of the files it came from. Files that
// need a write to be usable (readEngineFiles' repair) are repaired here, under
// the lock, by replayJournalFromStoreLocked.
func (s *Store) loadPublishedLocked(database string, files engineFiles, cause, changed string) (*publishedEngine, error) {
	started := time.Now()
	files = files.pin()
	r, repair, err := readEngineFiles(s.dir, database, files)
	if err != nil {
		return nil, err
	}
	if repair {
		snap, journal, wrote, stateFrames, err := replayJournalFromStoreLocked(s, database, r.base, r.digests.snapshotDigest())
		if err != nil {
			return nil, err
		}
		ensureSnapshotMaps(snap)
		if wrote {
			if files, err = statEngineFiles(s.dir, database); err != nil {
				return nil, err
			}
		}
		if err := r.digests.setJournal(journal, files.journal != nil); err != nil {
			return nil, err
		}
		r.snap, r.files, r.journalBytes, r.stateFrames, r.repaired = snap, files, len(journal), stateFrames, wrote
	}
	return s.publishReadLocked(database, r, cause, changed, started), nil
}

// engineRead is a database read from its files and replayed, not yet
// published.
type engineRead struct {
	base          *snapshotData // the decoded snapshot, before replay
	snap          *snapshotData // after replay
	files         engineFiles
	digests       engineDigests
	snapshotBytes int
	journalBytes  int
	stateFrames   int
	repaired      bool
}

// readEngineFiles reads, decodes and replays database's snapshot and
// journal, and writes nothing, so it needs no lock. repair reports files
// that need a write before they are usable (no journal behind a journaled
// snapshot, a torn journal tail, or a journal reset a checkpoint left
// undone); r.base is then set and r.snap is not, and the caller repairs
// under the Store lock (replayJournalFromStoreLocked). The checks and their
// order are replayJournalFromStoreLocked's.
func readEngineFiles(dir, database string, files engineFiles) (r engineRead, repair bool, err error) {
	raw, err := os.ReadFile(filepath.Join(dir, database+".gob"))
	if err != nil {
		return r, false, err
	}
	snap, err := decodeSnapshotBytes(raw)
	if err != nil {
		return r, false, err
	}
	if snap.Name != "" && snap.Name != database {
		return r, false, errors.New("Palace snapshot identity does not match its catalog name")
	}
	r.base, r.files, r.snapshotBytes = snap, files, len(raw)
	r.digests = engineDigests{snapshotBytes: int64(len(raw)), snapshotSum: sha256.Sum256(raw)}
	walRaw, err := os.ReadFile(journalPath(dir, database))
	if errors.Is(err, os.ErrNotExist) {
		if snap.PersistenceLineageID != "" {
			return r, true, nil
		}
		ensureSnapshotMaps(snap)
		r.snap = snap
		return r, false, r.digests.setJournal(nil, files.journal != nil)
	}
	if err != nil {
		return r, false, err
	}
	if snap.PersistenceLineageID == "" {
		return r, false, errors.New("palace: legacy snapshot has an unexpected journal")
	}
	_, frames, highest, validEnd, err := parseJournal(walRaw)
	if err != nil {
		return r, false, err
	}
	if validEnd < len(walRaw) || highest < snap.AppliedWALSequence {
		return r, true, nil
	}
	// replayJournalOnto applies the frames to snap in place. Every repair
	// case returned above, before it, so a base handed to the locked repair
	// path is the snapshot as decoded.
	replayed, _, err := replayJournalOnto(snap, r.digests.snapshotDigest(), walRaw, database)
	if err != nil {
		return r, false, err
	}
	ensureSnapshotMaps(replayed)
	r.snap, r.journalBytes, r.stateFrames = replayed, len(walRaw), countStateFrames(frames)
	return r, false, r.digests.setJournal(walRaw, files.journal != nil)
}

// publishReadLocked publishes r as database's engine and logs the load.
func (s *Store) publishReadLocked(database string, r engineRead, cause, changed string, started time.Time) *publishedEngine {
	p := newPublishedEngine(r.snap, r.files, r.digests)
	p.stateFrames = r.stateFrames
	s.publishLocked(database, p)
	if s.log != nil {
		msg, args := "palace engine loaded from disk", []any{"module", "palace", "operation", "engine_load", "database", database,
			"cause", cause, "memories", len(r.snap.Memories), "snapshot_bytes", r.snapshotBytes, "journal_bytes", r.journalBytes,
			"journal_repaired", r.repaired, "journal_state_frames", r.stateFrames, "duration_ms", time.Since(started).Milliseconds()}
		if changed != "" {
			msg, args = "palace database files changed outside the store; engine reloaded", append(args, "changed_file", filepath.Base(changedPath(s.dir, database, changed)))
		}
		s.log.Info(msg, args...)
	}
	return p
}

// enginePreloadRead, when set (tests only), runs after preloadEngine has read
// the files and before it takes the Store lock to publish.
var enginePreloadRead func(database string)

// preloadEngine loads database from disk with the Store lock held only to
// publish, so a load of a large database (vgc: 5.1 GB snapshot, 1.26 GB
// journal, 52.5 s) does not stop every other Palace read and write. It does
// nothing when database is already loaded, when its files need a repair
// write (the locked load does that), or when another caller loaded it or its
// files changed while it read; the next access then loads as before. A
// write to database cannot land unseen: every write publishes database
// first, and the files' size, modification time and identity are compared
// before reading, after reading and under the lock.
func (s *Store) preloadEngine(database string) {
	if s == nil {
		return
	}
	s.mu.RLock()
	_, catalogued := s.catalog[database]
	loaded := s.published[database] != nil || s.engines[database] != nil
	s.mu.RUnlock()
	if !catalogued || loaded {
		return
	}
	started := time.Now()
	files, err := statEngineFiles(s.dir, database)
	if err != nil {
		return
	}
	files = files.pin()
	r, repair, err := readEngineFiles(s.dir, database, files)
	if err != nil || repair {
		return
	}
	if after, err := statEngineFiles(s.dir, database); err != nil || files.changed(after) != "" {
		return
	}
	if enginePreloadRead != nil {
		enginePreloadRead(database)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.published[database] != nil || s.engines[database] != nil {
		return
	}
	if now, err := statEngineFiles(s.dir, database); err != nil || files.changed(now) != "" {
		return
	}
	cause := s.reloadCause[database]
	if cause == "" {
		cause = "not_loaded"
	}
	s.publishReadLocked(database, r, cause+"_preloaded", "", started)
}

func changedPath(dir, database, changed string) string {
	if changed == "journal" {
		return journalPath(dir, database)
	}
	return filepath.Join(dir, database+".gob")
}

// publishLocked makes p the database's published engine.
func (s *Store) publishLocked(database string, p *publishedEngine) {
	if s.published == nil {
		s.published = map[string]*publishedEngine{}
	}
	s.publishedCOWLocked(p)
	s.published[database] = p
	s.engines[database] = p.snap
	delete(s.reloadCause, database)
}

// forgetEngineLocked drops database's engine and its record, so the next
// access reloads from disk; cause, when set, is what that reload will name.
func (s *Store) forgetEngineLocked(database, cause string) {
	delete(s.engines, database)
	delete(s.published, database)
	if cause == "" {
		return
	}
	if s.reloadCause == nil {
		s.reloadCause = map[string]string{}
	}
	s.reloadCause[database] = cause
}
