package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// rosterMetaFixture makes n admitted children the way child admission does:
// each child transcript states its root, head and meta (createRootWithTitleSourceAt),
// then its lineage (setConversationLineage), and each has its assignment job.
func rosterMetaFixture(t *testing.T, n int) (*Store, *homes.Homes) {
	t.Helper()
	root := t.TempDir()
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, nil)
	if err = s.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	files := s.transcriptFiles
	owner := rosterOwner("p", "r", "parent-conv")
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		id := seam.OpaqueID(fmt.Sprintf("roster-meta-%04d", i))
		child := string(id) + "-child"
		facts := []struct {
			name  string
			value any
		}{
			{factRoot, ConversationRoot{StandingAgentID: "child-agent", CreatedAt: base}},
			{factHead, makeHead(child, child+"-h0", 0, "", base)},
			{factMeta, ConversationMeta{Title: "child " + string(id), TitleSource: "operator", Revision: 1, RootID: child}},
			{factMeta, ConversationMeta{Title: "child " + string(id), TitleSource: "operator", Revision: 1, RootID: "parent-conv", ParentID: "parent-conv"}},
		}
		for _, fact := range facts {
			if err := files.AppendFact(ctx, child, fact.name, fact.value); err != nil {
				t.Fatal(err)
			}
		}
		admission := seam.ChildAdmission{WorkOriginID: id, OperationID: seam.OpaqueID(fmt.Sprintf("op-%d", i)), Producer: owner, ProducerRevision: 1,
			Source: seam.ConversationCoordinate{ConversationID: owner.ConversationID, StandingAgentID: owner.StandingAgentID},
			Child:  seam.ConversationCoordinate{ConversationID: seam.OpaqueID(child), StandingAgentID: "child-agent"}, CreatedAt: base.Add(time.Duration(i) * time.Second)}
		body, err := json.Marshal(childOriginRecord{Admission: admission})
		if err != nil {
			t.Fatal(err)
		}
		if err = h.Jobs.Write(jobfiles.Job{ID: string(id), Kind: childJobKind, State: jobfiles.StateRunning, CreatedAt: admission.CreatedAt, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	return s, h
}

// coldStore drops every parsed transcript and every in-memory summary: what a
// restart, or a parse cache that evicted them all, leaves.
func coldStore(s *Store) {
	refreshTranscriptFiles(s.transcriptFiles)
	summaryBooks.Delete(summaryBookKey(s.transcriptFiles.root))
}

// readWholeRoster reads every page as the Board does and returns the rows by child.
func readWholeRoster(t *testing.T, s *Store) map[seam.OpaqueID]seam.WorkerRosterRow {
	t.Helper()
	rows := map[seam.OpaqueID]seam.WorkerRosterRow{}
	cursor := ""
	for {
		page, err := s.ReadWorkerRoster(context.Background(), "p", "", cursor, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range page.Rows {
			rows[row.ConversationID] = row
		}
		if page.NextCursor == "" {
			return rows
		}
		cursor = page.NextCursor
	}
}
