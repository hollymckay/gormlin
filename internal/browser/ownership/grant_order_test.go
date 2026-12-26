package ownership

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func actorAt(op seam.OpaqueID, accepted time.Time) seam.BrowserActor {
	return seam.BrowserActor{OperationID: op, ConversationID: "conv-1", StandingAgentID: "agent-1", AcceptedAt: accepted}
}

// gormlin_bugs:264: Allow agent is ordered against the person's messages by a
// sequence. Work accepted with a wall time before the grant (a clock step
// back) is admitted when its message is new; the work the grant did not cover
// stays refused until the person sends a new message.
func TestAllowAgentOrdersBySequenceNotClock(t *testing.T) {
	a, _ := newWatchedAuthority(t)
	endpoint := seam.SurfaceEndpoint{EndpointID: "endpoint-1"}
	if err := a.Control("take_wheel", endpoint); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Acquire(context.Background(), actorAt("op-1", time.Now().UTC()), "msg-1", make(chan struct{})); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("acquire while revoked: %v", err)
	}
	if err := a.Control("allow_agent", endpoint); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Acquire(context.Background(), actorAt("op-1", time.Now().UTC()), "msg-1", make(chan struct{})); err == nil || !strings.Contains(err.Error(), "Allow agent") {
		t.Fatalf("same message after the grant: %v", err)
	}
	past := time.Now().UTC().Add(-time.Hour)
	if _, err := a.Acquire(context.Background(), actorAt("op-2", past), "msg-2", make(chan struct{})); err != nil {
		t.Fatalf("new message accepted at an earlier wall time was refused: %v", err)
	}
}
