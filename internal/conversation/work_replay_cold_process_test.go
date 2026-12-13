package conversation

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/message"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type coldWorkEntry struct {
	Command   seam.WorkDispatchCommand
	Accepted  seam.Accepted
	Admission seam.ChildAdmission
}

type coldWorkManifest struct {
	Parent  seam.ConversationCoordinate
	Entries []coldWorkEntry
}

// Separate processes exercise the real retained store and SendWork replay path.
// There is no runtime, adapter, account, provider, sink, or network configured.
func TestWorkReplayColdSubprocess(t *testing.T) {
	phase := os.Getenv("GORMLIN_WORK_REPLAY_PHASE")
	if phase != "" {
		coldWorkPhase(t, phase)
		return
	}
	root := t.TempDir()
	for _, stage := range []string{"write", "read"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestWorkReplayColdSubprocess$", "-test.count=1")
		cmd.Env = append(os.Environ(), "GORMLIN_WORK_REPLAY_PHASE="+stage, "GORMLIN_WORK_REPLAY_ROOT="+root)
		hideWorkReplayProcess(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cold phase %s: %v\n%s", stage, err, out)
		}
	}
}

func coldWorkPhase(t *testing.T, phase string) {
	t.Helper()
	ctx, root := context.Background(), os.Getenv("GORMLIN_WORK_REPLAY_ROOT")
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, nil)
	if err = s.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(root, "cold-work-fixture.json")
	if phase == "write" {
		manifest := writeColdWorkFixture(t, ctx, s)
		raw, marshalErr := json.Marshal(manifest)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if err = os.WriteFile(manifestPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest coldWorkManifest
	if err = json.Unmarshal(raw, &manifest); err != nil || len(manifest.Entries) != 3 {
		t.Fatalf("fixture: %v", err)
	}
	if err = s.LoadChildOrigins(); err != nil {
		t.Fatal(err)
	}
	authority := message.New(message.Config{Store: s, Journal: s})
	defer authority.Close()
	for i, entry := range manifest.Entries {
		job, _, readErr := h.Jobs.ReadRetained(string(entry.Admission.WorkOriginID))
		if readErr != nil {
			t.Fatal(readErr)
		}
		var retained childOriginRecord
		if json.Unmarshal(job.Body, &retained) != nil || !reflect.DeepEqual(retained.Admission, entry.Admission) {
			t.Fatal("original child assignment identity changed")
		}
		producer := childOwnProducer(t, ctx, s, entry.Admission)
		dispatch, dispatchErr := s.NewWorkDispatch(producer, seam.SurfaceEndpoint{}, entry.Command)
		if dispatchErr != nil {
			t.Fatal(dispatchErr)
		}
		result, sendErr := authority.SendWork(ctx, dispatch, nil)
		if i == 2 {
			if sendErr == nil {
				t.Fatal("legacy admission was replayed without exact evidence")
			}
			continue
		}
		if sendErr != nil || !reflect.DeepEqual(result.Accepted, entry.Accepted) {
			t.Fatalf("entry %d replay=%+v err=%v", i, result.Accepted, sendErr)
		}
		changed := entry.Command
		changed.Stream = !changed.Stream
		changedDispatch, changedErr := s.NewWorkDispatch(producer, seam.SurfaceEndpoint{}, changed)
		if changedErr != nil {
			t.Fatal(changedErr)
		}
		if _, changedErr = authority.SendWork(ctx, changedDispatch, nil); changedErr == nil {
			t.Fatalf("entry %d changed command replayed", i)
		}
	}
	var healthy ConversationRoot
	if found, readErr := s.transcriptFiles.ReadFact(ctx, string(manifest.Parent.ConversationID), factRoot, &healthy); readErr != nil || !found {
		t.Fatalf("unrelated healthy transcript unavailable: found=%v err=%v", found, readErr)
	}
}

func writeColdWorkFixture(t *testing.T, ctx context.Context, s *Store) coldWorkManifest {
	t.Helper()
	parent, err := createRootWithTitleSource(ctx, "agent", "Cold parent", "manual")
	if err != nil {
		t.Fatal(err)
	}
	manifest := coldWorkManifest{Parent: parent}
	producer := seam.WorkProducerIdentity{Kind: MessageWorkProducerKind, ResourceID: "cold-parent-operation", PrincipalID: "cold-principal", StandingAgentID: parent.StandingAgentID, ConversationID: parent.ConversationID}
	for i := 0; i < 3; i++ {
		child, createErr := createRootWithTitleSource(ctx, "agent", "Cold child", "manual")
		if createErr != nil {
			t.Fatal(createErr)
		}
		admission := seam.ChildAdmission{SchemaVersion: seam.ChildAdmissionSchema, WorkOriginID: seam.NewOpaqueID(), CommandID: seam.NewOpaqueID(),
			OperationID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID(), Producer: producer, ProducerRevision: 1,
			Source: parent, Destination: parent, Child: child, CreatedAt: time.Now().UTC()}
		childCommand := seam.ChildCreateCommand{CommandID: admission.CommandID, ProducerRevision: admission.ProducerRevision, Source: parent,
			Destination: parent, ChildStandingAgentID: child.StandingAgentID, Input: seam.TextContent("synthetic work")}
		if err := s.saveChildOrigin(childOriginRecord{Admission: admission, Command: canonicalChildCommand{ChildCreateCommand: childCommand}}); err != nil {
			t.Fatal(err)
		}
		cmd := seam.WorkDispatchCommand{CommandID: seam.NewOpaqueID(), WorkOriginID: admission.WorkOriginID, ProducerRevision: 1,
			ExpectedConfigRevision: 1, Target: child, Stream: true}
		accepted := seam.Accepted{Envelope: seam.Envelope{SchemaVersion: seam.SchemaAccepted, OperationID: seam.NewOpaqueID(), CreatedAt: time.Now().UTC()},
			CommandID: cmd.CommandID, ConversationID: child.ConversationID, StandingAgentID: child.StandingAgentID,
			ConversationHeadID: child.HeadID, ExpectedConversationGeneration: child.Generation, MessageID: seam.NewOpaqueID(),
			MessageGeneration: 1, ReceiptID: seam.NewOpaqueID(), State: seam.AcceptanceAccepted}
		origin := seam.AcceptedOrigin{Kind: "work", AttachmentCoordinate: seam.AttachmentCoordinate{ConversationID: child.ConversationID},
			Work: &seam.AcceptedWorkOrigin{WorkOriginID: admission.WorkOriginID, OriginOperationID: admission.OperationID, InvocationID: seam.NewOpaqueID(), OriginKind: "child", Producer: producer}}
		if i == 1 {
			accepted.State = seam.AcceptanceRejected
			accepted.Error = &seam.TypedError{Code: seam.CodeConfigInvalid, Message: "synthetic refusal"}
			d := seam.WorkAdmissionDecision{SchemaVersion: seam.WorkAdmissionDecisionSchema, DecisionID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID(),
				WorkOriginID: admission.WorkOriginID, Command: cmd, Observation: accepted, Outcome: seam.OutcomeFailed, CreatedAt: time.Now().UTC()}
			if err := s.transcriptFiles.appendWorkDecision(ctx, string(child.ConversationID), producer, d); err != nil {
				t.Fatal(err)
			}
		} else {
			raw, _ := json.Marshal(accepted)
			if i == 0 {
				_, err = s.transcriptFiles.AppendWorkAdmission(ctx, string(child.ConversationID), string(accepted.OperationID), int64(child.Generation), raw, origin, cmd)
			} else {
				_, err = s.transcriptFiles.AppendAdmission(ctx, string(child.ConversationID), string(accepted.OperationID), int64(child.Generation), raw, origin)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		manifest.Entries = append(manifest.Entries, coldWorkEntry{Command: cmd, Accepted: accepted, Admission: admission})
	}
	return manifest
}
