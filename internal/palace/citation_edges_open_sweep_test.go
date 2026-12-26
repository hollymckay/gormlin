package palace

import (
	"testing"
	"time"
)

// waitOpenSweep waits for s's Open-time citation sweep; a test that reads
// engines, the catalog or the files right after Open needs it ended.
func waitOpenSweep(t testing.TB, s *Store) {
	t.Helper()
	select {
	case <-s.citeOpenSwept:
	case <-time.After(30 * time.Second):
		t.Fatal("Open's citation sweep did not end within 30s")
	}
}
