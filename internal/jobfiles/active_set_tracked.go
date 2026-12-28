package jobfiles

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

// ListTrackedEnvelopes returns every job of a tracked kind (child), finished or
// not, oldest first, without bodies. It is answered from the saved set exactly
// as ListActiveEnvelopes is, so it does not read the jobs folder when the set's
// file is current. It lists what List(kind) lists (the active folder, not the
// archive). A kind that is not tracked is refused: the set does not hold its
// finished jobs.
func (s *Store) ListTrackedEnvelopes(kind string) ([]Job, error) {
	if !trackedKind(kind) {
		return nil, fmt.Errorf("jobs: kind %q is not tracked in the active set; use List", kind)
	}
	return s.listFromSet(kind, true)
}

// ListUnfinished returns every unfinished job of kind ("" for all kinds but the
// DAG replay kind), oldest first, each whole (with its Body): what List(kind)
// returns, minus the jobs that are done, failed or cancelled. Once the full
// index exists it is answered from the index, like List. Until then it is
// answered from the active set: the unfinished envelopes, each read by id, so
// a caller that needs only the unfinished jobs (the boot settle, the command
// recovery pass, the blocked-goal alerts) never causes the full build. A job
// that left the active jobs since it was listed is left out; a file that
// cannot be read is logged and left out, as the index build leaves it out.
func (s *Store) ListUnfinished(kind string) ([]Job, error) {
	s.mu.Lock()
	indexed := s.kindIndexedLocked(kind)
	s.mu.Unlock()
	if indexed {
		// Filter under the index lock and materialise only the entries that
		// survive it: listing every job first cloned (or decoded) every body
		// only to throw the finished ones away. Interrupted is not terminal, so
		// those jobs still come back here, as the active-set path returns them.
		snapshots, err := s.unfinishedSnapshots(kind)
		if err != nil {
			return nil, err
		}
		out := make([]Job, 0, len(snapshots))
		for _, snap := range snapshots {
			out = append(out, snap.Job())
		}
		return out, nil
	}
	envelopes, err := s.ListActiveEnvelopes(kind)
	if err != nil {
		return nil, err
	}
	out := make([]Job, 0, len(envelopes))
	for _, envelope := range envelopes {
		job, err := s.Read(envelope.ID)
		switch {
		case IsMissing(err):
		case err != nil:
			s.log.Error("job file unreadable", "module", "jobs", "file", EnvelopePath(envelope.Kind, envelope.ID, false), "error", err.Error(),
				"effect", "job skipped; it will not appear in Jobs")
		default:
			out = append(out, job)
		}
	}
	return out, nil
}

// ReadBodyHead reads one job file as a stream and returns the raw JSON of the
// body's leading fields named in keys. It stops at the first body field that is
// not named, so a job whose body is mostly a long tail (a child's captured
// results) is read only as far as its first fields, a small part of the file.
// The caller names the fields in the order the file's writer encodes them; a
// key that is not in the returned map was not found before the first other
// field, and the caller reads the whole job (Read) instead. Nothing is cached.
// It returns how many bytes of the file were consumed. A job that is not in
// the active folder satisfies IsMissing.
func (s *Store) ReadBodyHead(id string, keys ...string) (map[string]json.RawMessage, int64, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, 0, err
	}
	defer finish()
	if _, err := path(id); err != nil {
		return nil, 0, err
	}
	home, err := s.uniqueLocked(id, ".json", "")
	if err != nil {
		return nil, 0, err
	}
	if home == "" || homeArchived(home) {
		return nil, 0, &os.PathError{Op: "open", Path: id + ".json", Err: os.ErrNotExist}
	}
	name, err := s.files.Path(home + "/" + id + ".json")
	if err != nil {
		return nil, 0, err
	}
	// No store mutex: open sharing delete so a concurrent move is not refused (a replace retries: filestore replaceRetry).
	file, err := openExactEnvelope(name)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		wanted[key] = true
	}
	dec := json.NewDecoder(bufio.NewReaderSize(file, 64<<10))
	head, err := decodeBodyHead(dec, wanted)
	if err != nil {
		return nil, dec.InputOffset(), fmt.Errorf("jobs: job %s: %w", id, err)
	}
	return head, dec.InputOffset(), nil
}

func decodeBodyHead(dec *json.Decoder, wanted map[string]bool) (map[string]json.RawMessage, error) {
	head := make(map[string]json.RawMessage, len(wanted))
	if err := expectDelim(dec, '{'); err != nil {
		return nil, err
	}
	for dec.More() {
		key, err := nextKey(dec)
		if err != nil {
			return nil, err
		}
		if key != "body" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		if err := expectDelim(dec, '{'); err != nil {
			return head, nil // a body that is not an object has no leading fields
		}
		for dec.More() {
			field, err := nextKey(dec)
			if err != nil {
				return nil, err
			}
			if !wanted[field] {
				return head, nil
			}
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return nil, err
			}
			head[field] = raw
			if len(head) == len(wanted) {
				return head, nil
			}
		}
		return head, nil
	}
	return head, nil
}

func expectDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return fmt.Errorf("expected %q, found %v", want, tok)
	}
	return nil
}

func nextKey(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	key, ok := tok.(string)
	if !ok {
		return "", fmt.Errorf("expected a field name, found %v", tok)
	}
	return key, nil
}
