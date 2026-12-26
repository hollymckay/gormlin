package conversation

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A data root the size of a long-used profile: 1,000 job files of about 36 KB
// on average (200 of them child assignments spread over five parents) and 76
// transcripts of about 220 MB together. Everything is generated here and
// written straight to disk, so the store first meets it as it would after a
// restart.
const (
	profileChildJobs    = 200
	profileOtherJobs    = 800
	profileTranscripts  = 76
	profileChildConvs   = 20
	profileParentOwners = 5
)

func profileConversationID(i int) string { return fmt.Sprintf("pconv-%03d", i) }

// writeProfileTranscript writes one conversation: its root, title and empty
// head, then turns committed as the store commits them (admission, user and
// assistant bodies, the result that publishes the pair).
func writeProfileTranscript(t *testing.T, dir string, i, turns int, start time.Time) int64 {
	t.Helper()
	conversation := profileConversationID(i)
	transcriptID, err := TranscriptID(conversation)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "gen-"+strings.TrimPrefix(transcriptID, "gen:")+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	out := bufio.NewWriterSize(file, 1<<20)
	var written int64
	put := func(line transcriptFileLine) {
		line.Version, line.ConversationID, line.TranscriptID = transcriptFileVersion, conversation, transcriptID
		raw, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		n, err := out.Write(append(raw, '\n'))
		if err != nil {
			t.Fatal(err)
		}
		written += int64(n)
	}
	agent := StandingAgentID
	if i >= profileTranscripts-profileChildConvs {
		agent = "child-agent"
	}
	fact := func(name string, value any, at time.Time) {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		put(transcriptFileLine{EntryID: newUUID(), Kind: factKinds, Fact: name, At: at, Value: raw})
	}
	fact(factRoot, ConversationRoot{StandingAgentID: agent, CreatedAt: start}, start)
	fact(factMeta, ConversationMeta{Title: "Conversation " + conversation, TitleSource: "preserved", Revision: 1, RootID: conversation}, start)
	fact(factHead, Head{ConversationID: conversation, HeadID: "head-0-" + conversation, Generation: 0, CommittedAt: start}, start)
	answer := strings.Repeat("The change builds; the page shows the new row and the log names the read. ", 240)
	question := strings.Repeat("Please look at the roster read and say what it costs. ", 25)
	for g := int64(1); g <= int64(turns); g++ {
		at := start.Add(time.Duration(g) * time.Minute)
		op := fmt.Sprintf("op-%s-%d", conversation, g)
		accepted, _ := json.Marshal(map[string]any{"operation_id": op, "input": map[string]any{"blocks": []any{map[string]string{"type": "text", "text": question}}}})
		put(transcriptFileLine{EntryID: newUUID(), Kind: "admission", OperationID: op, ConversationGeneration: g - 1, At: at, Accepted: accepted})
		userID := fmt.Sprintf("msg-u-%s-%d", conversation, g)
		for _, body := range []struct{ role, id, text string }{{"user", userID, question}, {"assistant", fmt.Sprintf("msg-a-%s-%d", conversation, g), answer}} {
			content, _ := json.Marshal(seam.Content{Blocks: []seam.ContentBlock{{Type: "text", Text: body.text}}})
			put(transcriptFileLine{EntryID: operationMessageEntryID(conversation, op, g, body.role), Kind: "message", OperationID: op, Role: body.role,
				ConversationGeneration: g, At: at, Message: &TranscriptFileMessage{MessageID: body.id, ConversationID: conversation, Generation: g,
					Role: body.role, OperationID: op, CreatedAt: at, Content: content}})
		}
		// A committed result line carries the whole result, the response included.
		result, _ := json.Marshal(map[string]any{"conversation_id": conversation, "operation_id": op, "conversation_head_id": fmt.Sprintf("head-%d-%s", g, conversation),
			"conversation_generation": g, "message_id": userID, "outcome": "completed", "usage": map[string]any{"input_tokens": 41234, "output_tokens": 2311},
			"response": seam.Content{Blocks: []seam.ContentBlock{{Type: "text", Text: answer}}}, "working_turns": strings.Repeat("tool call and its observed result; ", 160)})
		put(transcriptFileLine{EntryID: resultEntryID(conversation, op, g), Kind: "result", OperationID: op, ConversationGeneration: g, At: at.Add(30 * time.Second), Result: result})
	}
	if err = out.Flush(); err == nil {
		err = file.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return written
}
