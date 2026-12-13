package conversation

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// commitCoverageTurn commits one turn of operation on coordinate and returns the new head.
func commitCoverageTurn(t *testing.T, files *TranscriptFiles, coordinate seam.ConversationCoordinate, operation seam.OpaqueID) seam.ConversationCoordinate {
	t.Helper()
	id, command, message := string(coordinate.ConversationID), seam.NewOpaqueID(), seam.NewOpaqueID()
	content, _ := encodeContent(&seam.Content{Blocks: []seam.ContentBlock{{Type: seam.ContentBlockText, Text: "hello"}}})
	response := seam.TextContent("hello")
	result, _ := json.Marshal(seam.Result{Envelope: seam.Envelope{OperationID: operation, Causal: seam.Causal{CommandID: command}}, ConversationID: coordinate.ConversationID,
		MessageID: message, StandingAgentID: coordinate.StandingAgentID, Outcome: seam.OutcomeCompleted, ReceiptID: "receipt", Response: &response})
	req := CommitRequest{ConversationID: id, OperationID: string(operation), CommandID: string(command), UserMessage: Message{MessageID: string(message), Content: content},
		AssistantMessage: Message{MessageID: string(seam.NewOpaqueID()), Content: content}, Result: result, ReceiptID: "receipt", TranscriptFiles: files}
	if _, err := commitPairCore(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	head, err := transcriptHead(context.Background(), files, id)
	if err != nil || head.Generation != 1 {
		t.Fatalf("committed head %+v %v", head, err)
	}
	return seam.ConversationCoordinate{ConversationID: coordinate.ConversationID, StandingAgentID: coordinate.StandingAgentID, HeadID: seam.OpaqueID(head.HeadID), Generation: int(head.Generation)}
}

func TestGoalAcceptedWorkMarkerRetainsOverlappingAdmission(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, nil)
	if err = s.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	coordinate, err := createRootWithTitleSource(ctx, "overlap-agent", "Goal", "manual")
	if err != nil {
		t.Fatal(err)
	}
	op := seam.NewOpaqueID()
	if err = admitDispatchIntent(dispatchIntent{OperationID: string(op), ConversationID: string(coordinate.ConversationID), Active: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.mu.Lock(); delete(journal.intents, string(op)); journal.mu.Unlock() })
	var token seam.OpaqueID
	if err = s.WithGoalAcceptedWorkStart(ctx, "overlap-goal", coordinate, func(value seam.OpaqueID) error { token = value; return nil }); err != nil || token == "" {
		t.Fatalf("start marker = %q, %v", token, err)
	}
	// The process-local journal disappears on restart, but overlap remains.
	journal.mu.Lock()
	delete(journal.intents, string(op))
	journal.mu.Unlock()
	query := seam.GoalAcceptedWorkQuery{GoalID: "overlap-goal", StartToken: token,
		Target: seam.GoalTarget{StandingAgentID: coordinate.StandingAgentID, Original: coordinate, Current: coordinate, ChainState: "original"}}
	got, err := s.ReadGoalAcceptedWork(ctx, query)
	if err != nil || !got.Complete || got.AcceptedOperationCount != 1 {
		t.Fatalf("overlapping work = %+v, %v", got, err)
	}
}
