package conversation

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func workReplayFixture(t *testing.T) (*Store, *TranscriptFiles, seam.WorkDispatchCommand, seam.Accepted, seam.AcceptedOrigin) {
	t.Helper()
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(context.Background(), "conv", factRoot, ConversationRoot{StandingAgentID: "agent"}); err != nil {
		t.Fatal(err)
	}
	cmd := seam.WorkDispatchCommand{CommandID: "cmd", WorkOriginID: "origin", ProducerRevision: 1, ExpectedConfigRevision: 1,
		Target: seam.ConversationCoordinate{ConversationID: "conv", StandingAgentID: "agent", HeadID: "head", Generation: 1}, Stream: true}
	accepted := seam.Accepted{Envelope: seam.Envelope{SchemaVersion: seam.SchemaAccepted, OperationID: "operation"}, CommandID: cmd.CommandID,
		ConversationID: "conv", StandingAgentID: "agent", ExpectedConversationGeneration: 1, MessageID: "message", MessageGeneration: 1,
		State: seam.AcceptanceAccepted, ReceiptID: "receipt"}
	producer := seam.WorkProducerIdentity{Kind: "message.dispatch", ResourceID: "parent", PrincipalID: "principal", StandingAgentID: "agent", ConversationID: "parent-conv"}
	origin := seam.AcceptedOrigin{Kind: "work", AttachmentCoordinate: seam.AttachmentCoordinate{ConversationID: "conv"},
		Work: &seam.AcceptedWorkOrigin{WorkOriginID: "origin", OriginOperationID: "parent", InvocationID: "invocation", OriginKind: "child", Producer: producer}}
	return &Store{transcriptFiles: files}, files, cmd, accepted, origin
}

func TestWorkReplayRetainsInterruptedResult(t *testing.T) {
	ctx := context.Background()
	s, files, cmd, accepted, origin := workReplayFixture(t)
	raw, _ := json.Marshal(accepted)
	if _, err := files.AppendWorkAdmission(ctx, "conv", "operation", 1, raw, origin, cmd); err != nil {
		t.Fatal(err)
	}
	result, err := interruptedResultPayload("conv", AdmissionLine{OperationID: "operation", Generation: 1, Accepted: raw}, interruptedStop{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = files.AppendResult(ctx, "conv", "operation", 1, result, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.readRetainedWorkAdmission(ctx, "conv", "origin", "cmd", 1)
	if err != nil || !got.Found || got.Result == nil || got.Result.Outcome != seam.OutcomeInterrupted || got.Result.OperationID != accepted.OperationID {
		t.Fatalf("interrupted read=%+v err=%v", got, err)
	}
}

func TestWorkReplayCommandOnlyDistinguishesLegacyIdentity(t *testing.T) {
	ctx := context.Background()
	s, files, _, accepted, origin := workReplayFixture(t)
	raw, _ := json.Marshal(accepted)
	if _, err := files.AppendAdmission(ctx, "conv", "operation", 1, raw, origin); err != nil {
		t.Fatal(err)
	}
	other, err := s.readRetainedWorkCommand(ctx, "conv", "other")
	if err != nil || other.Found || other.Legacy {
		t.Fatalf("different command: %+v, %v", other, err)
	}
	same, err := s.readRetainedWorkCommand(ctx, "conv", "cmd")
	if err != nil || !same.Found || !same.Legacy {
		t.Fatalf("legacy command: %+v, %v", same, err)
	}
}
