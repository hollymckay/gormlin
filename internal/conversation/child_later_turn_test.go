package conversation

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// turnsOf is the count the work executor keeps for a settled child: it skips the child until the count changes.
func turnsOf(s *Store, origin seam.OpaqueID) int { return s.WorkTurnCount(origin) }

// A child of an agent's turn finishes a turn and its result reaches the parent. It then runs another turn in its
// own chat (a worker it started finished and woke it). That later result must reach the parent once, and the
// child must not stay settled: the executor skips a settled child while its count is unchanged, so a later turn
// has to change it. gormlin_bugs:802.
func TestChildLaterTurnResultReachesTheParentOnce(t *testing.T) {
	ctx := context.Background()
	p := newRestartProfile(t, ctx)
	identity := p.producerIdentity(MessageWorkProducerKind, "turn-later")
	c := p.admitChild(t, ctx, identity, "later turn", true)
	origin, child := c.admission.WorkOriginID, c.admission.Child
	ranInThisProcess(t, c)
	rec, _ := p.childRecord(t, origin)
	work.mu.Lock()
	_, known := work.origins[origin]
	work.mu.Unlock()
	if !known {
		registerChildWorkOrigin(rec)
	}
	var ops []seam.OpaqueID
	t.Cleanup(func() {
		work.mu.Lock()
		delete(work.origins, origin)
		work.mu.Unlock()
		journal.mu.Lock()
		for _, op := range ops {
			delete(journal.intents, string(op))
		}
		journal.mu.Unlock()
		frameStore.mu.Lock()
		for _, f := range frameStore.byID[string(child.ConversationID)] {
			delete(frameStore.byKey, workFrameKey{f.OperationID, f.EventKey})
		}
		delete(frameStore.byID, string(child.ConversationID))
		frameStore.mu.Unlock()
	})
	frame := func(op seam.OpaqueID, key, schema string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = storeJournalFrame(seam.ConversationFrame{FrameCoordinate: seam.FrameCoordinate{ConversationID: child.ConversationID},
			OperationID: op, SchemaVersion: schema, EventKey: key, Payload: raw}); err != nil {
			t.Fatalf("store %s frame of %s: %v", key, op, err)
		}
	}
	result := func(a seam.Accepted, text string) seam.Result {
		response := seam.TextContent(text)
		return seam.Result{Envelope: seam.Envelope{SchemaVersion: seam.SchemaResult, OperationID: a.OperationID, Causal: seam.Causal{CommandID: a.CommandID}, CreatedAt: time.Now().UTC()},
			ConversationID: a.ConversationID, StandingAgentID: a.StandingAgentID, MessageID: a.MessageID, MessageGeneration: 1,
			ReceiptID: a.ReceiptID, Outcome: seam.OutcomeCompleted, Response: &response}
	}

	// The first turn ends "waiting" and its result is delivered; the executor settles the child at this count.
	frame(c.accepted.OperationID, "accepted", seam.SchemaAccepted, c.accepted)
	frame(c.accepted.OperationID, "result", seam.SchemaResult, result(c.accepted, "waiting for my worker"))
	p.deliver(t, ctx, &c)
	_, delivered := p.parentEvidence(t)
	settled := turnsOf(p.s, origin)

	// The later turn: another operation in the child's chat, not an invocation of the origin.
	later := seam.Accepted{Envelope: seam.Envelope{SchemaVersion: seam.SchemaAccepted, OperationID: seam.NewOpaqueID(), CreatedAt: time.Now().UTC()},
		CommandID: seam.NewOpaqueID(), ConversationID: child.ConversationID, StandingAgentID: child.StandingAgentID, ConversationHeadID: child.HeadID,
		ExpectedConversationGeneration: child.Generation, MessageID: seam.NewOpaqueID(), MessageGeneration: 1, ReceiptID: seam.NewOpaqueID(), State: seam.AcceptanceAccepted}
	ops = append(ops, later.OperationID)
	journal.mu.Lock()
	journal.intents[string(later.OperationID)] = &dispatchIntent{OperationID: string(later.OperationID), ConversationID: string(child.ConversationID), CommandJSON: "{}", State: "completed", Accepted: later}
	journal.mu.Unlock()
	frame(later.OperationID, "accepted", seam.SchemaAccepted, later)
	if turnsOf(p.s, origin) == settled {
		t.Fatalf("the child ran a later turn and its turn count is still %d: a settled child is skipped while the count is unchanged", settled)
	}
	frame(later.OperationID, "result", seam.SchemaResult, result(later, "the worker is done"))

	// What the executor reads and publishes when the count woke it.
	producer := p.producer(t, ctx, identity)
	publishLater := func() {
		t.Helper()
		page, err := p.s.ReadChildOutcomeSources(ctx, producer, origin, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		var source *seam.ChildResultSource
		for i := range page.Sources {
			if s := page.Sources[i].Source; s.Kind == childSourceConversation && s.OperationID == later.OperationID {
				source = &s
			}
		}
		if source == nil {
			t.Fatalf("the later turn's result is not among the child's outcome sources: %+v", page.Sources)
		}
		obs, err := p.s.CaptureChildResult(ctx, producer, seam.ChildResultCaptureCommand{CommandID: seam.OpaqueID("capture-later"), ProducerRevision: 1, ChildWorkOriginID: origin, Source: *source})
		if err != nil {
			t.Fatalf("capture the later result: %v", err)
		}
		if _, err = p.s.PublishChildResult(ctx, producer, seam.ChildResultPublishCommand{CommandID: seam.OpaqueID("publish-later"), ProducerRevision: 1,
			ResultID: obs.ResultID, Parent: p.parent, ExpectedConfigRevision: 1, Binding: restartFixtureBinding}); err != nil {
			t.Fatalf("publish the later result: %v", err)
		}
	}
	publishLater()
	if _, items := p.parentEvidence(t); items != delivered+1 {
		t.Fatalf("the parent holds %d inbox items after the later result, want %d (the first result and the later one)", items, delivered+1)
	}
	publishLater() // a second pass over the same child reads the same sources
	if _, items := p.parentEvidence(t); items != delivered+1 {
		t.Fatalf("a second pass published the later result again: the parent holds %d inbox items, want %d", items, delivered+1)
	}
}
