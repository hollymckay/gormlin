package jobfiles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// retainedListing is the folders one scan listed (each kind's active folder and archive folders) and their entries.
// placedIn counts the folders that list each id, compared without case so that a name the filesystem treats as
// the same file in both homes is checked as one.
type retainedListing struct {
	folders  []string
	homes    [][]os.DirEntry
	placedIn map[string]int
}

// listRetained lists kind's folders, or every kind's when kind is "".
func (s *Store) listRetained(ctx context.Context, kind string) (retainedListing, error) {
	out := retainedListing{placedIn: make(map[string]int)}
	kinds := []string{kind}
	if kind == "" {
		var err error
		if kinds, err = s.knownKinds(true); err != nil {
			return out, err
		}
	} else if checkKind(kind) != nil {
		return out, nil // a kind that names no folder has no jobs
	}
	for _, k := range kinds {
		out.folders = append(out.folders, s.kindHomes(k)...)
	}
	out.homes = make([][]os.DirEntry, len(out.folders))
	for i, folder := range out.folders {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		name, err := s.files.Path(folder)
		if err != nil {
			return out, err
		}
		dir, err := os.Open(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("open retained jobs inventory: %w", err)
		}
		entries, err := dir.ReadDir(-1)
		closeErr := dir.Close()
		if err != nil {
			return out, fmt.Errorf("read retained jobs inventory: %w", err)
		}
		if closeErr != nil {
			return out, fmt.Errorf("read retained jobs inventory: %w", closeErr)
		}
		out.homes[i] = entries
		for _, entry := range entries {
			if id, ok := strings.CutSuffix(entry.Name(), ".json"); ok && validID.MatchString(id) && !entry.IsDir() {
				out.placedIn[strings.ToLower(id)]++
			}
		}
	}
	return out, nil
}

// visitRetained visits every listed entry in listing order, home by home. checked, when not nil, names the reads of
// hot child files its caller already validated: those are answered from envelope and sequence alone, without a body
// (keptScanLocked), so the visitor gets a body only for a kept full read or for what this scan read itself.
func (s *Store) visitRetained(ctx context.Context, listing retainedListing, kind string, withArchive bool, checked func(id string, readSeq uint64) bool, visit func(RetainedEntry) error, counts *RetainedScanCounts) error {
	listed := make(map[string]struct{}, len(listing.placedIn))
	for i, folder := range listing.folders {
		archived := homeArchived(folder)
		for _, entry := range listing.homes[i] {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if !withArchive && archived {
				// Named, not opened: what other scans kept of it stays kept.
				if id, ok := strings.CutSuffix(name, ".json"); ok && validID.MatchString(id) && !entry.IsDir() {
					counts.ArchivedSkipped++
					listed[scanKey(folder, id)] = struct{}{}
				}
				continue
			}
			if !strings.HasSuffix(name, ".json") {
				if strings.HasSuffix(strings.ToLower(name), ".json") {
					if err := visit(RetainedEntry{Archived: archived, Problem: RetainedInvalidIdentity, Err: errors.New("retained job filename is not canonical")}); err != nil {
						return err
					}
				}
				continue
			}
			id := strings.TrimSuffix(name, ".json")
			if !validID.MatchString(id) || entry.IsDir() {
				if err := visit(RetainedEntry{Archived: archived, Problem: RetainedInvalidIdentity, Err: errors.New("retained job filename is invalid")}); err != nil {
					return err
				}
				continue
			}
			counts.Listed++
			listed[scanKey(folder, id)] = struct{}{}
			item, ok := s.resolveRetained(folder, id, entry, listing.placedIn[strings.ToLower(id)] > 1, kind, withArchive, checked, counts)
			if !ok {
				continue
			}
			// Offline indexes look up each job under its declared kind. Never
			// certify a misplaced envelope that those lookups would miss.
			if s.preparing && item.Problem == "" && item.Job.Kind != homeKind(folder) {
				return fmt.Errorf("job %s has kind %q but was found in %s", id, item.Job.Kind, folder)
			}
			if kind == "" || item.Job.Kind == kind {
				// The visitor owns its entry: detach a body kept by an earlier full read, and hand on unchanged one
				// this scan read (or one a checked read answered for without a body). The kept entry is never edited.
				if !unsharedScanBody(item) {
					item.Job.Body = append([]byte(nil), item.Job.Body...)
				}
			} else {
				item.Job.Body = nil
			}
			if err := visit(item); err != nil {
				return err
			}
		}
	}
	s.mu.Lock()
	s.pruneScannedLocked(listed, listing.folders)
	s.mu.Unlock()
	return nil
}

// unsharedScanBody is true when the entry's Body is no kept entry's array, so the visitor may keep the slice:
// ReadSeq 0 means this scan read the file and kept nothing of it, and a validation-only entry (validatedOnly) is
// kept with its envelope and sequence but no body, so only a full kept read still shares its body here.
func unsharedScanBody(item RetainedEntry) bool {
	return item.ReadSeq == 0 || item.validatedOnly
}

// resolveRetained answers one listed entry: from the envelope a scan kept when
// the file still has the identity it was read with, and otherwise by reading
// the file. The store lock is held only for the kept-entry check and the scan
// sequence number; the file is opened and read outside it (readRawEnvelope
// shares delete access, so a writer can still rename over it and the reader sees
// one whole version). A file written after `since` is noted in scanChanged and is
// not kept. A file of another kind than the scan asked for is read only for its
// envelope fields (the first few KB), however large its body is. checked, when
// not nil, names reads of hot child files its caller already validated: a kept
// entry is then answered for it without its body, and a read this scan keeps is
// kept for that answer alone (keepScanLocked). ok is false
// when the file is gone from both homes. A scan that does not read the archive (withArchive false) leaves a file that
// moved into the archive after it was listed unopened and counts it in counts.ArchivedSkipped.
func (s *Store) resolveRetained(folder, id string, listed os.DirEntry, bothHomes bool, kind string, withArchive bool, checked func(id string, readSeq uint64) bool, counts *RetainedScanCounts) (item RetainedEntry, ok bool) {
	var info fs.FileInfo
	if !bothHomes {
		info, _ = listed.Info()
	}
	heldFrom := time.Now()
	s.mu.Lock()
	if info != nil {
		if kept, found := s.keptScanLocked(folder, id, info, kind, checked); found {
			s.mu.Unlock()
			counts.Kept++
			counts.LockHeld += time.Since(heldFrom)
			return kept, true
		}
	}
	since := s.scanSeq
	s.mu.Unlock()
	counts.LockHeld += time.Since(heldFrom)
	raw := s.readRawEnvelope(folder, id, bothHomes, kind, false)
	if raw.gone && !bothHomes {
		// Moved between homes since the listing (archived, restored, or filed into its month): read it where it is now.
		other, _ := s.uniqueInKind(id, ".json", homeKind(folder))
		if other != "" && other != folder && homeArchived(other) && !withArchive {
			// It moved into the archive since the listing; this scan never opens archived envelopes.
			counts.ArchivedSkipped++
			return RetainedEntry{ID: id}, false
		}
		if other != "" && other != folder {
			if moved := s.readRawEnvelope(other, id, false, kind, false); !moved.gone {
				raw, folder, info = moved, other, nil // the listing's identity belongs to the other home
				counts.Moved++
			}
		}
	}
	if raw.gone {
		counts.Gone++
		return RetainedEntry{ID: id, Archived: homeArchived(folder)}, false
	}
	counts.Read++
	item = raw.decode(folder, id)
	heldFrom = time.Now()
	s.mu.Lock()
	if s.scanChanged[id] <= since && !s.keepScanLocked(folder, id, info, &item, checked != nil) { // not changed since the bytes were read
		counts.NotKept++
	}
	s.mu.Unlock()
	counts.LockHeld += time.Since(heldFrom)
	return item, true
}

// headerRead is how much of a file is read first to learn its envelope fields.
const headerRead = 16 << 10

// ErrHeaderUnrecognized is why a strict read stopped: the file is larger than the header read and its first bytes
// do not hold this job's id, kind and state, so it was not read whole.
var ErrHeaderUnrecognized = errors.New("the file does not start with a job envelope header")

// rawEnvelope is what was read of one file under the lock, before it is decoded.
type rawEnvelope struct {
	data       []byte // the whole file; empty when header is set
	header     Job    // the envelope fields, when the file is not of the kind asked for
	headerOnly bool
	both, gone bool
	err        error // the file could not be opened or read
}

// strictHeader refuses, instead of reading it whole, a file larger than the header read whose first bytes are not a job
// envelope header: a caller that reads files it has no reason to trust (the archive) must not pay for the whole of one.
// It takes no lock. The file is opened sharing delete (openExactEnvelope), so a concurrent move is not refused and a
// replace is never seen half-done; on Windows a replace-rename over the file IS refused while this handle is open,
// and the writer retries it for a bounded time (filestore replaceRetry), so the read delays that write, never fails it.
func (s *Store) readRawEnvelope(folder, id string, bothHomes bool, kind string, strictHeader bool) (raw rawEnvelope) {
	if bothHomes {
		return rawEnvelope{both: true}
	}
	abs, err := s.files.Path(folder + "/" + id + ".json")
	if err != nil {
		return rawEnvelope{err: err}
	}
	file, err := openExactEnvelope(abs)
	if errors.Is(err, os.ErrNotExist) {
		return rawEnvelope{gone: true}
	}
	if err != nil {
		return rawEnvelope{err: err}
	}
	defer file.Close()
	var prefix []byte
	if kind != "" {
		prefix = make([]byte, headerRead)
		n, readErr := io.ReadFull(file, prefix)
		prefix = prefix[:n]
		if readErr == nil { // more follows: the file is larger than the prefix
			header, hErr := readEnvelopeHeader(bytes.NewReader(prefix))
			known := hErr == nil && header.ID == id && header.State != "" && header.Kind != ""
			switch {
			case known && header.Kind != kind:
				return rawEnvelope{header: header, headerOnly: true}
			case !known && strictHeader:
				return rawEnvelope{err: fmt.Errorf("%s/%s.json: %w", folder, id, ErrHeaderUnrecognized)}
			}
		} else if readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return rawEnvelope{err: readErr}
		}
	}
	data, err := readWholeEnvelope(file, prefix)
	if err != nil {
		return rawEnvelope{err: err}
	}
	if err := filestore.CheckFileRead(folder+"/"+id+".json", int64(len(data))); err != nil {
		return rawEnvelope{err: err}
	}
	return rawEnvelope{data: data}
}

// decode turns what was read into the entry a scan reports, without any lock.
func (r rawEnvelope) decode(folder, id string) RetainedEntry {
	item := RetainedEntry{ID: id, Archived: homeArchived(folder)}
	switch {
	case r.both:
		item.Problem, item.Err = RetainedAmbiguous, errors.New("retained job exists in both homes")
	case r.err != nil:
		item.Problem, item.Err = RetainedUnreadable, fmt.Errorf("retained job cannot be read: %w", r.err)
	case r.headerOnly:
		item.Job, item.headerOnly = r.header, true
	default:
		if err := json.Unmarshal(r.data, &item.Job); err != nil {
			item.Job, item.Problem, item.Err = Job{}, RetainedUnreadable, fmt.Errorf("retained job cannot be read: decode %s/%s.json: %w", folder, id, err)
		} else if item.Job.ID != id || item.Job.Kind == "" || item.Job.State == "" {
			item.Job, item.Problem, item.Err = Job{}, RetainedInvalidEnvelope, errors.New("retained job envelope has invalid identity or state")
		}
	}
	return item
}
