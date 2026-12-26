package managedbroker

import (
	"io"
	"log/slog"

	"testing"
)

// These are construction checks for the shared wire/ownership contract. They
// neither launch a native process nor qualify actual provider behavior.
func ownershipFixture() *broker {
	c := &Coordinator{log: slog.New(slog.NewTextHandler(io.Discard, nil)), changed: make(chan struct{})}
	return &broker{owner: c, participants: make(map[*Participant]bool), threads: make(map[string]*Participant),
		fences: make(map[string]bool), tombstones: make(map[turnKey]bool), pendingTurns: make(map[string]*Participant), rejections: make(chan rejection, 128)}
}
func participantFixture(t *testing.T, b *broker, s Spec) *Participant {
	t.Helper()
	p, err := b.attachLocked(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
