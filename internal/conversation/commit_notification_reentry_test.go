package conversation

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type localCommitArchiveSink struct {
	once  sync.Once
	files *TranscriptFiles
	id    string
	mu    sync.Mutex
	err   error
	calls int
}

func (s *localCommitArchiveSink) Changed(_ seam.StateTopic, _ string, _ int64) {
	s.once.Do(func() { err := s.files.moveToArchive(s.id); s.mu.Lock(); s.err = err; s.calls++; s.mu.Unlock() })
}
func localCommitFixture(t *testing.T) (*TranscriptFiles, string, CommitRequest) {
	t.Helper()
	ctx := context.Background()
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := string(seam.NewOpaqueID())
	now := time.Now().UTC()
	if err = files.AppendFact(ctx, id, factRoot, ConversationRoot{StandingAgentID: "agent:prime:main", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err = files.AppendFact(ctx, id, factHead, makeHead(id, "head-0", 0, "", now)); err != nil {
		t.Fatal(err)
	}
	op, command, message := seam.NewOpaqueID(), seam.NewOpaqueID(), seam.NewOpaqueID()
	content, _ := encodeContent(&seam.Content{Blocks: []seam.ContentBlock{{Type: seam.ContentBlockText, Text: "hello"}}})
	response := seam.TextContent("hello")
	result, _ := json.Marshal(seam.Result{Envelope: seam.Envelope{OperationID: op, Causal: seam.Causal{CommandID: command}}, ConversationID: seam.OpaqueID(id), MessageID: message, StandingAgentID: "agent:prime:main", Outcome: seam.OutcomeCompleted, ReceiptID: "receipt", Response: &response})
	req := CommitRequest{ConversationID: id, OperationID: string(op), CommandID: string(command), UserMessage: Message{MessageID: string(message), Content: content}, AssistantMessage: Message{MessageID: string(seam.NewOpaqueID()), Content: content}, Result: result, ReceiptID: "receipt", TranscriptFiles: files}
	return files, id, req
}
func TestLocalCommitArchiveSinkReentry(t *testing.T) {
	old := stateSink.Load()
	defer stateSink.Store(old)
	files, id, req := localCommitFixture(t)
	sink := &localCommitArchiveSink{files: files, id: id}
	(&Store{}).SetStateChangeSink(sink)
	localFinish(t, func() error { _, err := commitPairCore(context.Background(), req); return err })
	sink.mu.Lock()
	calls, err := sink.calls, sink.err
	sink.mu.Unlock()
	if calls != 1 || err != nil {
		t.Fatalf("archive callback calls=%d err=%v", calls, err)
	}
	archived, err := files.archiveView()
	if err != nil {
		t.Fatal(err)
	}
	head, err := transcriptHead(context.Background(), archived, id)
	if err != nil || head.Generation != 1 {
		t.Fatalf("archived committed head %+v %v", head, err)
	}
}
