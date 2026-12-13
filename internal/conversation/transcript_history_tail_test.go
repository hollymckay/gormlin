package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// tailFixture writes a transcript through the real append path: a root fact,
// n completed turns (the third carries working turns with a long tool result),
// then two failed turns that never committed a pair. It returns the root so a
// second, cold TranscriptFiles can read the same file with no parsed state.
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

func tailColdFiles(t *testing.T, root string) *TranscriptFiles {
	t.Helper()
	files, err := NewTranscriptFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func groupIDs(s historySnapshot) []string {
	var ids []string
	for _, g := range s.groups {
		ids = append(ids, fmt.Sprintf("%s@%d", g.line.EntryID[:8], g.position))
	}
	return ids
}

// The index and the parsed transcript must choose the same groups, cursors,
// coordinate and pending frames, page after page.
func TestTailHistoryMatchesParsedHistory(t *testing.T) {
	const id = "tail-parity"
	root, parsedFiles := tailFixture(t, id, 6, 100, 1)
	attachment := seam.ConversationAttachment{ConversationID: id, AttachmentID: "att"}
	frames := []seam.ConversationFrame{{OperationID: "op-2"}, {OperationID: "live"}, {OperationID: "failed-0"}}
	ctx := WithHistoryLimit(context.Background(), 3)
	cold := tailColdFiles(t, root)

	want, err := parsedFiles.captureHistory(ctx, attachment, historyCursor{}, frames, false)
	if err != nil || want.read.source != "parse" {
		t.Fatalf("parsed capture: %v source %q", err, want.read.source)
	}
	got, err := cold.captureHistory(ctx, attachment, historyCursor{}, frames, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.read.source != "tail" || got.read.decodedLines == 0 {
		t.Fatalf("cold read was not served from the index: %+v", got.read)
	}
	if cold.openState(id) != nil {
		t.Fatal("the index read parsed the transcript into memory")
	}
	for page := 0; ; page++ {
		if fmt.Sprint(groupIDs(got)) != fmt.Sprint(groupIDs(want)) || got.next != want.next || got.base != want.base {
			t.Fatalf("page %d differs:\n tail  %v next %+v\n parse %v next %+v", page, groupIDs(got), got.next, groupIDs(want), want.next)
		}
		if got.coordinate != want.coordinate || len(got.pending) != len(want.pending) {
			t.Fatalf("page %d coordinate/pending differ: %+v %d vs %+v %d", page, got.coordinate, len(got.pending), want.coordinate, len(want.pending))
		}
		for i := range got.groups {
			if got.groups[i].pair[1].EntryID != want.groups[i].pair[1].EntryID || got.groups[i].admission.EntryID != want.groups[i].admission.EntryID {
				t.Fatalf("page %d group %d bodies differ", page, i)
			}
		}
		if got.next.BeforeLine == 0 {
			if page < 2 {
				t.Fatalf("only %d pages; the fixture should span several", page+1)
			}
			return
		}
		if want, err = parsedFiles.captureHistory(ctx, attachment, want.next, nil, false); err != nil {
			t.Fatal(err)
		}
		if got, err = cold.captureHistory(ctx, attachment, got.next, nil, false); err != nil {
			t.Fatal(err)
		}
		if got.read.source != "tail" {
			t.Fatalf("older page parsed the transcript: %+v", got.read)
		}
	}
}


// Every line's envelope, read from its leading bytes, says what a full decode says.
func TestLineIndexEnvelopesMatchFullDecode(t *testing.T) {
	const id = "tail-envelope"
	root, _ := tailFixture(t, id, 3, 50, 1)
	file, err := os.Open(root + string(os.PathSeparator) + transcriptFileName(id))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	transcriptID, _ := TranscriptID(id)
	ix, declined, err := buildLineIndex(file, id, transcriptID)
	if err != nil || declined != "" {
		t.Fatalf("index: %q %v", declined, err)
	}
	state, err := loadTranscriptFile(root+string(os.PathSeparator)+transcriptFileName(id), id, transcriptID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ix.lines) != len(state.ordered) {
		t.Fatalf("index has %d lines, the load %d", len(ix.lines), len(state.ordered))
	}
	for i, line := range state.ordered {
		env := ix.lines[i]
		messageID := ""
		if line.Message != nil {
			messageID = line.Message.MessageID
		}
		if env.entryID != line.EntryID || env.kind != line.Kind || env.op != line.OperationID || env.role != line.Role ||
			env.gen != line.ConversationGeneration || env.fact != line.Fact || env.messageID != messageID {
			t.Fatalf("line %d envelope %+v != decoded %+v", i+1, env, line)
		}
	}
}

// Long tool results are shortened with a marker, the duplicate Response is
// dropped, the byte cap shortens the page and names where the older one starts,
// and the expand read returns the same item whole.
func TestHistoryPageShortensAndExpands(t *testing.T) {
	const id = "tail-trim"
	root, _ := tailFixture(t, id, 6, 20<<10, 40)
	cold := tailColdFiles(t, root)
	attachment := seam.ConversationAttachment{ConversationID: id, AttachmentID: "att"}
	snapshot, err := cold.captureHistory(context.Background(), attachment, historyCursor{}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{log: slog.Default()}
	page, err := store.historyPage(attachment.ConversationID, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(page)
	if len(raw) > historyPageBytes+historyPageBytes/2 || len(page.Items) == 0 || len(page.Items) >= len(snapshot.groups)+1 {
		t.Fatalf("page is %d bytes with %d items of %d selected groups", len(raw), len(page.Items), len(snapshot.groups))
	}
	if page.OlderCursor == "" {
		t.Fatal("a shortened page names no older cursor")
	}
	cursor, err := decodeHistoryCursor(page.OlderCursor)
	if err != nil {
		t.Fatal(err)
	}
	if want := snapshot.groups[len(snapshot.groups)-len(page.Items)].position; cursor.BeforeLine != want {
		t.Fatalf("older cursor starts before line %d, want %d", cursor.BeforeLine, want)
	}
	var entry *seam.TranscriptEntry
	for _, item := range page.Items {
		for i := range item.Entries {
			entry = &item.Entries[i]
			if entry.Response != nil {
				t.Fatal("an entry drawn from its working turns still carries Response")
			}
		}
	}
	result := entry.WorkingTurns.Turns[1].Content.Blocks[1].ToolResult
	text := result.Content.Blocks[0].Text
	if len(text) != historyResultPreviewBytes || !strings.Contains(string(result.Metadata), historyTruncatedKey) ||
		!strings.Contains(result.Content.Blocks[len(result.Content.Blocks)-1].Text, "Output shortened") {
		t.Fatalf("result not shortened with a marker: %d bytes, metadata %s", len(text), result.Metadata)
	}

	var withEntry seam.ConversationHistoryItem
	for _, item := range page.Items {
		if len(item.Entries) > 0 {
			withEntry = item
		}
	}
	expanded, err := cold.captureHistoryEntry(context.Background(), attachment, withEntry.EntryID)
	if err != nil {
		t.Fatal(err)
	}
	expanded.full = true
	whole, err := store.historyPage(attachment.ConversationID, expanded)
	if err != nil || len(whole.Items) != 1 || whole.OlderCursor != "" {
		t.Fatalf("expand page: %d items, cursor %q, %v", len(whole.Items), whole.OlderCursor, err)
	}
	full := whole.Items[0].Entries[0].WorkingTurns.Turns[1].Content.Blocks[1].ToolResult
	if got := full.Content.Blocks[0].Text; len(got) != 20<<10 || strings.Contains(string(full.Metadata), historyTruncatedKey) {
		t.Fatalf("expanded result is %d bytes, metadata %s", len(got), full.Metadata)
	}
	if _, err := cold.captureHistoryEntry(context.Background(), attachment, "no-such-entry"); err == nil {
		t.Fatal("an unknown entry id was served")
	}
}
