package conversation

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestChildSuccessorRetainedScopeAndRevision(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	h, err := homes.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, nil)
	if err = s.EnableTranscriptFiles(filepath.Join(dir, "transcripts")); err != nil {
		t.Fatal(err)
	}
	parent, err := createRootWithTitleSource(ctx, "agent", "Parent", "manual")
	if err != nil {
		t.Fatal(err)
	}
	child, err := createRootWithTitleSource(ctx, "child", "Child", "manual")
	if err != nil {
		t.Fatal(err)
	}
	unrelated, err := createRootWithTitleSource(ctx, "other", "Other", "manual")
	if err != nil {
		t.Fatal(err)
	}
	principal := seam.NewOpaqueID()
	live.mu.Lock()
	oldPrincipal := live.principal
	live.principal = principal
	live.mu.Unlock()
	t.Cleanup(func() { live.mu.Lock(); live.principal = oldPrincipal; live.mu.Unlock() })
	successor := seam.ConversationCoordinate{ConversationID: seam.NewOpaqueID(), StandingAgentID: parent.StandingAgentID, HeadID: seam.NewOpaqueID(), Generation: 1}
	fact := rolloverFact{View: seam.ContextRollover{CommandID: seam.NewOpaqueID(), Phase: "committed", Predecessor: parent, Successor: &successor,
		Endpoint: seam.SurfaceEndpoint{PrincipalID: principal}, SessionMemoryRef: "session", HandoffMemoryRef: "handoff", Bootstrap: "retained handoff", UpdatedAt: time.Now().UTC()}, Title: "continued", TitleSource: "manual"}
	if err = s.transcriptFiles.AppendFact(ctx, string(successor.ConversationID), factRollover, fact); err != nil {
		t.Fatal(err)
	}
	if err = s.settleRolloverSuccessor(ctx, s.transcriptFiles, fact); err != nil {
		t.Fatal(err)
	}
	// The host learns a rollover from its commit or, as here, from the
	// transcripts at start; an unreadable record elsewhere changes nothing.
	unreadableRolloverRecord(t, s.transcriptFiles, string(unrelated.ConversationID))
	if err = s.rebuildCommittedRollovers(ctx, s.transcriptFiles); err != nil {
		t.Fatal(err)
	}
	makeAccepted := func(c seam.ConversationCoordinate) seam.OpaqueID {
		t.Helper()
		op := seam.NewOpaqueID()
		accepted := seam.Accepted{Envelope: seam.Envelope{SchemaVersion: seam.SchemaAccepted, OperationID: op, CreatedAt: time.Now().UTC()}, CommandID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID(), MessageID: seam.NewOpaqueID(), ConversationID: c.ConversationID, StandingAgentID: c.StandingAgentID, ConversationHeadID: c.HeadID, ExpectedConversationGeneration: c.Generation, State: seam.AcceptanceAccepted}
		origin := seam.AcceptedOrigin{Kind: "local-gui", AttachmentCoordinate: seam.AttachmentCoordinate{ConversationID: c.ConversationID, Endpoint: seam.SurfaceEndpoint{EndpointID: "fixture", PrincipalID: principal}}}
		raw, err := json.Marshal(accepted)
		if err != nil {
			t.Fatal(err)
		}
		if err = admitDispatchIntent(dispatchIntent{OperationID: string(op), ConversationID: string(c.ConversationID), AcceptedJSON: string(raw), Accepted: accepted, Origin: origin}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { journal.mu.Lock(); delete(journal.intents, string(op)); journal.mu.Unlock() })
		return op
	}
	original, caller := makeAccepted(parent), makeAccepted(successor)
	identity := seam.WorkProducerIdentity{Kind: MessageWorkProducerKind, ResourceID: original, PrincipalID: principal, ConversationID: parent.ConversationID, StandingAgentID: parent.StandingAgentID}
	originID := seam.NewOpaqueID()
	cmd := seam.ChildCreateCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: 1, Source: parent, Destination: parent, ChildStandingAgentID: child.StandingAgentID}
	admission := seam.ChildAdmission{SchemaVersion: seam.ChildAdmissionSchema, WorkOriginID: originID, CommandID: cmd.CommandID, OperationID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID(), Producer: identity, ProducerRevision: 1, Source: parent, Destination: parent, Child: child, CreatedAt: time.Now().UTC()}
	if err = s.saveChildOrigin(childOriginRecord{Admission: admission, Command: canonicalChildCommandFrom(cmd)}); err != nil {
		t.Fatal(err)
	}
	producer, owner, guard, err := s.OpenScopedChildMessageProducer(ctx, ctx, caller, originID)
	if err != nil || producer == nil || owner != identity || guard == nil {
		t.Fatalf("successor scope: producer=%v owner=%+v guard=%v err=%v", producer, owner, guard != nil, err)
	}
	check, release, err := guard(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := check()
	if err != nil {
		release()
		t.Fatal(err)
	}
	unlock()
	release()
	stop, err := s.StopUnadmittedChildWithGuard(ctx, producer, seam.ChildStopCommand{CommandID: seam.NewOpaqueID(), ChildWorkOriginID: originID, ProducerRevision: 1}, guard)
	if err != nil || stop.Stop == nil || stop.Disposition != "stopped" {
		t.Fatalf("successor guarded stop: %+v %v", stop, err)
	}
	job, archived, err := s.homes.Jobs.ReadRetained(string(originID))
	if err != nil || archived || job.State != "cancelled" {
		t.Fatalf("guarded stop assignment: state=%s archived=%v err=%v", job.State, archived, err)
	}
	// Writes to other conversations between staging and control do not stop it.
	if err = s.transcriptFiles.AppendFact(ctx, string(unrelated.ConversationID), factMeta, ConversationMeta{Title: "changed"}); err != nil {
		t.Fatal(err)
	}
	check, release, err = guard(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err = check()
	if unlock != nil {
		unlock()
	}
	release()
	if err != nil {
		t.Fatalf("an unrelated transcript write stopped the guarded check: %v", err)
	}
	wrong := identity
	wrong.PrincipalID = seam.NewOpaqueID()
	callerIdentity := wrong
	callerIdentity.ConversationID = successor.ConversationID
	if _, err = s.stageChildSuccessorScope(ctx, callerIdentity, wrong); err == nil {
		t.Fatal("rollover with a different retained principal was accepted")
	}
	// A torn final line in the successor's transcript does not remove its link.
	tearTranscriptTail(t, s.transcriptFiles, string(successor.ConversationID))
	callerIdentity = identity
	callerIdentity.ConversationID = successor.ConversationID
	if _, err = s.stageChildSuccessorScope(ctx, callerIdentity, identity); err != nil {
		t.Fatalf("a torn tail in the successor refused the scope: %v", err)
	}
}
