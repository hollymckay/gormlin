package palace

// journal_checkpoint_offlock.go — folding a journal into its snapshot without
// holding the Store lock while the snapshot is encoded (gormlin_bugs:580 cost 3).
//
// Triggers: wal_size, in the background after an append leaves the journal
// past checkpointWALLimit; index_run_end, in the background when an index
// run's worker ends and the journal holds a state frame
// (foldAfterIndexRunLocked); and close (store_close_checkpoint.go). The
// whole-state commits keep their on-lock checkpoint (checkpointJournalLocked):
// create, catalog, copy_forward, citation_repair, maintenance_repair, agents,
// answer_import, and a state commit no frame can carry. Graph link and unlink
// are frames since gormlin_bugs:582 (journal_graph_frames.go).
//
// A published engine is immutable, so encoding it needs no lock; writers keep
// appending meanwhile. Only the swap takes the lock: it renames the new
// snapshot (at sequence S) into place and rewrites the journal as a header
// based on it plus the frames appended during the encode, copied byte for
// byte. If anything but plain appends happened meanwhile (an on-lock
// checkpoint, a reload, a change from outside) the swap is abandoned and
// nothing changes. The encoded engine has its old embedding receipts dropped
// (journal_checkpoint_trim.go). Every crash point leaves a pair that reopen
// replays exactly:
//
//	before the rename       old snapshot + whole journal (the new one is a .tmp)
//	after the rename        new snapshot at S + old journal; frames up to S are
//	                        skipped by sequence, the later ones replay
//	after the journal swap  new snapshot + header at S + the carried frames

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// checkpointWALFloor and a quarter of the snapshot bound a journal. A
// checkpoint writes the snapshot once, so letting the journal grow to a
// quarter of it keeps the bytes written per byte appended at 5 or less at any
// size, and bounds the extra replay at open to a quarter of the snapshot's
// decode. The floor keeps a small database from checkpointing every few dozen
// embeds (one 1024-dimension embed frame is about 10 KiB).
const checkpointWALFloor int64 = 16 << 20

func checkpointWALLimit(snapshotBytes, floor int64) int64 {
	if floor <= 0 {
		floor = checkpointWALFloor
	}
	if limit := snapshotBytes / 4; limit > floor {
		return limit
	}
	return floor
}

// checkpointState is the Store's background checkpoints; its maps and flag
// are guarded by Store.mu. A database whose checkpoint failed waits
// checkpointRetryDelay before the next one, so a full disk is not re-encoded
// on every append.
type checkpointState struct {
	wg         sync.WaitGroup
	inFlight   map[string]bool
	retryAfter map[string]time.Time
	closing    bool
	// Test seams, set before use and nil/zero in the product: floor replaces
	// checkpointWALFloor; hook runs at each off-lock checkpoint stage
	// (encoded, renamed, journal_swapped) and can fail it there; appendFault
	// can cut a journal append short (journal_append_published.go).
	floor       int64
	hook        func(stage, database string) error
	appendFault func(database, action string, appended []byte) []byte
}

const checkpointRetryDelay = time.Minute

// maybeCheckpointLocked starts a background checkpoint of database when its
// journal is past its limit and none is running. Called after every append.
func (s *Store) maybeCheckpointLocked(database string) {
	p := s.checkpointablePublishedLocked(database)
	if p == nil {
		return
	}
	limit := checkpointWALLimit(p.digests.snapshotBytes, s.ckpt.floor)
	if p.digests.journalBytes <= limit {
		return
	}
	s.startCheckpointLocked(database, "wal_size", p, limit)
}

// foldAfterIndexRunLocked starts a background checkpoint of database when its
// journal holds a state frame and none is running. An index run's worker
// calls it once as it ends, whatever the end: an index run writes its
// embeddings as state frames, and a run that ends under the wal_size limit
// leaves them in the journal. Close folds that journal too, but a large
// snapshot outlasts the host's shutdown budget, so without this a database
// whose snapshot encode takes longer than that budget keeps its state frames
// for good: every open replays them, and the wave 2 build refuses it
// (store_close_checkpoint.go). The cost is one snapshot write per run that
// ended under the limit.
func (s *Store) foldAfterIndexRunLocked(database string) {
	p := s.checkpointablePublishedLocked(database)
	if p == nil || p.stateFrames == 0 {
		return
	}
	s.startCheckpointLocked(database, "index_run_end", p, checkpointWALLimit(p.digests.snapshotBytes, s.ckpt.floor))
}

// checkpointablePublishedLocked is database's published record when a
// background checkpoint may start now: it has a journal, Close has not begun,
// none is running, and no failed one is waiting out its retry delay.
func (s *Store) checkpointablePublishedLocked(database string) *publishedEngine {
	p := s.published[database]
	if p == nil || !p.digests.journal || s.ckpt.closing || s.ckpt.inFlight[database] || time.Now().Before(s.ckpt.retryAfter[database]) {
		return nil
	}
	return p
}

func (s *Store) startCheckpointLocked(database, trigger string, p *publishedEngine, limit int64) {
	if s.ckpt.inFlight == nil {
		s.ckpt.inFlight = map[string]bool{}
	}
	s.ckpt.inFlight[database] = true
	s.ckpt.wg.Add(1)
	if s.log != nil {
		s.log.Debug("palace checkpoint scheduled", "module", "palace", "operation", "checkpoint", "database", database,
			"trigger", trigger, "wal_bytes", p.digests.journalBytes, "wal_limit", limit, "snapshot_bytes", p.digests.snapshotBytes,
			"journal_state_frames", p.stateFrames)
	}
	go func() {
		defer s.ckpt.wg.Done()
		err := s.checkpointOffLock(database, trigger) // logged where it ends
		s.mu.Lock()
		delete(s.ckpt.inFlight, database)
		if err != nil {
			if s.ckpt.retryAfter == nil {
				s.ckpt.retryAfter = map[string]time.Time{}
			}
			s.ckpt.retryAfter[database] = time.Now().Add(checkpointRetryDelay)
		}
		s.mu.Unlock()
	}()
}

// checkpointStart is what the encode captured: the published record it
// encodes, its journal's base sequence, and the receipt trim of its engine.
type checkpointStart struct {
	p    *publishedEngine
	base uint64
	trim checkpointTrim
}

// checkpointOffLock folds database's journal into a new snapshot. nil means
// committed, nothing to fold, or abandoned (each logged); an error is a failed
// file operation, logged as ERROR with what it left on disk.
func (s *Store) checkpointOffLock(database, trigger string) error {
	started := time.Now()
	start, skip, err := s.checkpointCapture(database)
	if err != nil || skip != "" {
		if err != nil {
			s.checkpointFailed(database, trigger, true, err, "the snapshot and the whole journal as they were")
		} else if s.log != nil {
			s.log.Debug("palace checkpoint skipped", "module", "palace", "operation", "checkpoint", "database", database,
				"trigger", trigger, "cause", skip)
		}
		return err
	}
	tmp := checkpointTempPath(s.dir, database, start.p.snap.AppliedWALSequence)
	start.trim = trimCheckpointEngine(start.p.snap)
	digests, err := encodeSnapshotFile(tmp, start.trim.snap)
	encoded := time.Since(started)
	if err == nil && s.ckpt.hook != nil {
		err = s.ckpt.hook("encoded", database)
	}
	if err != nil {
		s.checkpointTempLeft(database, trigger, tmp, removeCheckpointTemp(tmp))
		s.checkpointFailed(database, trigger, true, err, "the old snapshot and the whole journal, still valid")
		return err
	}
	return s.checkpointSwap(database, trigger, start, tmp, digests, encoded, started)
}

func (s *Store) checkpointCapture(database string) (checkpointStart, string, error) {
	hold := s.lockFor("checkpoint_capture", database)
	defer hold.unlock()
	p, _, err := s.publishedLocked(database)
	if err != nil {
		return checkpointStart{}, "", err
	}
	if !p.digests.journal || p.snap.PersistenceLineageID == "" {
		return checkpointStart{}, "no_journal", nil
	}
	h, err := readJournalHeader(journalPath(s.dir, database))
	if err != nil {
		return checkpointStart{}, "", err
	}
	if h.LineageID != p.snap.PersistenceLineageID || h.BaseSequence > p.snap.AppliedWALSequence {
		return checkpointStart{}, "", errors.New("palace: checkpoint journal identity or sequence mismatch")
	}
	if h.BaseSequence == p.snap.AppliedWALSequence {
		return checkpointStart{}, "nothing_to_fold", nil
	}
	return checkpointStart{p: p, base: h.BaseSequence}, "", nil
}

// checkpointSwap puts the encoded snapshot in place and rebases the journal on
// it, under the lock, if only appends happened since start.
func (s *Store) checkpointSwap(database, trigger string, start checkpointStart, tmp string, digests engineDigests, encoded time.Duration, started time.Time) error {
	hold := s.lockFor("checkpoint_swap", database)
	p, abandon := s.published[database], ""
	switch {
	case p == nil || s.engines[database] != p.snap:
		abandon = "engine_unrecorded"
	case p.chain != start.p.chain:
		abandon = "journal_rewritten"
	case s.appendablePublishedLocked(database, p.snap) == nil:
		abandon = "files_changed"
	}
	if abandon != "" {
		held := hold.unlock()
		s.checkpointTempLeft(database, trigger, tmp, removeCheckpointTemp(tmp))
		if s.log != nil {
			s.log.Info("palace checkpoint abandoned", "module", "palace", "operation", "checkpoint", "database", database,
				"trigger", trigger, "cause", abandon, "encode_ms", encoded.Milliseconds(), "lock_hold_ms", held.Milliseconds(),
				"effect", "nothing changed on disk; the next append past the limit tries again")
		}
		return nil
	}
	seq, walPath := start.p.snap.AppliedWALSequence, journalPath(s.dir, database)
	newWAL, frames, err := rebasedJournal(walPath, database, start.p, p, digests.snapshotDigest())
	if err == nil {
		if clash, found := start.trim.pinClash(frames); found { // the trim would move a pinned cohort
			held := hold.unlock()
			s.checkpointTempLeft(database, trigger, tmp, removeCheckpointTemp(tmp))
			s.checkpointPinAbandoned(database, trigger, seq, clash, len(frames), encoded, held)
			return nil
		}
		err = os.Rename(tmp, filepath.Join(s.dir, database+".gob"))
	}
	if err != nil {
		hold.unlock()
		s.checkpointTempLeft(database, trigger, tmp, removeCheckpointTemp(tmp))
		s.checkpointFailed(database, trigger, true, err, "the old snapshot and the whole journal, still valid")
		return err
	}
	if s.ckpt.hook != nil {
		err = s.ckpt.hook("renamed", database)
	}
	if err == nil {
		err = syncStoreDir(s.dir)
	}
	if err == nil {
		err = atomicWriteSync(walPath, newWAL)
	}
	if err != nil {
		s.forgetEngineLocked(database, "checkpoint_journal_reset_failed")
		s.databaseWritten(database)
		hold.unlock()
		s.checkpointFailed(database, trigger, true, err, fmt.Sprintf("the new snapshot at sequence %d and the old journal, "+
			"whose frames up to it are skipped on replay; the engine reloads from disk on next access", seq),
			"new_snapshot_receipts_dropped", start.trim.dropped) // the snapshot on disk is already trimmed
		return err
	}
	after := start.trim.publishAfter(p.snap, frames) // what the new snapshot plus the carried frames replay to
	files, err := statEngineFiles(s.dir, database)
	if err == nil {
		err = digests.setJournal(newWAL, true)
	}
	if err != nil {
		s.forgetEngineLocked(database, "record_failed")
		if s.log != nil {
			s.log.Warn("palace engine not recorded after its checkpoint; the next access reloads it", "module", "palace",
				"operation", "engine_record", "database", database, "error", err)
		}
	} else {
		next := newPublishedEngine(after, files, digests)
		next.order, next.stateFrames = p.order, countStateFrames(frames)
		s.publishLocked(database, next)
	}
	s.databaseWritten(database)
	held := hold.unlock()
	s.checkpointCommitted(checkpointReceipt{database: database, trigger: trigger, sequence: seq,
		foldedFrames: int(seq - start.base), carriedFrames: len(frames), walBytes: p.digests.journalBytes,
		walBytesAfter: int64(len(newWAL)), snapshotBytes: digests.snapshotBytes, snapshotPrior: start.p.digests.snapshotBytes,
		encode: encoded, lockHold: held, total: time.Since(started), offLock: true})
	s.checkpointTrimmed(database, trigger, seq, start.trim, after)
	if s.ckpt.hook != nil {
		_ = s.ckpt.hook("journal_swapped", database)
	}
	return nil
}

// rebasedJournal is the journal based on the snapshot of from (whose SHA-256
// is snapshotDigest) carrying the frames appended between from and to, read
// from disk as they were written, and those frames. It checks that they parse
// and end exactly at to's sequence.
func rebasedJournal(walPath, database string, from, to *publishedEngine, snapshotDigest string) ([]byte, []journalFrame, error) {
	offset, end := from.digests.journalBytes, to.digests.journalBytes
	if end < offset {
		return nil, nil, errors.New("palace: journal shrank during the checkpoint")
	}
	header, err := encodeJournalHeader(journalHeader{Version: journalVersion, Database: database,
		LineageID: from.snap.PersistenceLineageID, BaseSnapshotDigest: snapshotDigest, BaseSequence: from.snap.AppliedWALSequence})
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(walPath)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	out := make([]byte, len(header), len(header)+int(end-offset))
	copy(out, header)
	out = out[:len(header)+int(end-offset)]
	if _, err := f.ReadAt(out[len(header):], offset); err != nil && !(errors.Is(err, io.EOF) && end == offset) {
		return nil, nil, err
	}
	_, frames, highest, validEnd, err := parseJournal(out)
	if err == nil && (highest != to.snap.AppliedWALSequence || validEnd != len(out)) {
		err = errors.New("palace: carried journal frames do not end at the published sequence")
	}
	return out, frames, err
}
