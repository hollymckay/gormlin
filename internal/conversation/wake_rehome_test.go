package conversation

import (
	"context"

	"path/filepath"

	"sync"
	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// rehomeFixtureHolds marks, per test, a rehome fixture that a worker still runs in
// (leaveRehomeFixture). Its teardown is then skipped: the shared state is not reset
// and the directory is not removed under the live worker.
var rehomeFixtureHolds sync.Map // *testing.T -> *atomic.Bool

func rehomeFixture(t *testing.T) (*Store, seam.ConversationCoordinate, seam.ConversationCoordinate) {
	t.Helper()
	held := &atomic.Bool{}
	rehomeFixtureHolds.Store(t, held)
	t.Cleanup(func() { rehomeFixtureHolds.Delete(t) })
	oldFlight, oldFrames, oldSink := processFlight, frameStore, stateSink.Load()
	processFlight = &flightMemory{inbox: map[seam.OpaqueID]*inboxRecord{}, wakes: map[seam.OpaqueID]*wakeRecord{}}
	frameStore = &frameBook{byID: map[string][]seam.ConversationFrame{}, byKey: map[workFrameKey]seam.ConversationFrame{}}
	t.Cleanup(func() {
		if held.Load() {
			return
		}
		processFlight, frameStore = oldFlight, oldFrames
		stateSink.Store(oldSink)
	})
	root, h := openTestHomesKept(t, held.Load)
	s := NewStore(h, nil)
	if err := s.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	from, err := createRootWithTitleSource(context.Background(), "agent", "From", "manual")
	if err != nil {
		t.Fatal(err)
	}
	to, err := createRootWithTitleSource(context.Background(), "agent", "To", "manual")
	if err != nil {
		t.Fatal(err)
	}
	// The background record writers use the transcript directory; they finish
	// before the temporary directory is removed.
	t.Cleanup(func() {
		if held.Load() {
			return
		}
		claimSettleWG.Wait()
		discordSettleWG.Wait()
	})
	return s, from, to
}
