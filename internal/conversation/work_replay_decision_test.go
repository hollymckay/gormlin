package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func replayDecisionFixture(t *testing.T) (*Store, *TranscriptFiles, seam.WorkProducerIdentity, seam.WorkAdmissionDecision) {
	t.Helper()
	s, files, cmd, accepted, origin := workReplayFixture(t)
	accepted.State = seam.AcceptanceRejected
	accepted.Error = &seam.TypedError{Code: seam.CodeConfigInvalid, Message: "synthetic refusal"}
	d := seam.WorkAdmissionDecision{SchemaVersion: seam.WorkAdmissionDecisionSchema, DecisionID: "decision", ReceiptID: "decision-receipt",
		WorkOriginID: cmd.WorkOriginID, Command: cmd, Observation: accepted, Outcome: seam.OutcomeFailed, CreatedAt: time.Now().UTC()}
	return s, files, origin.Work.Producer, d
}

func TestWorkReplayInventoryRejectsDamagedHomes(t *testing.T) {
	for _, damage := range []string{"torn", "malformed_name", "duplicate_placement"} {
		t.Run(damage, func(t *testing.T) {
			ctx := context.Background()
			s, files, producer, decision := replayDecisionFixture(t)
			if err := files.appendWorkDecision(ctx, "conv", producer, decision); err != nil {
				t.Fatal(err)
			}
			path, _, err := files.path("conv")
			if err != nil {
				t.Fatal(err)
			}
			switch damage {
			case "torn":
				f, openErr := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
				if openErr != nil {
					t.Fatal(openErr)
				}
				_, err = f.WriteString(`{"kind":"admission"`)
				if closeErr := f.Close(); err == nil {
					err = closeErr
				}
			case "malformed_name":
				err = os.WriteFile(filepath.Join(files.root, "gen-broken"), nil, 0o600)
			case "duplicate_placement":
				archive, pathErr := files.archivePath("conv")
				if pathErr != nil {
					t.Fatal(pathErr)
				}
				if err = os.MkdirAll(filepath.Dir(archive), 0o700); err == nil {
					err = os.WriteFile(archive, []byte("duplicate"), 0o600)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			// The command id is in the damaged transcript, so it is read, not skipped.
			if _, err := s.scanRetainedWorkCommand(ctx, "cmd"); err == nil {
				t.Fatal("damaged retained evidence was treated as a clean inventory")
			}
		})
	}
}


func TestWorkReplayGlobalInventoryRefusesMixedCommandReuse(t *testing.T) {
	ctx := context.Background()
	s, files, producer, decision := replayDecisionFixture(t)
	if err := files.appendWorkDecision(ctx, "conv", producer, decision); err != nil {
		t.Fatal(err)
	}
	_, _, cmd, accepted, origin := workReplayFixture(t)
	cmd.Target.ConversationID = "other-conv"
	accepted.ConversationID = "other-conv"
	origin.ConversationID = "other-conv"
	if err := files.AppendFact(ctx, "other-conv", factRoot, ConversationRoot{StandingAgentID: "agent"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(accepted)
	if _, err := files.AppendWorkAdmission(ctx, "other-conv", "operation", 1, raw, origin, cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := s.scanRetainedWorkCommand(ctx, "cmd"); err == nil {
		t.Fatal("mixed decision and admission command reuse was accepted")
	}
}


func TestWorkReplayDecisionRejectsExtraRetainedFields(t *testing.T) {
	ctx := context.Background()
	s, files, producer, decision := replayDecisionFixture(t)
	if err := files.appendWorkDecision(ctx, "conv", producer, decision); err != nil {
		t.Fatal(err)
	}
	path, _, err := files.path("conv")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before := []byte(`"version":1,"producer":`)
	after := []byte(`"version":1,"unexpected":true,"producer":`)
	if bytes.Count(raw, before) != 1 {
		t.Fatal("decision fixture did not contain its exact payload")
	}
	if err = os.WriteFile(path, bytes.Replace(raw, before, after, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.scanRetainedWorkCommand(ctx, "cmd"); err == nil {
		t.Fatal("a changed retained decision was accepted")
	}
}
