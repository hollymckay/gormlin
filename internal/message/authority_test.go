package message

import (
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const testBindingID = seam.OpaqueID("mb-q06-anthropic-001")

func testBinding() seam.BindingCoordinate {
	return seam.BindingCoordinate{
		ModelBindingID:  testBindingID,
		AccountID:       "acct-q06-anthropic-001",
		RouteInstanceID: "route-q06-anthropic-messages-001",
		RouteTypeID:     "rt-anthropic-subscription-messages",
		RouteGeneration: 1,
		VendorModelID:   "claude-test-model",
		ExecutionMode:   seam.ExecutionModeOrdinary,
	}
}

// newTestCommand builds a valid gormlin.message.send.v1 command against a
// conversation seeded at head/gen exactly matching it, so a test opts into
// staleness explicitly rather than by accident.
func newTestCommand(conversationID, headID seam.OpaqueID, gen int) seam.SendCommand {
	return seam.SendCommand{
		Envelope:                       seam.Envelope{SchemaVersion: seam.SchemaSendCommand},
		CommandID:                      seam.NewOpaqueID(),
		StandingAgentID:                seam.StandingAgentID,
		ConversationID:                 conversationID,
		ConversationHeadID:             headID,
		ExpectedConversationGeneration: gen,
		MessageID:                      seam.NewOpaqueID(),
		MessageGeneration:              seam.FirstMessageGeneration,
		ModelBindingID:                 testBindingID,
		ExecutionMode:                  seam.ExecutionModeOrdinary,
		Input:                          seam.TextContent("hello"),
		Stream:                         true,
	}
}

func newTestAuthority(t *testing.T, store *fakeStore, adapter *fakeAdapter, resolver *fakeResolver, onTerminal func(seam.OpaqueID)) *Authority {
	t.Helper()
	a := New(Config{
		Adapters:       map[seam.OpaqueID]seam.ProviderAdapter{testBindingID: adapter},
		Resolvers:      map[seam.OpaqueID]seam.CredentialResolver{testBindingID: resolver},
		Catalog:        Catalog{testBindingID: testBinding()},
		Store:          store,
		Classifier:     fakeClassifier{},
		ConfigRevision: seam.ConfigRevisionString("test-revision-1"),
		OnTerminal:     onTerminal,
	})
	t.Cleanup(a.Close)
	return a
}

func waitTerminal(t *testing.T, ch <-chan seam.OpaqueID) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for terminal receipt")
	}
}
