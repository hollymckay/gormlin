package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/message"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ---- fakes ----

type postedMessage struct {
	kind    string
	payload any
}

type fakePageChannel struct {
	mu      sync.Mutex
	handler func(kind string, raw json.RawMessage)
	posts   []postedMessage
}

func (f *fakePageChannel) PostToPage(_ seam.ModuleName, kind string, payload any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, postedMessage{kind: kind, payload: payload})
	return nil
}

func (f *fakePageChannel) OnPageMessage(handler func(kind string, raw json.RawMessage)) {
	f.handler = handler
}

func (f *fakePageChannel) invoke(kind string, raw json.RawMessage) {
	f.handler(kind, raw)
}

func (f *fakePageChannel) snapshot() []postedMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]postedMessage, len(f.posts))
	copy(out, f.posts)
	return out
}

type fakeAuthority struct {
	sendFunc   func(ctx context.Context, cmd seam.SendCommand, sink message.Sink) (seam.Accepted, error)
	cancelFunc func(ctx context.Context, target seam.OpaqueID) (seam.CancelOutcome, error)
	diagFunc   func(ctx context.Context) (seam.DiagnosticSnapshot, error)
}

func (f *fakeAuthority) Send(ctx context.Context, cmd seam.SendCommand, sink message.Sink) (seam.Accepted, error) {
	return f.sendFunc(ctx, cmd, sink)
}
func (f *fakeAuthority) Cancel(ctx context.Context, target seam.OpaqueID) (seam.CancelOutcome, error) {
	return f.cancelFunc(ctx, target)
}
func (f *fakeAuthority) Diagnostic(ctx context.Context) (seam.DiagnosticSnapshot, error) {
	return f.diagFunc(ctx)
}

type fakeStore struct {
	standing     seam.Conversation
	ensureCalled bool
	transcripts  map[seam.OpaqueID]seam.Transcript
}

func (f *fakeStore) LoadTranscript(ctx context.Context, id seam.OpaqueID) (seam.Transcript, error) {
	t, ok := f.transcripts[id]
	if !ok {
		return seam.Transcript{}, fmt.Errorf("fakeStore: no transcript for %s", id)
	}
	return t, nil
}
func (f *fakeStore) EnsureStandingMain(ctx context.Context) (seam.Conversation, error) {
	f.ensureCalled = true
	return f.standing, nil
}
func (f *fakeStore) CommitCompleted(ctx context.Context, res seam.Result, rec seam.Receipt, input seam.Content) (seam.Commit, error) {
	return seam.Commit{}, nil
}
func (f *fakeStore) CommitPartial(ctx context.Context, res seam.Result, rec seam.Receipt, input seam.Content) (seam.Commit, error) {
	return seam.Commit{}, nil
}
func (f *fakeStore) RecordReceipt(ctx context.Context, rec seam.Receipt) error { return nil }

// rawEnvelope builds the wire bytes Decode expects: schema_version,
// correlation_id, and an inner payload.
func rawEnvelope(t *testing.T, schema, corr string, payload any) json.RawMessage {
	t.Helper()
	inner, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal inner payload: %v", err)
	}
	b, err := json.Marshal(map[string]any{
		"schema_version": schema,
		"correlation_id": corr,
		"payload":        json.RawMessage(inner),
	})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return b
}

// waitForPosts polls until ch has at least n posted messages or times out.
// Lane jobs run asynchronously (Lanes.Submit dispatches to a goroutine), so a
// signal closed mid-job (e.g. right after the authority call returns, before
// the reply is posted) is not sufficient synchronization; poll the actual
// observable side effect instead.
func waitForPosts(t *testing.T, ch *fakePageChannel, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(ch.snapshot()) >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d posts, got %d", n, len(ch.snapshot()))
}

// ---- tests ----
