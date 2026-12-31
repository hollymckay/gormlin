package jobfiles

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// ConfirmActiveReplacement syncs and verifies the exact prepared replacement.
// A mismatch is unknown, not evidence that a previous write had no effect.
// The caller must retain its owner fence through confirmation and publication.
// A pin is shared by wrappers of the same live in-process authority; it does
// not cover external writers or unproven aliases. This has the same file-sync
// guarantee as WriteJSON, not a stronger power-loss guarantee.
func (s *Store) ConfirmActiveReplacement(ctx context.Context, attempted Job) (confirmed bool, err error) {
	return s.confirmRetainedReplacement(ctx, attempted, false)
}

// ConfirmRetainedReplacement syncs the same frozen attempt at its explicit
// active or archived home. The caller must retain its original pin through
// confirmation and the short final projection guard.
func (s *Store) ConfirmRetainedReplacement(ctx context.Context, attempted Job, archived bool) (confirmed bool, err error) {
	return s.confirmRetainedReplacement(ctx, attempted, archived)
}

func (s *Store) confirmRetainedReplacement(ctx context.Context, attempted Job, archived bool) (confirmed bool, err error) {
	if attempted.ID == "" || attempted.Kind == "" || attempted.State == "" || attempted.UpdatedAt.IsZero() {
		return false, fmt.Errorf("job replacement attempt identity is incomplete")
	}
	finish, err := s.BeginOwnerOperation(ctx, attempted.ID)
	if err != nil {
		return false, err
	}
	defer finish()
	// Registered before the lock so it runs after the unlock: a log handler may list jobs.
	reconciled := false
	stage := "open"
	var openLockWait, syncElapsed, readback, verify, publishLockWait, indexUpdate time.Duration
	defer func() {
		if !reconciled && (err == nil || attempted.Kind != TrackedChildKind) {
			return
		}
		args := []any{"module", "jobs", "job_id", attempted.ID, "state", attempted.State, "archived", archived}
		if attempted.Kind == TrackedChildKind {
			args = append(args, "open_lock_wait_ms", openLockWait.Milliseconds(), "sync_ms", syncElapsed.Milliseconds(),
				"readback_ms", readback.Milliseconds(), "verify_ms", verify.Milliseconds(), "publish_lock_wait_ms", publishLockWait.Milliseconds(),
				"index_update_ms", indexUpdate.Milliseconds(), "confirmed", confirmed)
			if err != nil {
				s.log.Debug("jobs index entry reconciliation failed", append(args, "cause", stage, "index_updated", reconciled)...)
			}
		}
		if reconciled {
			s.log.Debug("jobs index entry reconciled", append(args, "effect", "only this entry was updated in the index and the active set; no rebuild")...)
		}
	}()
	mark := time.Now()
	s.mu.Lock()
	openLockWait = time.Since(mark)
	home, err := s.uniqueLocked(attempted.ID, ".json", attempted.Kind)
	if err != nil || home == "" || homeArchived(home) != archived || homeKind(home) != attempted.Kind {
		s.mu.Unlock()
		if err != nil {
			return false, err
		}
		return false, fmt.Errorf("job %s replacement placement is unavailable", attempted.ID)
	}
	wantedHome := home
	name, err := s.files.Path(wantedHome + "/" + attempted.ID + ".json")
	if err != nil {
		s.mu.Unlock()
		return false, err
	}
	file, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		s.mu.Unlock()
		return false, err
	}
	info, err := file.Stat()
	s.mu.Unlock()
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			confirmed, err = false, closeErr
			stage = "file_close"
		}
	}()
	if err != nil {
		return false, err
	}
	stage = "context_before_sync"
	if err = ctx.Err(); err != nil {
		return false, err
	}
	stage = "file_sync"
	mark = time.Now()
	err = file.Sync()
	syncElapsed = time.Since(mark)
	if err != nil {
		return false, fmt.Errorf("job %s replacement sync: %w", attempted.ID, err)
	}
	stage = "file_readback"
	mark = time.Now()
	data, err := io.ReadAll(io.LimitReader(file, filestore.ReadLimit()))
	readback = time.Since(mark)
	if err == nil {
		// Over the bound used to land here with a nil err, so the cause read "<nil>"; it now names the size refusal.
		err = filestore.CheckFileRead(wantedHome+"/"+attempted.ID+".json", int64(len(data)))
	}
	if err != nil {
		return false, fmt.Errorf("job %s replacement read is unavailable: %w", attempted.ID, err)
	}
	stage = "readback_decode"
	mark = time.Now()
	var observed Job
	if err = json.Unmarshal(data, &observed); err != nil {
		verify = time.Since(mark)
		return false, fmt.Errorf("job %s replacement is unreadable: %w", attempted.ID, err)
	}
	stage = "readback_compare"
	want, wantErr := json.Marshal(attempted)
	got, gotErr := json.Marshal(observed)
	same := wantErr == nil && gotErr == nil && bytes.Equal(want, got)
	verify = time.Since(mark)
	if !same {
		return false, fmt.Errorf("job %s replacement differs from the retained attempt", attempted.ID)
	}
	stage = "context_before_publish"
	if err = ctx.Err(); err != nil {
		return false, err
	}
	stage = "placement_recheck"
	mark = time.Now()
	s.mu.Lock()
	publishLockWait = time.Since(mark)
	defer s.mu.Unlock()
	home, err = s.uniqueLocked(attempted.ID, ".json", attempted.Kind)
	if err != nil || home != wantedHome {
		return false, fmt.Errorf("job %s replacement placement changed: %v", attempted.ID, err)
	}
	stage = "file_identity_recheck"
	current, err := os.Stat(name)
	if err != nil {
		return false, err
	}
	opened, err := file.Stat()
	if err != nil {
		return false, err
	}
	if !os.SameFile(info, current) || !os.SameFile(info, opened) || info.Size() != current.Size() || info.Size() != opened.Size() || !info.ModTime().Equal(current.ModTime()) || !info.ModTime().Equal(opened.ModTime()) {
		return false, fmt.Errorf("job %s replacement changed while syncing", attempted.ID)
	}
	// The bytes on disk equal the attempt (checked above), so this one id is
	// settled in place; every other entry of the index is untouched.
	mark = time.Now()
	if archived {
		s.indexArchivedLocked(attempted)
	} else {
		s.indexPutLocked(attempted)
	}
	indexUpdate = time.Since(mark)
	reconciled = true
	return true, nil
}
