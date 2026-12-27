package conversation

import (
	"context"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A message waits in an agent's Main, and Main becomes another chat before it is
// read: it arrives in the new Main, once, also after a restart.
func TestAMessageFollowsTheAgentsMain(t *testing.T) {
	for name, move := range map[string]func(context.Context, *Store, seam.OpaqueID, seam.OpaqueID) error{
		"selected": func(ctx context.Context, _ *Store, _, to seam.OpaqueID) error {
			_, _, err := hub.setRoute(ctx, "agent", to)
			return err
		},
		"archived": func(ctx context.Context, s *Store, from, _ seam.OpaqueID) error {
			_, err := s.ArchiveConversation(ctx, seam.ConversationArchiveCommand{ConversationID: from, By: "operator"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, from, to := rehomeFixture(t)
			if _, _, err := hub.setRoute(ctx, "agent", from.ConversationID); err != nil {
				t.Fatal(err)
			}
			sent, err := s.SendMainMessage(ctx, ctx, "person", "sender", "agent", "the work is done", "normal")
			if err != nil || sent.ConversationID != from.ConversationID {
				t.Fatalf("send: %+v %v", sent, err)
			}
			if err = move(ctx, s, from.ConversationID, to.ConversationID); err != nil {
				t.Fatal(err)
			}
			if name == "selected" {
				if left, err := s.PrepareInboxStart(ctx, from.ConversationID); err != nil || len(left) != 0 {
					t.Fatalf("the former Main still has %+v %v", left, err)
				}
			}
			main, err := s.ReadAgentRoute(ctx, "agent")
			if err != nil || main.Target.ConversationID == from.ConversationID {
				t.Fatalf("Main did not move: %+v %v", main, err)
			}
			for _, when := range []string{"at once", "after a restart"} {
				got, err := s.PrepareInboxStart(ctx, main.Target.ConversationID)
				if err != nil || len(got) != 1 || got[0].ItemID != sent.ItemID || got[0].State != seam.InboxStatePending {
					t.Fatalf("%s the new Main has %+v %v", when, got, err)
				}
				processFlight = &flightMemory{inbox: map[seam.OpaqueID]*inboxRecord{}, wakes: map[seam.OpaqueID]*wakeRecord{}}
			}
		})
	}
}
