package conversation

import (
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The kept ("uncertain") claim used to stay for the life of the process unless a
// work reconcile resumed it, so a send that ended after its effect mark held its
// command id (and one of 4096 slots) forever. Once the outcome is known the claim
// is dropped: a command that was never admitted may be sent again, one that was
// admitted is refused by its owner record as already sent.
func TestCommandClaimIsDroppedOnceOutcomeIsKnown(t *testing.T) {
	id, op := seam.NewOpaqueID(), seam.NewOpaqueID()
	request := struct{ Value string }{"gui"}
	claim, err := reserveOwnedCommand(commandOwnerDispatch, id, request)
	if err != nil {
		t.Fatal(err)
	}
	if err = claim.MarkPossibleEffect(op); err != nil {
		t.Fatal(err)
	}
	claim.Finish(false)
	pendingCommands.Lock()
	_, kept := pendingCommands.entries[id]
	pendingCommands.Unlock()
	if kept {
		t.Fatal("a command that ended without a result kept its claim")
	}
	again, err := reserveOwnedCommand(commandOwnerDispatch, id, request)
	if err != nil || again.existing {
		t.Fatalf("a command that was never admitted was not free to send again: %v", err)
	}
	// Admitted: the dispatch intent is the owner, so the resend is refused as already sent.
	if err = admitCommandIntentForTest(id, op); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.mu.Lock(); delete(journal.intents, string(op)); journal.mu.Unlock() })
	again.finish(true)
	resend, err := reserveOwnedCommand(commandOwnerDispatch, id, request)
	if err != nil {
		t.Fatalf("reserve after admission: %v", err)
	}
	defer resend.finish(true)
	if !resend.existing {
		t.Fatal("a resend of an admitted command did not meet its owner record")
	}
}

func admitCommandIntentForTest(command, operation seam.OpaqueID) error {
	return admitDispatchIntent(dispatchIntent{OperationID: string(operation), CommandID: string(command), ConversationID: "conversation", State: "accepted", Active: true})
}
