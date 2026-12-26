package bridge

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type startupPage struct {
	mu            sync.Mutex
	handler       func(string, []byte)
	posts         []postedMessage
	registrations int
}

func (p *startupPage) PostToPage(_ seam.ModuleName, kind string, payload any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.posts = append(p.posts, postedMessage{kind: kind, payload: payload})
	return nil
}
func (p *startupPage) OnPageMessage(handler func(string, json.RawMessage)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.registrations++
	p.handler = func(kind string, raw []byte) { handler(kind, raw) }
}
func (p *startupPage) invoke(kind string, raw []byte) {
	p.mu.Lock()
	h := p.handler
	p.mu.Unlock()
	if h == nil {
		panic("startup page handler is not registered")
	}
	h(kind, raw)
}
func (p *startupPage) snapshot() []postedMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]postedMessage, len(p.posts))
	copy(out, p.posts)
	return out
}

type startupConfigStub struct{}

func (*startupConfigStub) ReadConfig(context.Context) (seam.ConfigView, error) {
	return seam.ConfigView{}, nil
}
func (*startupConfigStub) ApplyConfig(context.Context, seam.ConfigApplyCommand) (seam.ConfigApplyReceipt, error) {
	return seam.ConfigApplyReceipt{}, nil
}

type startupConversationsStub struct{}

func (*startupConversationsStub) EnsureStandingRoute(context.Context) (seam.StandingRoute, error) {
	return seam.StandingRoute{}, nil
}
func (*startupConversationsStub) QueryConversations(context.Context, seam.ConversationCatalogQuery) (seam.ConversationCatalog, error) {
	return seam.ConversationCatalog{}, nil
}
func (*startupConversationsStub) OpenEndpoint(context.Context, seam.OpaqueID) (seam.SurfaceEndpoint, error) {
	return seam.SurfaceEndpoint{}, nil
}
func (*startupConversationsStub) CloseEndpoint(context.Context, seam.SurfaceEndpoint) error {
	return nil
}
func (*startupConversationsStub) NewConversation(context.Context, seam.NewConversationCommand) (seam.ConversationMutation, error) {
	return seam.ConversationMutation{}, nil
}
func (*startupConversationsStub) RenameConversation(context.Context, seam.RenameConversationCommand) (seam.ConversationMutation, error) {
	return seam.ConversationMutation{}, nil
}
func (*startupConversationsStub) ResumeConversation(context.Context, seam.ResumeConversationCommand) (seam.ConversationMutation, error) {
	return seam.ConversationMutation{}, nil
}
func (*startupConversationsStub) PromoteConversation(context.Context, seam.PromoteConversationCommand) (seam.ConversationMutation, error) {
	return seam.ConversationMutation{}, nil
}
func (*startupConversationsStub) DetachConversation(context.Context, seam.DetachConversationCommand) (seam.ConversationMutation, error) {
	return seam.ConversationMutation{}, nil
}
func (*startupConversationsStub) ValidateAttachment(context.Context, seam.AttachmentCoordinate) (seam.ConversationAttachment, error) {
	return seam.ConversationAttachment{}, nil
}

type startupJournalStub struct{}

func (*startupJournalStub) BeginDispatch(context.Context, seam.SendCommand, seam.Accepted) error {
	return nil
}
func (*startupJournalStub) MarkDispatchStarted(context.Context, seam.OpaqueID) error { return nil }
func (*startupJournalStub) AppendFrame(context.Context, seam.ConversationFrame) (seam.ConversationFrame, error) {
	return seam.ConversationFrame{}, nil
}
func (*startupJournalStub) ReadFrames(context.Context, seam.AttachmentCoordinate, int64, int) (seam.ConversationFramePage, error) {
	return seam.ConversationFramePage{}, nil
}
func (*startupJournalStub) AcknowledgeFrames(context.Context, seam.AttachmentCoordinate, int64) error {
	return nil
}
func (*startupJournalStub) HydrateConversation(context.Context, seam.ConversationHydrateRequest) (seam.ConversationHydration, error) {
	return seam.ConversationHydration{}, nil
}

func startupNormalDeps(lanes *Lanes, authority *fakeAuthority) Deps {
	return Deps{
		Authority: authority, Store: &fakeStore{}, Config: &startupConfigStub{},
		Conversations: &startupConversationsStub{}, Journal: &startupJournalStub{},
		Endpoint: &seam.SurfaceEndpoint{EndpointID: "endpoint-1", PrincipalID: "principal-1", HostID: "host-1"},
		Lanes:    lanes,
	}
}

func waitStartup(t *testing.T, ch *startupPage, want int) []postedMessage {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got := ch.snapshot()
		if len(got) >= want {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d startup posts, got %d", want, len(ch.snapshot()))
	return nil
}

var _ seam.ConfigControl = (*startupConfigStub)(nil)
var _ seam.ConversationCatalogStore = (*startupConversationsStub)(nil)
var _ seam.DispatchJournal = (*startupJournalStub)(nil)

// replyView is one posted reply decoded for assertions.
type replyView struct {
	Schema  string         `json:"schema_version"`
	Corr    string         `json:"correlation_id"`
	Payload map[string]any `json:"payload"`
}

func decodeReply(t *testing.T, post postedMessage) replyView {
	t.Helper()
	raw, err := json.Marshal(post.payload)
	if err != nil {
		t.Fatal(err)
	}
	var out replyView
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
