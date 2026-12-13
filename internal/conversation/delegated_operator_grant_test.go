package conversation

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestDelegatedConversationGrantReopensWithoutAnActiveAssignment(t *testing.T) {
	dir, stage := os.Getenv("GORMLIN_CONVERSATION_GRANT_HOME"), os.Getenv("GORMLIN_CONVERSATION_GRANT_STAGE")
	if stage == "" {
		dir = t.TempDir()
		for _, name := range []string{"write", "reopen"} {
			cmd := exec.Command(os.Args[0], "-test.run=^TestDelegatedConversationGrantReopensWithoutAnActiveAssignment$", "-test.count=1")
			cmd.Env = append(os.Environ(), "GORMLIN_CONVERSATION_GRANT_HOME="+dir, "GORMLIN_CONVERSATION_GRANT_STAGE="+name)
			hideWorkReplayProcess(cmd)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", name, err, output)
			}
		}
		return
	}
	ctx := context.Background()
	home, err := homes.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(home, nil)
	if err = store.EnableTranscriptFiles(filepath.Join(dir, "transcripts")); err != nil {
		t.Fatal(err)
	}
	child := seam.ConversationCoordinate{ConversationID: "grant-child", HeadID: "child-head", StandingAgentID: "helper"}
	successor := seam.ConversationCoordinate{ConversationID: "grant-successor", HeadID: "successor-head", StandingAgentID: "helper"}
	grant := &seam.OperatorGrantSnapshot{PrincipalID: "operator", ConversationID: "original-parent", StandingAgentID: "parent-agent",
		PermissionTier: seam.ResolvedPermissionTier{Tier: seam.PermissionTierPlan, ConfigRevision: seam.ConfigRevisionInt(1)}, PermissionCeiling: seam.PermissionTierPlan, WorkspaceRoot: dir}
	if stage == "write" {
		if _, err = createRootWithTitleSourceAt(ctx, child, "Known helper", "explicit", conversationChildAuthority{WorkOriginID: "original-assignment", Grant: grant}); err != nil {
			t.Fatal(err)
		}
		files := store.transcriptFiles
		// An obsolete wake minted the wrong scope. It cannot supersede the
		// immutable child marker, even after the roster has gone away.
		oldWake := &seam.OperatorGrantSnapshot{PrincipalID: "operator", ConversationID: child.ConversationID, StandingAgentID: child.StandingAgentID,
			PermissionTier: seam.ResolvedPermissionTier{Tier: seam.PermissionTierFull, ConfigRevision: seam.ConfigRevisionInt(2)}, PermissionCeiling: seam.PermissionTierFull}
		origin := seam.AcceptedOrigin{Kind: "work", Work: &seam.AcceptedWorkOrigin{OriginKind: "wake"}}
		if _, err = files.AppendAdmission(ctx, string(child.ConversationID), "old-wake", 0, json.RawMessage(`{}`), origin, oldWake); err != nil {
			t.Fatal(err)
		}
		// A successor's root names the helper it continues.
		if err = files.AppendFact(ctx, string(successor.ConversationID), factRoot, ConversationRoot{
			StandingAgentID: string(successor.StandingAgentID), OperatorGrantCoverage: 1, RolloverPredecessor: child.ConversationID}); err != nil {
			t.Fatal(err)
		}
		fact := rolloverFact{View: seam.ContextRollover{CommandID: "committed-rollover", Phase: "committed", Predecessor: child, Successor: &successor}}
		if err = files.AppendFact(ctx, string(successor.ConversationID), factRollover, fact); err != nil {
			t.Fatal(err)
		}
		if err = files.moveToArchive(string(child.ConversationID)); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, id := range []seam.OpaqueID{child.ConversationID, successor.ConversationID} {
		got, delegated, err := store.ReadDelegatedConversationGrant(ctx, id)
		if err != nil || !delegated || !reflect.DeepEqual(got, grant) {
			t.Fatalf("%s: grant=%+v delegated=%v err=%v", id, got, delegated, err)
		}
	}
}

func TestLegacyStandaloneGrantLookupDoesNotReadItsLongTail(t *testing.T) {
	ctx := context.Background()
	store, _, _ := rehomeFixture(t)
	files := store.transcriptFiles
	id := seam.OpaqueID("legacy-standalone-with-long-tail")
	if err := files.AppendFact(ctx, string(id), factRoot, ConversationRoot{StandingAgentID: "agent", AdmissionCoverageVersion: 1}); err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, string(id), factHead, makeHead(string(id), "head", 0, "", time.Time{})); err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, string(id), factMeta, ConversationMeta{Title: "Legacy main", TitleSource: "preserved", RootID: string(id), Revision: 1}); err != nil {
		t.Fatal(err)
	}
	path, _, err := files.path(string(id))
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	// A huge/torn body is deliberately unreadable. Classification must
	// finish before reading it, not mistake a healthy root for a new helper.
	_, err = f.WriteString(`{"kind":"message","message":"` + strings.Repeat("x", 2<<20))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("write: %v close: %v", err, closeErr)
	}
	if grant, known, err := store.ReadDelegatedConversationGrant(ctx, id); grant != nil || known || err != nil {
		t.Fatalf("looked past the setup: grant=%+v child=%v err=%v", grant, known, err)
	}
}
