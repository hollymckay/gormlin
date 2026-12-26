package dagcontrol_test

import (
	"testing"
)

func wantTurns(t *testing.T, r *turnRig, key string, count int) []turnSeen {
	t.Helper()
	turns := r.provider.seen(key)
	if len(turns) != count {
		t.Fatalf("task %s ran %d turns, want %d: %+v", key, len(turns), count, turns)
	}
	return turns
}
