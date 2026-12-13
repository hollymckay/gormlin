package conversation

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Children an earlier process left running, one with only a retained refusal,
// one with an admission history an earlier version wrote, and one whose record
// holds a publication record that does not match its result, load and are
// settled at start like any other child: none blocks the load or the start,
// each is interrupted with its outcome recorded, the unsent result stays on
// its child, and the start reads no retained transcript history.
func TestStartSettlesEarlierVersionChildrenWithoutReadingHistory(t *testing.T) {
	ctx := context.Background()
	root, h := openTestHomes(t)
	s := NewStore(h, nil)
	if err := s.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	manifest := writeColdWorkFixture(t, ctx, s)
	legacy := manifest.Entries[2].Admission
	job, err := h.Jobs.Read(string(legacy.WorkOriginID))
	if err != nil {
		t.Fatal(err)
	}
	var rec childOriginRecord
	if err = json.Unmarshal(job.Body, &rec); err != nil {
		t.Fatal(err)
	}
	obs := seam.ChildResultObservation{SchemaVersion: seam.ChildResultSchema, ResultID: "earlier-result", ReceiptID: "earlier-receipt", ResultSequence: 1,
		ChildWorkOriginID: legacy.WorkOriginID, Producer: legacy.Producer, Parent: manifest.Parent, Child: legacy.Child, Outcome: seam.OutcomeCompleted,
		Source: seam.ChildResultSource{Kind: childSourceConversation, OperationID: "earlier-operation", ReceiptID: "earlier-source"}}
	rec.Results = []seam.ChildResultObservation{obs}
	rec.PublicationProgress = []childPublicationProgress{{Phase: "activating", Publication: seam.ChildResultPublication{ResultID: obs.ResultID}}}
	if job.Body, err = json.Marshal(rec); err != nil {
		t.Fatal(err)
	}
	if err = h.Jobs.Write(job); err != nil {
		t.Fatal(err)
	}

	dropProcessChildState(t, s)
	if _, err = h.Jobs.MarkInterrupted(); err != nil {
		t.Fatal(err)
	}
	s = NewStore(h, nil)
	if err = s.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	if err = s.LoadChildOrigins(); err != nil {
		t.Fatalf("a record an earlier version wrote blocked the children: %v", err)
	}
	got, err := s.SettleChildrenAtStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("start: %+v", got)
	if got.SettledNow[RestartLeftUnfinished] != 3 || got.Interrupted != 3 || got.ResultsFound != 1 || got.Unsaved != 0 {
		t.Fatalf("start: %+v", got)
	}
	if !s.ChildResultSettled(obs.ResultID) || s.ChildOriginWaiting(legacy.WorkOriginID) != 0 {
		t.Fatal("the unsent result of the earlier process is still owed to its parent")
	}
	for _, entry := range manifest.Entries {
		settled, err := h.Jobs.Read(string(entry.Admission.WorkOriginID))
		if err != nil {
			t.Fatal(err)
		}
		var after childOriginRecord
		if err = json.Unmarshal(settled.Body, &after); err != nil || after.RestartSettled == nil || settled.State != jobfiles.StateInterrupted {
			t.Fatalf("child %s: %s %+v %v", entry.Admission.WorkOriginID, settled.State, after.RestartSettled, err)
		}
		interrupted := false
		for _, result := range after.Results {
			interrupted = interrupted || (result.Source.Kind == childSourceRestart && result.Outcome == seam.OutcomeInterrupted)
		}
		if !interrupted {
			t.Fatalf("child %s has no interrupted outcome: %+v", entry.Admission.WorkOriginID, after.Results)
		}
	}
}
