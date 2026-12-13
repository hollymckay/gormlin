package conversation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestChildRefusalRetainedAndCursorSessionQualified(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, nil)
	parent := seam.ConversationCoordinate{ConversationID: seam.NewOpaqueID(), StandingAgentID: "parent"}
	identity := seam.WorkProducerIdentity{Kind: MessageWorkProducerKind, ResourceID: seam.NewOpaqueID(), ConversationID: parent.ConversationID, StandingAgentID: parent.StandingAgentID}
	producer, err := s.NewWorkProducer(ctx, identity, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	origin := seam.NewOpaqueID()
	if err := s.saveChildOrigin(childOriginRecord{Admission: seam.ChildAdmission{WorkOriginID: origin, Destination: parent, Producer: identity}}); err != nil {
		t.Fatal(err)
	}
	cmd := seam.ChildResultCaptureCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: 1, ChildWorkOriginID: origin,
		Source: seam.ChildResultSource{Kind: childSourceConversation, OperationID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID()}}
	first, fresh, err := s.settleChildResultCaptureRefusal(ctx, producer, cmd, admissionProtocol("fixture", "retained failure"))
	if err != nil || !fresh {
		t.Fatalf("save failure: %+v fresh=%v err=%v", first, fresh, err)
	}
	other := identity
	other.ResourceID = seam.NewOpaqueID()
	if _, _, err := s.persistCaptureRefusal(ctx, other, cmd, first); err == nil {
		t.Fatal("a different producer replayed another child's refusal")
	}
	otherProducer, err := s.NewWorkProducer(ctx, other, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.readChildOriginEvidence(ctx, otherProducer, origin); err == nil {
		t.Fatal("a different producer read another child's origin")
	}
	initial, err := s.ReadChildResultCaptureRefusals(ctx, seam.ChildResultCaptureRefusalRequest{ParentConversationID: parent.ConversationID})
	if err != nil || len(initial.Refusals) != 1 || initial.Refusals[0].RefusalID != first.RefusalID || initial.CursorEpoch == "" {
		t.Fatalf("initial page: %+v err=%v", initial, err)
	}
	s.settleChildJob(origin, "done", "")
	if err := h.Jobs.Archive(string(origin)); err != nil {
		t.Fatal(err)
	}
	reopenedHomes, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	reopened := NewStore(reopenedHomes, nil)
	peer, err := reopened.ReadChildResultCaptureRefusals(ctx, seam.ChildResultCaptureRefusalRequest{ParentConversationID: parent.ConversationID})
	if err != nil || len(peer.Refusals) != 1 || peer.Refusals[0] != first || peer.CursorEpoch != initial.CursorEpoch {
		t.Fatalf("same-process archived peer read: %+v err=%v", peer, err)
	}
	// A new Homes in the same process is not a restart. Reset the in-memory
	// root authority explicitly to model the cursor epoch after process exit.
	rootKey, err := s.childCapturePendingRoot()
	if err != nil {
		t.Fatal(err)
	}
	childJobMu.Lock()
	delete(refusalAuthorities, rootKey)
	childJobMu.Unlock()
	page, err := reopened.ReadChildResultCaptureRefusals(ctx, seam.ChildResultCaptureRefusalRequest{ParentConversationID: parent.ConversationID})
	if err != nil || len(page.Refusals) != 1 || page.Refusals[0] != first || page.CursorEpoch == initial.CursorEpoch {
		t.Fatalf("archived restart read: %+v err=%v", page, err)
	}
	_, err = reopened.ReadChildResultCaptureRefusals(ctx, seam.ChildResultCaptureRefusalRequest{ParentConversationID: parent.ConversationID, AfterSequence: initial.ThroughSequence, CursorEpoch: initial.CursorEpoch})
	var typed seam.TypedError
	if !errors.As(err, &typed) || typed.UnderlyingCause.Type != "capture_refusal_cursor_stale" {
		t.Fatalf("old session cursor not refused: %v", err)
	}
	_, err = reopened.ReadChildResultCaptureRefusals(ctx, seam.ChildResultCaptureRefusalRequest{ParentConversationID: parent.ConversationID, AfterSequence: initial.ThroughSequence})
	if !errors.As(err, &typed) || typed.UnderlyingCause.Type != "capture_refusal_cursor_stale" {
		t.Fatalf("legacy nonzero cursor not refused: %v", err)
	}
	if err := reopenedHomes.Jobs.Delete(string(origin), "fixture"); err != nil {
		t.Fatal(err)
	}
	nextOrigin := seam.NewOpaqueID()
	if err := reopened.saveChildOrigin(childOriginRecord{Admission: seam.ChildAdmission{WorkOriginID: nextOrigin, Destination: parent, Producer: identity}}); err != nil {
		t.Fatal(err)
	}
	nextCommand := cmd
	nextCommand.CommandID, nextCommand.ChildWorkOriginID = seam.NewOpaqueID(), nextOrigin
	nextCommand.Source = seam.ChildResultSource{Kind: childSourceConversation, OperationID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID()}
	nextFact := first
	nextFact.RefusalID, nextFact.CommandID, nextFact.ChildWorkOriginID, nextFact.Source = seam.NewOpaqueID(), nextCommand.CommandID, nextOrigin, nextCommand.Source
	next, fresh, err := reopened.persistCaptureRefusal(ctx, identity, nextCommand, nextFact)
	if err != nil || !fresh || next.Sequence <= page.ThroughSequence {
		t.Fatalf("sequence reused after cold-read and deletion: %+v fresh=%v err=%v", next, fresh, err)
	}
}

func TestChildRefusalReadFailureRedactsAndWrapsCause(t *testing.T) {
	sentinel := errors.New("read failed")
	err := childRefusalReadFailure(fmt.Errorf("Authorization: Bearer abc.def: %w", sentinel))
	var typed seam.TypedError
	if !errors.Is(err, sentinel) || !errors.As(err, &typed) || typed.UnderlyingCause.Type != "retained_failure_read" || strings.Contains(typed.Message, "abc.def") {
		t.Fatalf("read failure lost cause or leaked secret: %+v", typed)
	}
}

func TestChildRefusalConcurrentIssuanceAndSourceConflict(t *testing.T) {
	ctx := context.Background()
	h, err := homes.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, nil)
	parent := seam.ConversationCoordinate{ConversationID: seam.NewOpaqueID(), StandingAgentID: "parent"}
	identity := seam.WorkProducerIdentity{Kind: MessageWorkProducerKind, ResourceID: seam.NewOpaqueID(), ConversationID: parent.ConversationID, StandingAgentID: parent.StandingAgentID}
	origins := []seam.OpaqueID{seam.NewOpaqueID(), seam.NewOpaqueID()}
	for _, id := range origins {
		if err := s.saveChildOrigin(childOriginRecord{Admission: seam.ChildAdmission{WorkOriginID: id, Destination: parent, Producer: identity}}); err != nil {
			t.Fatal(err)
		}
	}
	makeFact := func(id seam.OpaqueID) (seam.ChildResultCaptureCommand, seam.ChildResultCaptureRefusal) {
		source := seam.ChildResultSource{Kind: childSourceConversation, OperationID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID()}
		cmd := seam.ChildResultCaptureCommand{CommandID: seam.NewOpaqueID(), ChildWorkOriginID: id, Source: source}
		return cmd, seam.ChildResultCaptureRefusal{SchemaVersion: seam.ChildResultCaptureRefusalSchema, RefusalID: seam.NewOpaqueID(), CommandID: cmd.CommandID, ChildWorkOriginID: id, ParentConversationID: parent.ConversationID, Parent: parent, Source: source, Decision: "refused_terminal", Code: seam.CodeProtocolUnqualified, CauseType: "fixture", Cause: "fixture failure", CreatedAt: time.Now().UTC()}
	}
	commands := make([]seam.ChildResultCaptureCommand, 2)
	facts := make([]seam.ChildResultCaptureRefusal, 2)
	for i, id := range origins {
		commands[i], facts[i] = makeFact(id)
	}
	var wg sync.WaitGroup
	var outcomes [2]seam.ChildResultCaptureRefusal
	var errs [2]error
	for i := range origins {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			outcomes[i], _, errs[i] = s.persistCaptureRefusal(ctx, identity, commands[i], facts[i])
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || outcomes[0].Sequence == outcomes[1].Sequence {
		t.Fatalf("issuance %+v: %v", outcomes, errs)
	}
	changed := commands[0]
	changed.Source.OperationID = seam.NewOpaqueID()
	if _, _, err := s.persistCaptureRefusal(ctx, identity, changed, facts[0]); err == nil {
		t.Fatal("conflicting source accepted")
	}
	page, err := s.ReadChildResultCaptureRefusals(ctx, seam.ChildResultCaptureRefusalRequest{ParentConversationID: parent.ConversationID})
	if err != nil || len(page.Refusals) != 2 || page.Refusals[0].Sequence >= page.Refusals[1].Sequence {
		t.Fatalf("ordered retained page %+v: %v", page, err)
	}
}
