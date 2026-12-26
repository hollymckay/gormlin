package jobfiles

import (
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// Jeff, 2026-11-29: 'reads waiting on a mutex is a smell, only writes should'. Every exact read returns while another
// holder has the jobs-home mutex, which a read that took it could not.
func TestExactReadsDoNotWaitOnTheJobsHomeMutex(t *testing.T) {
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := New(files, nil)
	if err := s.Write(Job{ID: "cmd-1", Kind: "command", State: StateDone, Title: "go vet"}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSidecar("cmd-1", ReviewExt, map[string]int{"n": 1}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock() // a writer is in the middle of something
	done := make(chan error, 1)
	go func() {
		if job, archived, err := s.ReadRetained("cmd-1"); err != nil || archived || job.Title != "go vet" {
			done <- err
			return
		}
		if _, err := s.Read("cmd-1"); err != nil {
			done <- err
			return
		}
		if _, _, err := s.ReadRetainedKindExact("command", "cmd-1"); err != nil {
			done <- err
			return
		}
		var review map[string]int
		done <- s.ReadSidecar("cmd-1", ReviewExt, &review)
	}()
	select {
	case err := <-done:
		s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		s.mu.Unlock()
		t.Fatal("an exact read waited for the jobs-home mutex")
	}
}

// The certificate must cover the open, not only the placement. This read places cmd-5 in its active folder, then a
// real archive move begins and renames the envelope away, so the open fails with NotExist while the job sits in the
// archive. A certificate taken between the placement and the open calls that failure still and reports the job
// missing (gormlin_bugs:350); one taken after the open sees the move and looks again.
func TestAMoveBetweenPlacementAndOpenIsNotAMissingJob(t *testing.T) {
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := New(files, nil)
	if err := s.Write(Job{ID: "cmd-5", Kind: "command", State: StateDone, Title: "filed"}); err != nil {
		t.Fatal(err)
	}
	moved, moveErr := false, error(nil)
	placementLookHook = func() { // the first look's placement found cmd-5 active; file it before the open
		if moved {
			return
		}
		moved = true
		moveErr = s.Archive("cmd-5")
	}
	defer func() { placementLookHook = nil }()
	job, archived, err := s.ReadRetained("cmd-5")
	if !moved {
		t.Fatal("the move never ran: the test did not enter the placement-to-open window")
	}
	if moveErr != nil {
		t.Fatalf("the move in the placement-to-open window failed: %v", moveErr)
	}
	if err != nil || !archived || job.Title != "filed" {
		t.Fatalf("ReadRetained across a move between placement and open: %+v archived=%v err=%v", job, archived, err)
	}
}
