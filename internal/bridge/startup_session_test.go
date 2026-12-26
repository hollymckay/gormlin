package bridge

import (
	"context"
	"fmt"
	"testing"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/diaghost"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Regression for losing a valid startup backlog at the bounded-lane join, and
// for keeping the early owners independent of it. A read that cannot run yet is
// kept and answered after Publish; it is not answered early and not dropped.
func TestStartupSessionQueuesReadsAndKeepsEarlyOwnersLive(t *testing.T) {
	page := &startupPage{}
	lanes := NewLanes(nil)
	defer func() { _ = lanes.Close(context.Background()) }()
	host := diaghost.New(diag.NewRing(), "session", "")
	windowCalls := 0
	gate := AttachStartup(page, StartupDeps{Lanes: lanes, HostDiagnostics: host,
		WindowControl: func(string) (string, error) { windowCalls++; return "maximized", nil }})
	for i := 0; i < 128; i++ {
		page.invoke("query", rawEnvelope(t, SchemaTranscriptLoad, fmt.Sprintf("queued-%03d", i), map[string]any{"conversation_id": "conv"}))
	}
	if gate.Depth() != 128 || len(page.snapshot()) != 0 {
		t.Fatal("valid reads were not retained before readiness")
	}
	page.invoke("query", rawEnvelope(t, SchemaHostDiagnostics, "early-diagnostics", map[string]any{}))
	page.invoke("command", rawEnvelope(t, SchemaWindowControl, "early-window", map[string]any{"action": WindowActionMaximize}))
	waitStartup(t, page, 2)
	if windowCalls != 1 || gate.Depth() != 128 {
		t.Fatal("early owners did not stay independent of startup work")
	}
	normal := startupNormalDeps(lanes, &fakeAuthority{})
	normal.Store = &fakeStore{transcripts: map[seam.OpaqueID]seam.Transcript{"conv": {Conversation: seam.Conversation{ConversationID: "conv"}}}}
	normal.HostDiagnostics = host
	if _, err := gate.Publish(normal); err != nil {
		t.Fatal(err)
	}
	posts := waitStartup(t, page, 130)
	delivered := map[string]bool{}
	for _, post := range posts {
		view := decodeReply(t, post)
		if post.kind != "reply" {
			t.Fatalf("startup request ended as %s for %s", post.kind, view.Corr)
		}
		if delivered[view.Corr] {
			t.Fatalf("duplicate reply for %s", view.Corr)
		}
		delivered[view.Corr] = true
	}
	for i := 0; i < 128; i++ {
		if !delivered[fmt.Sprintf("queued-%03d", i)] {
			t.Fatal("queued request lost")
		}
	}
	if page.registrations != 1 {
		t.Fatal("page handler was registered more than once")
	}
	if gate.Depth() != 0 {
		t.Fatalf("queue not empty after Publish: %d", gate.Depth())
	}
	gate.Close()
}
