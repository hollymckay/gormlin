package message

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// continuationStore is the message store double for the controlled-compaction
// continuation: the conversation table, the queued-input read the host uses to
// decide, and the conversation's own model choice and effort.
type continuationStore struct {
	*fakeStore
	mu      sync.Mutex
	pending []seam.InboxItem
	choice  seam.ConversationModelChoice
}

func (s *continuationStore) ListPendingInboxForConversation(context.Context, seam.OpaqueID, seam.OpaqueID) ([]seam.InboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]seam.InboxItem(nil), s.pending...), nil
}

func (s *continuationStore) ReadConversationModelChoice(context.Context, seam.SurfaceEndpoint, seam.OpaqueID, *seam.RouteModelIntent) (seam.ConversationModelChoice, error) {
	return s.choice, nil
}

func (s *continuationStore) SetConversationModelChoice(context.Context, seam.SetConversationModelChoiceCommand) (seam.ConversationModelChoice, error) {
	return seam.ConversationModelChoice{}, nil
}

func (s *continuationStore) ReadConversationEffortOverride(context.Context, seam.SurfaceEndpoint, seam.OpaqueID) (string, error) {
	return "", nil
}

func (s *continuationStore) SetConversationModelEffort(context.Context, seam.SetConversationModelEffortCommand) (seam.ConversationModelChoice, error) {
	return seam.ConversationModelChoice{}, nil
}

func (s *continuationStore) queue(items ...seam.InboxItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = items
}

// continuationJournal records every admission the host made, so a test can
// count the turns one compaction started and read what each turn carried.
type continuationJournal struct {
	*boundedFrameJournal
	mu         sync.Mutex
	admissions []continuationAdmission
}

type continuationAdmission struct {
	command    seam.SendCommand
	provenance *seam.TranscriptProvenance
}

func (j *continuationJournal) BeginDispatch(ctx context.Context, cmd seam.SendCommand, accepted seam.Accepted) error {
	j.mu.Lock()
	j.admissions = append(j.admissions, continuationAdmission{command: cmd, provenance: accepted.Provenance})
	j.mu.Unlock()
	return j.boundedFrameJournal.BeginDispatch(ctx, cmd, accepted)
}

func (j *continuationJournal) admitted() []continuationAdmission {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]continuationAdmission(nil), j.admissions...)
}

// continuationLog keeps the host's own receipts so a test can read the
// decision the host made and the operation it named.
type continuationLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *continuationLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *continuationLog) records() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	rows := []map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(l.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

func (l *continuationLog) find(message string) (map[string]any, bool) {
	for _, row := range l.records() {
		if row["msg"] == message {
			return row, true
		}
	}
	return nil, false
}

func (l *continuationLog) count(message string) int {
	count := 0
	for _, row := range l.records() {
		if row["msg"] == message {
			count++
		}
	}
	return count
}

type continuationRig struct {
	authority *Authority
	journal   *continuationJournal
	adapter   *fakeAdapter
	logs      *continuationLog
	store     *continuationStore
	op        *opState
	result    seam.ContextRollover
}

func newContinuationRig(t *testing.T) *continuationRig {
	t.Helper()
	conversationID, headID := seam.NewOpaqueID(), seam.NewOpaqueID()
	store := &continuationStore{fakeStore: newFakeStore()}
	store.seed(seam.Conversation{ConversationID: conversationID, HeadID: headID, Generation: 1, StandingAgentID: seam.StandingAgentID})
	journal := &continuationJournal{boundedFrameJournal: &boundedFrameJournal{}}
	adapter := &fakeAdapter{behavior: func(_ context.Context, req seam.DispatchRequest, sink seam.StreamSink) (seam.DispatchOutcome, error) {
		if err := sink.Emit(seam.StreamEvent{Sequence: 0, EventType: seam.StreamMessageCompleted,
			MessageID: req.Command.MessageID, Terminal: true}); err != nil {
			return seam.DispatchOutcome{}, err
		}
		return seam.DispatchOutcome{TerminalEventType: seam.StreamMessageCompleted}, nil
	}}
	logs := &continuationLog{}
	done := make(chan seam.OpaqueID, 1)
	authority := New(Config{
		Adapters:       map[seam.OpaqueID]seam.ProviderAdapter{testBindingID: adapter},
		Resolvers:      map[seam.OpaqueID]seam.CredentialResolver{testBindingID: &fakeResolver{ref: "credential"}},
		Catalog:        Catalog{testBindingID: testBinding()},
		Store:          store,
		Journal:        journal,
		Classifier:     fakeClassifier{},
		ConfigRevision: seam.ConfigRevisionString("test-revision-1"),
		OnTerminal:     func(id seam.OpaqueID) { done <- id },
		Logger:         slog.New(slog.NewJSONHandler(logs, nil)),
	})
	t.Cleanup(authority.Close)
	return &continuationRig{
		authority: authority, journal: journal, adapter: adapter, logs: logs, store: store,
		op: &opState{operationID: seam.NewOpaqueID(), traceID: seam.NewOpaqueID(), conversationID: conversationID,
			standingAgentID: seam.StandingAgentID, binding: testBinding(), configRevision: seam.ConfigRevisionString("test-revision-1")},
		result: seam.ContextRollover{CommandID: "command-1", Phase: "committed", Trigger: "keyframe-prompted",
			Predecessor:  seam.ConversationCoordinate{ConversationID: conversationID, HeadID: headID, Generation: 1},
			Endpoint:     seam.SurfaceEndpoint{EndpointID: "endpoint", PrincipalID: "principal"},
			AttachmentID: "attachment", AttachmentRevision: 1},
	}
}
