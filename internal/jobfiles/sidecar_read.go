package jobfiles

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// Read and decode outside the Jobs mutex. A move can rename the open
// share-delete handle, so it still yields one complete version. A replace
// on Windows must wait for the handle to close. Only the open and read
// share the job's sidecar gate with WriteSidecar. JSON decoding can overlap
// a subsequent write.
//
// A placement that comes back "this job has no envelope", or the open's not-exist, is a move's gap unless the job's
// placement generation was still and unchanged across the look (placement_generation.go): the gap is between the
// two renames, so both the placement and the open can land in it. ReadRetained has the same rule; the read that
// straddled a move looks again and only a settled read says the job or the sidecar is not there.
func (s *Store) readSidecarUnlocked(id, ext string, v any) (err error) {
	started := time.Now()
	var wait, held, read, decode time.Duration
	attempts, size := 0, 0
	defer func() {
		s.sidecarReadReceipt(id, ext, attempts, size, wait, held, read, decode, time.Since(started), err)
	}()
	var rel string
	var data []byte
	for {
		attempts++
		before := s.placementWord(id)
		// No jobs-home mutex: the placement is stats and the kind/month maps (read_offlock.go). wait and held stay 0.
		rel, err = s.sidecarPath(id, ext)
		if err == nil {
			if hook := sidecarPlacementLookHook; hook != nil {
				hook()
			}
			readFrom := time.Now()
			gate := &s.sidecarHandles[placementStripe(id)]
			gate.RLock()
			data, err = s.readSidecarFile(rel)
			gate.RUnlock()
			read += time.Since(readFrom)
		}
		if err == nil {
			break
		}
		if !placementUnsettled(err) {
			return err // an unreadable folder, or a path this root refuses: no second look changes it
		}
		// Loaded past both the placement and the open, never between them.
		if placementStill(before) && before == s.placementWord(id) {
			return err // a still placement's own answer: the job or the sidecar is not there
		}
		if attempts >= readLooks {
			return s.placementKeptMoving(id, s.placementKind(id, ""), err)
		}
	}
	size = len(data)
	decodeFrom := time.Now()
	err = json.Unmarshal(data, v)
	decode = time.Since(decodeFrom)
	if err != nil {
		return fmt.Errorf("decode %s: %w", rel, err)
	}
	return nil
}

// readSidecarFile reads rel whole through a handle that shares delete, bounded like every filestore read.
func (s *Store) readSidecarFile(rel string) ([]byte, error) {
	abs, err := s.files.Path(rel)
	if err != nil {
		return nil, err
	}
	file, err := openExactEnvelope(abs)
	if err != nil {
		return nil, err
	}
	return readAndCloseSidecar(file, rel)
}

func readAndCloseSidecar(file io.ReadCloser, rel string) (data []byte, err error) {
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			closeErr = fmt.Errorf("close %s: %w", rel, closeErr)
			if err == nil {
				err = closeErr
			} else {
				err = errors.Join(err, closeErr)
			}
		}
	}()
	data, err = io.ReadAll(io.LimitReader(file, filestore.ReadLimit()))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", rel, err)
	}
	if err := filestore.CheckFileRead(rel, int64(len(data))); err != nil {
		return nil, err
	}
	return data, nil
}

// sidecarReadReceipt records one ReadSidecar: how long it waited for and held the jobs-home mutex (placement only),
// how long the file read and the decode took outside it, how many placements it needed (2 = the file moved or is
// absent), and the outcome. Debug when the wait passed lockSlow, the call took lockNoted or more, needed a second
// placement, or failed.
func (s *Store) sidecarReadReceipt(id, ext string, attempts, size int, wait, held, read, decode, elapsed time.Duration, err error) {
	attrs := []any{"module", "jobs", "job_id", id, "ext", ext, "caller", callerOutsideJobfiles(), "attempts", attempts, "bytes", size,
		"lock_wait_us", wait.Microseconds(), "lock_held_us", held.Microseconds(), "read_us", read.Microseconds(),
		"decode_us", decode.Microseconds(), "elapsed_us", elapsed.Microseconds(), "ok", err == nil}
	if err != nil {
		attrs = append(attrs, "cause", err.Error(), "missing", errors.Is(err, os.ErrNotExist))
	}
	if wait > lockSlow || elapsed >= lockNoted || attempts > 1 || err != nil {
		s.log.Debug("job sidecar read", attrs...)
	}
}
