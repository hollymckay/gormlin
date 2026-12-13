package bridge

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type rosterLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *rosterLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *rosterLogBuffer) count(msg string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), `"msg":"`+msg+`"`)
}

// goneRosterHome is a data home with n children of one parent turn, each with its chat and its assignment job,
// served by a real conversation Store through the real roster route, as the Board reads it.
type goneRosterHome struct {
	root   string
	homes  *homes.Homes
	store  *conversation.Store
	router *Router
	ch     *fakePageChannel
	deps   Deps
	logs   *rosterLogBuffer
}

func newGoneRosterHome(t *testing.T, n int) *goneRosterHome {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	files, err := conversation.NewTranscriptFiles(filepath.Join(root, "transcripts"))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 25, 22, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("gone-child-%d", i)
		child := seam.OpaqueID(id + "-chat")
		if err = files.AppendFact(ctx, string(child), "meta", conversation.ConversationMeta{Title: "chat " + id, Revision: 1, RootID: string(child)}); err != nil {
			t.Fatal(err)
		}
		admission := seam.ChildAdmission{WorkOriginID: seam.OpaqueID(id), OperationID: seam.OpaqueID(id + "-op"),
			Child:    seam.ConversationCoordinate{ConversationID: child, StandingAgentID: "worker-agent"},
			Producer: seam.WorkProducerIdentity{Kind: conversation.MessageWorkProducerKind, ResourceID: "parent-turn", PrincipalID: "operator", StandingAgentID: "parent-agent", ConversationID: "parent"},
			Source:   seam.ConversationCoordinate{ConversationID: "parent", StandingAgentID: "parent-agent"}, ProducerRevision: 1, CreatedAt: base.Add(time.Duration(i) * time.Second)}
		body, _ := json.Marshal(map[string]any{"admission": admission, "command": map[string]any{"title": "task " + id}})
		if err = h.Jobs.Write(jobfiles.Job{ID: id, Kind: "child", State: jobfiles.StateDone, CreatedAt: admission.CreatedAt, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	logs := &rosterLogBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	store := conversation.NewStore(h, log)
	if err = store.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	lanes := NewLanes(nil)
	t.Cleanup(func() { lanes.Close(context.Background()) })
	ch := &fakePageChannel{}
	return &goneRosterHome{root: root, homes: h, store: store, ch: ch, logs: logs, router: &Router{ch: ch, log: log},
		deps: Deps{Endpoint: &seam.SurfaceEndpoint{PrincipalID: "operator"}, Lanes: lanes, WorkerRoster: store}}
}

// chatFiles are the chat's transcript and its saved summary, wherever the transcript files keep them.
func (g *goneRosterHome) chatFiles(t *testing.T, i int) []string {
	t.Helper()
	name := "gen-" + hex.EncodeToString([]byte(fmt.Sprintf("gone-child-%d-chat", i)))
	var out []string
	_ = filepath.Walk(filepath.Join(g.root, "transcripts"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasPrefix(info.Name(), name+".") {
			out = append(out, path)
		}
		return nil
	})
	if len(out) == 0 {
		t.Fatalf("no transcript files for child %d", i)
	}
	return out
}

// read sends one roster query, as the Board does, and returns the page or the error reply.
func (g *goneRosterHome) read(t *testing.T, cursor string, limit int) (seam.WorkerRosterPage, *errorPayload) {
	t.Helper()
	before := len(g.ch.snapshot())
	corr := fmt.Sprintf("roster-%d", before)
	g.router.handle(string(KindQuery), rawEnvelope(t, seam.WorkerRosterSchema, corr, seam.WorkerRosterRequest{Cursor: cursor, Limit: limit}), g.deps)
	waitForPosts(t, g.ch, before+1)
	switch posted := g.ch.snapshot()[before].payload.(type) {
	case errorPayload:
		return seam.WorkerRosterPage{}, &posted
	case outboundPayload:
		page, ok := posted.Inner.(seam.WorkerRosterPage)
		if !ok {
			t.Fatalf("roster reply carries %T", posted.Inner)
		}
		return page, nil
	default:
		t.Fatalf("unexpected reply %T", posted)
	}
	return seam.WorkerRosterPage{}, nil
}

// readAll reads every page; it stops at the first error reply and returns the rows read before it.
func (g *goneRosterHome) readAll(t *testing.T, limit int) (map[seam.OpaqueID]seam.WorkerRosterRow, *errorPayload) {
	t.Helper()
	rows := map[seam.OpaqueID]seam.WorkerRosterRow{}
	cursor := ""
	for {
		page, failed := g.read(t, cursor, limit)
		if failed != nil {
			return rows, failed
		}
		for _, row := range page.Rows {
			rows[row.WorkOriginID] = row
		}
		if page.NextCursor == "" {
			return rows, nil
		}
		cursor = page.NextCursor
	}
}

// A child whose chat a person deleted stays on the roster, shown from its job record and marked as having no
// chat; the page holding it and every other page serve, and the host says so once (gormlin_bugs:290).
func TestWorkerRosterRouteServesChildWhoseChatWasDeleted(t *testing.T) {
	g := newGoneRosterHome(t, 5)
	for _, path := range g.chatFiles(t, 2) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for pass := 0; pass < 2; pass++ {
		rows, failed := g.readAll(t, 2)
		if failed != nil {
			t.Fatalf("pass %d: roster reply error %s: %s", pass, failed.Error.Code, failed.Error.Message)
		}
		if len(rows) != 5 {
			t.Fatalf("pass %d: %d rows, want 5", pass, len(rows))
		}
		for origin, row := range rows {
			gone := origin == "gone-child-2"
			if row.ChatGone != gone || (gone && row.Title != "task gone-child-2") || (!gone && row.Title != "chat "+string(origin)) {
				t.Fatalf("pass %d: row %s chat_gone=%v title=%q", pass, origin, row.ChatGone, row.Title)
			}
		}
	}
	if got := g.logs.count("conversation: worker roster child chat is gone"); got != 1 {
		t.Fatalf("the gone chat was logged %d times over two full reads, want once", got)
	}
	if got := g.logs.count("worker roster read failed"); got != 0 {
		t.Fatalf("%d roster read failures logged", got)
	}
}

type rosterReadErrorFake struct{ err error }

func (f rosterReadErrorFake) ReadWorkerRoster(context.Context, seam.OpaqueID, seam.OpaqueID, string, int) (seam.WorkerRosterPage, error) {
	return seam.WorkerRosterPage{}, f.err
}

// A roster read that fails on a missing conversation is reported with the typed error's own code and refusal,
// never as the route being unavailable (gormlin_bugs:290 showed ERR-ROUTE-UNAVAILABLE for a deleted chat).
func TestWorkerRosterRouteReportsMissingConversationAsMissing(t *testing.T) {
	g := newGoneRosterHome(t, 0)
	g.deps.WorkerRoster = rosterReadErrorFake{err: fmt.Errorf("roster page: %w", seam.TypedError{Code: seam.CodeConversationMissing,
		Message: "A chat this worker list names has no saved transcript.", UnderlyingCause: seam.UnderlyingCause{Type: "conversation_missing"}})}
	_, failed := g.read(t, "", 50)
	if failed == nil || failed.Payload.Code != seam.CodeConversationMissing || failed.Payload.CauseType != seam.RefusalTargetNotFound {
		t.Fatalf("missing conversation reported as %+v", failed)
	}
}

// A chat whose lines cannot be read is read the way a session is: each bad line is skipped and logged with
// its cause, and every page still serves. A chat with no readable line has nothing to show, so its row is
// the worker's own.
func TestWorkerRosterRouteServesAChatWithUnreadableLines(t *testing.T) {
	g := newGoneRosterHome(t, 4)
	for _, path := range g.chatFiles(t, 0) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	transcript := filepath.Join(g.root, "transcripts", "gen-"+hex.EncodeToString([]byte("gone-child-0-chat"))+".jsonl")
	if err := os.WriteFile(transcript, []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, failed := g.read(t, "", 2)
	if failed != nil || len(first.Rows) != 2 || first.NextCursor == "" {
		t.Fatalf("the page before the unreadable chat: %+v %+v", first, failed)
	}
	second, failed := g.read(t, first.NextCursor, 2)
	if failed != nil || len(second.Rows) != 2 {
		t.Fatalf("the page holding the chat with an unreadable line: %+v %+v", second, failed)
	}
}
