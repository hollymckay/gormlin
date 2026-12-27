package dagcontrol_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// gormlin_bugs:428: the result of a command a stopped worker had left running
// started a paid turn in its chat. It waits for the person's next message, and
// from that message's turn on a result starts a turn as in any chat.
func TestStoppedTaskStartsNoTurnForAJobResult(t *testing.T) {
	swept := make(chan seam.OpaqueID, 8)
	r := openTurnRig(t, t.TempDir(), map[string][]reply{"play": {{wait: make(chan struct{})}, {text: "It ended."}, {text: "So did this."}}}, func(r *turnRig) {
		r.sweep = func(_ context.Context, attempt seam.OpaqueID) error { swept <- attempt; return nil }
	})
	id := r.submit(seam.DAGTaskSpec{Key: "play"})
	r.until("the worker's turn", func() bool { return len(r.provider.seen("play")) == 1 })
	r.cancel(id, "play")
	r.until("the cancelled task", func() bool { return r.task(id, "play").State == "cancelled" })
	if got, want := <-swept, r.task(id, "play").Attempts[0].AttemptID; got != want {
		t.Fatalf("the commands of attempt %q were stopped, want %q", got, want)
	}

	worker, err := r.conversations.ReadConversationCoordinate(r.ctx, r.worker("play").ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	producer, err := r.conversations.NewWorkProducer(r.ctx, seam.WorkProducerIdentity{Kind: conversation.MessageWorkProducerKind, ResourceID: seam.NewOpaqueID(),
		PrincipalID: r.endpoint.PrincipalID, StandingAgentID: worker.StandingAgentID, ConversationID: worker.ConversationID},
		func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	commandEnded := func(text string) {
		if _, err := r.conversations.AdmitInboxWake(r.ctx, producer, seam.WakeCreateCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: 1, InboxOrigin: seam.InboxOriginJob,
			Source: worker, Destination: worker, RouteModel: r.route, ExpectedConfigRevision: r.configuration.Current().Revision, Input: seam.TextContent(text)}); err != nil {
			t.Fatal(err)
		}
	}
	commandEnded("COMMAND ENDED")
	time.Sleep(time.Second)
	wantTurns(t, r, "play", 1)

	r.steer("play", "WHAT DID IT SAY?")
	r.until("the person's turn", func() bool { return len(r.provider.seen("play")) == 2 })
	if input := r.provider.seen("play")[1].input; !strings.Contains(input, "COMMAND ENDED") || !strings.Contains(input, "WHAT DID IT SAY?") {
		t.Fatalf("the person's turn opened with %q", input)
	}

	commandEnded("SECOND COMMAND ENDED")
	r.until("the turn for the second result", func() bool { return len(r.provider.seen("play")) == 3 })
	if input := r.provider.seen("play")[2].input; !strings.Contains(input, "SECOND COMMAND ENDED") {
		t.Fatalf("the turn for the second result opened with %q", input)
	}
}
