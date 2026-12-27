package jobfiles

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// ReadRetainedKind is ReadRetained for a caller that wants the body of one kind only. A job of another kind that
// is larger than the header read (headerRead) comes back with its envelope fields and no Body, read from the
// first few KB of its file however large the body is; hasBody says which. A file larger than that whose first
// bytes are not a job's envelope header is refused with ErrHeaderUnrecognized, never read whole.
// A job of the kind asked for, or any small file, is read whole. The archived flag is the home the file was found in.
//
// The jobs-home mutex is held only to learn which folder holds the file (two stats in kind's folders when the job
// is of that kind, a stat per kind folder otherwise). The file itself is opened and read outside it, sharing
// delete, so thousands of these reads in a row (the archive warm-up) never make another reader or a control write
// wait behind a disk read. Sharing delete lets a concurrent archive move rename the file, but on Windows a write
// that replaces the file is still refused while this read's handle is open (a replace-rename over an open file
// fails even when every handle shares delete): the writer retries the rename for a bounded time and logs that it
// waited (filestore replaceRetry), so this read can delay a write of the same job by a few milliseconds but not
// fail it. Nothing is remembered here: the callers keep what they decode (the command jobs' archived records, a
// child's status), so a body cache here only held a second copy. Each call logs lock_wait_us (waiting for the mutex)
// and lock_held_us (holding it) separately: Debug when the call took 5 ms or more (lockNoted), the wait passed
// 50 ms (lockSlow), or it failed.
func (s *Store) ReadRetainedKind(id, kind string) (job Job, archived, hasBody bool, err error) {
	finish, err := s.beginUse()
	if err != nil {
		return Job{}, false, false, err
	}
	defer finish()
	if _, err := path(id); err != nil {
		return Job{}, false, false, err
	}
	started := time.Now()
	var wait, held time.Duration
	defer func() {
		elapsed := time.Since(started)
		if wait > lockSlow || elapsed >= lockNoted || err != nil {
			s.log.Debug("retained job read", "module", "jobs", "job_id", id, "kind", kind, "archived", archived,
				"lock_wait_us", wait.Microseconds(), "lock_held_us", held.Microseconds(), "elapsed_us", elapsed.Microseconds(), "ok", err == nil)
		}
	}()
	for attempt := 0; ; attempt++ {
		asked := time.Now()
		s.mu.Lock()
		got := time.Now()
		wait += got.Sub(asked)
		folder, ferr := s.jobFolderLocked(id, kind)
		held += time.Since(got)
		s.mu.Unlock()
		if ferr != nil {
			return Job{}, false, false, ferr
		}
		raw := s.readRawEnvelope(folder, id, false, kind, true)
		if raw.gone && attempt == 0 {
			continue // moved between the placement check and the read: look again
		}
		job, hasBody, err = s.decodeRetainedKind(folder, id, raw)
		if err != nil {
			return Job{}, false, false, err
		}
		return job, homeArchived(folder), hasBody, nil
	}
}

// decodeRetainedKind turns the raw read of ReadRetainedKind into the job it returns.
func (s *Store) decodeRetainedKind(folder, id string, raw rawEnvelope) (job Job, hasBody bool, err error) {
	switch {
	case raw.gone:
		return Job{}, false, fmt.Errorf("job %s: %w", id, os.ErrNotExist)
	case raw.err != nil:
		return Job{}, false, raw.err
	case raw.headerOnly:
		return raw.header, false, nil
	}
	if err := json.Unmarshal(raw.data, &job); err != nil {
		return Job{}, false, fmt.Errorf("decode %s/%s.json: %w", folder, id, err)
	}
	if job.ID != id || job.Kind == "" || job.State == "" {
		return Job{}, false, fmt.Errorf("job %s has an invalid envelope", id)
	}
	return job, true, nil
}
