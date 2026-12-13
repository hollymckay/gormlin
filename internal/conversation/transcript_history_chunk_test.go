package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// tailFixture writes a transcript through the real append path: a root fact,
// n completed turns (each carries working turns with toolCalls tool results of
// longResult bytes), then two failed turns that never committed a pair. It
// returns the root so a second, cold TranscriptFiles can read the same file
// with nothing loaded.
func tailFixture(t *testing.T, id string, n, longResult, toolCalls int) (string, *TranscriptFiles) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	files, err := NewTranscriptFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, id, factRoot, ConversationRoot{StandingAgentID: "agent"}); err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, id, factHead, makeHead(id, "root", 0, "", time.Now())); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= n; i++ {
		appendFixtureTurn(t, files, id, i, longResult, toolCalls)
	}
	for i := 0; i < 2; i++ {
		op := fmt.Sprintf("failed-%d", i)
		if _, err := files.AppendAdmission(ctx, id, op, int64(n), json.RawMessage(`{"state":"accepted"}`), seam.AcceptedOrigin{Kind: "local-gui"}); err != nil {
			t.Fatal(err)
		}
		if _, err := files.AppendResult(ctx, id, op, int64(n), json.RawMessage(`{"outcome":"failed"}`), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	return root, files
}

func appendFixtureTurn(t *testing.T, files *TranscriptFiles, id string, i, longResult, toolCalls int) {
	t.Helper()
	ctx := context.Background()
	op := fmt.Sprintf("op-%d", i)
	if _, err := files.AppendAdmission(ctx, id, op, int64(i), json.RawMessage(`{"state":"accepted"}`), seam.AcceptedOrigin{Kind: "local-gui"}); err != nil {
		t.Fatal(err)
	}
	var blocks []seam.ContentBlock
	for k := 1; k <= toolCalls; k++ {
		call := fmt.Sprintf("call-%d", k)
		blocks = append(blocks,
			seam.ContentBlock{Type: seam.ContentBlockToolUse, ToolCall: &seam.ToolCall{ID: seam.OpaqueID(call), Name: "fs", Arguments: json.RawMessage(`{"action":"read","path":"a"}`)}},
			seam.ContentBlock{Type: seam.ContentBlockToolResult, ToolResult: &seam.ToolResult{ToolCallID: seam.OpaqueID(call), Content: seam.TextContent(strings.Repeat("x", longResult))}})
	}
	blocks = append(blocks, seam.ContentBlock{Type: seam.ContentBlockText, Text: "done " + op})
	working := &seam.WorkingTurnSequence{Turns: []seam.WorkingTurn{
		{Sequence: 0, Role: seam.WorkingTurnUser, Content: seam.TextContent("hello")},
		{Sequence: 1, Role: seam.WorkingTurnAssistant, Content: seam.Content{Blocks: blocks}},
	}}
	for _, role := range []string{"user", "assistant"} {
		m := Message{MessageID: op + "-" + role, ConversationID: id, Content: json.RawMessage(`{"blocks":[{"type":"text","text":"saved"}]}`), WorkingTurns: working}
		if _, _, err := files.AppendMessage(ctx, m, int64(i), role, op); err != nil {
			t.Fatal(err)
		}
	}
	result, err := json.Marshal(seam.Result{Envelope: seam.Envelope{OperationID: seam.OpaqueID(op)}, ConversationID: seam.OpaqueID(id),
		MessageID: seam.OpaqueID(op + "-user"), ConversationHeadID: seam.OpaqueID(op + "-head"), ConversationGeneration: i,
		Outcome: seam.OutcomeCompleted, WorkingTurns: working})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := files.AppendResult(ctx, id, op, int64(i), result, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func tailColdFiles(t *testing.T, root string) *TranscriptFiles {
	t.Helper()
	files, err := NewTranscriptFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// History pages read back from the end of the file: every group once,
// newest page first, and no page reads the whole file.
func TestHistoryPagesReadBackFromTheEnd(t *testing.T) {
	const id = "chunk-pages"
	root, _ := tailFixture(t, id, 40, 60<<10, 1)
	files := tailColdFiles(t, root)
	path, _, _ := files.path(id)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var pages [][]historyGroup
	before := int64(0)
	for page := 0; page < 50; page++ {
		groups, older, read, err := files.readHistoryPage(ctx, id, before, 5)
		if err != nil {
			t.Fatal(err)
		}
		if read.decodedBytes >= info.Size() {
			t.Fatalf("page %d read %d bytes of a %d byte file", page, read.decodedBytes, info.Size())
		}
		pages = append(pages, groups)
		if older == 0 {
			break
		}
		if older >= before && before != 0 {
			t.Fatalf("page %d older cursor %d does not move back from %d", page, older, before)
		}
		before = older
	}
	var got []string
	for i := len(pages) - 1; i >= 0; i-- {
		for _, group := range pages[i] {
			got = append(got, group.line.OperationID)
		}
	}
	var want []string
	for i := 1; i <= 40; i++ {
		want = append(want, fmt.Sprintf("op-%d", i))
	}
	want = append(want, "failed-0", "failed-1")
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("groups oldest first =\n%v\nwant\n%v", got, want)
	}
	if len(pages[0]) != 5 || pages[0][len(pages[0])-1].line.OperationID != "failed-1" {
		t.Fatalf("first page = %d groups ending %q", len(pages[0]), pages[0][len(pages[0])-1].line.OperationID)
	}
	if pages[0][0].pair[0].Message == nil {
		t.Fatal("a completed turn on the first page has no message pair")
	}
}

// A context floor bounds the read window, and the facts written before it
// that say what the conversation is now (its title) are carried past it.
func TestContextFloorBoundsTheWindowAndCarriesStickyFacts(t *testing.T) {
	const id = "chunk-floor"
	ctx := context.Background()
	root, files := tailFixture(t, id, 10, 200<<10, 1)
	if err := files.AppendFact(ctx, id, factMeta, ConversationMeta{Title: "Renamed", TitleSource: "explicit", Revision: 2}); err != nil {
		t.Fatal(err)
	}
	for i := 11; i <= 20; i++ {
		appendFixtureTurn(t, files, id, i, 200<<10, 1)
	}
	if err := files.appendContextFloor(ctx, id, 18, "checkpoint-1"); err != nil {
		t.Fatal(err)
	}
	appendFixtureTurn(t, files, id, 21, 200<<10, 1)

	cold := tailColdFiles(t, root)
	path, transcriptID, _ := cold.path(id)
	info, _ := os.Stat(path)
	state, read, err := cold.readTranscriptWindow(ctx, path, id, transcriptID)
	if err != nil {
		t.Fatal(err)
	}
	if read >= info.Size()/2 {
		t.Fatalf("window read %d bytes of a %d byte file", read, info.Size())
	}
	for _, line := range state.ordered {
		if line.Kind == "message" && line.ConversationGeneration < 18 {
			t.Fatalf("window holds generation %d, below the floor", line.ConversationGeneration)
		}
	}
	var meta ConversationMeta
	if found, err := cold.ReadFact(ctx, id, factMeta, &meta); err != nil || !found || meta.Title != "Renamed" {
		t.Fatalf("meta after the floor = %+v found=%v err=%v", meta, found, err)
	}
}

// A floor written before floors carried the sticky facts gets them read back
// once and written after it with a marker; a second open reads no further.
func TestOlderFloorGetsStickyFactsOnce(t *testing.T) {
	const id = "chunk-older-floor"
	ctx := context.Background()
	root, files := tailFixture(t, id, 6, 10<<10, 1)
	if err := files.AppendFact(ctx, id, modelChoiceFactName, json.RawMessage(`{"model":"picked"}`)); err != nil {
		t.Fatal(err)
	}
	for i := 7; i <= 12; i++ {
		appendFixtureTurn(t, files, id, i, 10<<10, 1)
	}
	// The floor as older builds wrote it: no carried facts after it.
	if err := files.AppendFact(ctx, id, factContextFloor, contextFloorFact{CoveredGeneration: 11, At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	countMarkers := func() int {
		path, _, _ := files.path(id)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(raw), `"fact":"`+factStickyCarried+`"`)
	}
	for open := 1; open <= 2; open++ {
		cold := tailColdFiles(t, root)
		var choice json.RawMessage
		if found, err := cold.ReadFact(ctx, id, modelChoiceFactName, &choice); err != nil || !found || string(choice) != `{"model":"picked"}` {
			t.Fatalf("open %d: model choice = %s found=%v err=%v", open, choice, found, err)
		}
		if got := countMarkers(); got != 1 {
			t.Fatalf("open %d: %d carried markers, want 1", open, got)
		}
	}
}
