package palace

import (
	"context"
	"testing"
)

// A requeue that fails must leave the retry timer armed, or embeddings stop
// until a restart (gormlin_bugs:579). A Store with no catalog fails every requeue.
func TestAutoRetryRearmsWhenRequeueFails(t *testing.T) {
	s := newIndexService(context.Background(), &Store{})
	s.fireAutoRetry("notes")
	s.mu.Lock()
	r := s.autoRetry["notes"]
	armed := r != nil && r.timer != nil
	if armed {
		r.timer.Stop()
	}
	s.mu.Unlock()
	if !armed {
		t.Fatal("no retry timer is armed after the requeue failed")
	}
}
