package jobfiles

import (
	"errors"
	"fmt"

	"sync"
	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// A sidecar read that runs while its job is archived and unarchived over and over must find the sidecar every
// time. The read used to learn the placement under the jobs-home mutex and open the file outside it, retrying once
// on "not found"; a job that moved away and back across the two tries made the read say an existing sidecar was
// missing (seen on Windows CI in TestWindowsSidecarReadRacesReplaceAndMove, and on Linux under this loop). The
// placement-generation check now detects moves across placement and open, retries unsettled reads, and keeps the
// file read outside the jobs-home mutex.
func TestSidecarReadNeverMissesAMovingJob(t *testing.T) {
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := New(files, nil)
	// Cleanups run last-registered first: the readers stop and are joined, then the store closes, then TempDir
	// removes the directory. Both are cleanups so they run when a move fails the test too.
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close the jobs store before the temporary directory is removed: %v", err)
		}
	})
	if err := s.Write(Job{ID: "moving", Kind: "dag", State: StateDone}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSidecar("moving", ReviewExt, map[string]int{"revision": 1}); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var reads atomic.Int64
	missed := make(chan error, 1)
	var wg sync.WaitGroup
	t.Cleanup(func() {
		stop.Store(true)
		wg.Wait()
	})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				var got map[string]int
				reads.Add(1)
				if err := s.ReadSidecar("moving", ReviewExt, &got); err != nil {
					if errors.Is(err, ErrPlacementKeptMoving) {
						return // bounded off-lock reads may exhaust their looks during continuous moves
					}
					select {
					case missed <- err:
					default:
					}
					return
				}
				if got["revision"] != 1 {
					select {
					case missed <- fmt.Errorf("read revision = %d, want 1", got["revision"]):
					default:
					}
					return
				}
			}
		}()
	}
	for range 1000 {
		if err := s.Archive("moving"); err != nil {
			t.Fatal(err)
		}
		if err := s.Unarchive("moving"); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait() // the cleanup above stops and joins them again, a no-op by then
	select {
	case err := <-missed:
		t.Fatalf("a read of a job that only moved failed: %v", err)
	default:
	}
	if reads.Load() == 0 {
		t.Fatal("no read ran while the job moved")
	}
	var settled map[string]int
	if err := s.ReadSidecar("moving", ReviewExt, &settled); err != nil {
		t.Fatalf("settled sidecar read failed after movement stopped: %v", err)
	}
	if settled["revision"] != 1 {
		t.Fatalf("settled read revision = %d, want 1", settled["revision"])
	}
}
