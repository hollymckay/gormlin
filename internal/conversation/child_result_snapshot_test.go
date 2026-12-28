package conversation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A child result captured by an earlier process is written to its child's job
// file with the whole run. At load this process keeps only the small
// observation plus the retained job snapshot (no transcript is involved), and
// the public observation read must still answer with the original uncut run in
// both modes: IncludeRun=false, where the run is not wanted from a transcript,
// and IncludeRun=true. It must also survive a duplicate row (collapsed to the
// last row with the marker any row carried) and return a fresh run on every
// read, so a reader that mutates what it was given cannot corrupt the next
// answer. Replacing or dropping the result releases the snapshot backing it.
func TestReadChildResultObservationRestoresEarlierRunFromSnapshot(t *testing.T) {
	ctx := context.Background()
	_, h := openTestHomes(t)
	// No transcript files: the run exists only in the child's job file.
	s := NewStore(h, nil)
	child := seam.ConversationCoordinate{ConversationID: seam.NewOpaqueID(), StandingAgentID: "worker-agent", HeadID: seam.NewOpaqueID()}
	parent := seam.ConversationCoordinate{ConversationID: seam.NewOpaqueID(), StandingAgentID: "parent-agent", HeadID: seam.NewOpaqueID()}
	origin := seam.NewOpaqueID()
	producer := seam.WorkProducerIdentity{Kind: seam.DAGRunWorkProducerKind, ResourceID: seam.NewOpaqueID(), PrincipalID: "principal",
		StandingAgentID: child.StandingAgentID, ConversationID: child.ConversationID}
	run := seam.TextContent(strings.Repeat("the whole run ", 1400)) // >16 KiB: slimmable if a transcript held it
	resultID, receiptID, marker := seam.NewOpaqueID(), seam.NewOpaqueID(), seam.NewOpaqueID()
	obs := seam.ChildResultObservation{SchemaVersion: seam.ChildResultSchema, ResultID: resultID, ReceiptID: receiptID,
		ResultSequence: 1, ChildWorkOriginID: origin, Producer: producer, Child: child, Parent: parent,
		Source:  seam.ChildResultSource{Kind: childSourceProvider, OperationID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID()},
		Outcome: seam.OutcomeCompleted, Response: &run, CreatedAt: time.Now().UTC()}
	// A retried write left two rows for one result: the last row wins, and it
	// inherits the closeout marker only the earlier row carried.
	earlierRow := obs
	earlierRow.CloseoutRolloverCommandID = marker
	lastRow := obs
	rec := childOriginRecord{
		Admission: seam.ChildAdmission{SchemaVersion: seam.ChildAdmissionSchema, WorkOriginID: origin, CommandID: seam.NewOpaqueID(),
			OperationID: seam.NewOpaqueID(), ReceiptID: seam.NewOpaqueID(), Producer: producer, ProducerRevision: 1,
			Source: parent, Destination: parent, Child: child, CreatedAt: time.Now().UTC()},
		Results: []seam.ChildResultObservation{earlierRow, lastRow},
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	notify := func() {}
	job := jobfiles.Job{ID: string(origin), Kind: childJobKind, Title: "earlier child", State: jobfiles.StateRunning,
		Owner:     jobfiles.Owner{ConversationID: string(parent.ConversationID), StandingAgentID: string(child.StandingAgentID)},
		CreatedAt: time.Now().UTC(), Body: body}
	if created, werr := h.Jobs.WriteIfAbsentDeferred(job, &notify); werr != nil || !created {
		t.Fatalf("write the earlier child job: created=%v err=%v", created, werr)
	}
	if err = s.LoadChildOrigins(); err != nil {
		t.Fatal(err)
	}
	st, err := s.children()
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	projected := st.results[resultID]
	backing := st.runs[resultID]
	st.mu.Unlock()
	if backing == nil {
		t.Fatal("the earlier child's result was not backed by its retained job snapshot")
	}
	if projected.Response != nil {
		t.Fatal("the earlier child's run was held in process instead of projected")
	}
	if projected.CloseoutRolloverCommandID != marker {
		t.Fatalf("the collapsed row lost its closeout marker: got %q want %q", projected.CloseoutRolloverCommandID, marker)
	}

	read := func(includeRun bool) seam.ChildResultObservation {
		t.Helper()
		out, readErr := s.ReadChildResultObservation(ctx, seam.ChildResultObservationRequest{ResultID: resultID, IncludeRun: includeRun})
		if readErr != nil {
			t.Fatalf("read observation (include_run=%v): %v", includeRun, readErr)
		}
		if out.Response == nil || len(out.Response.Blocks) != 1 || out.Response.Blocks[0].Text != run.Blocks[0].Text {
			t.Fatalf("read observation (include_run=%v) did not restore the whole original run", includeRun)
		}
		if out.CloseoutRolloverCommandID != marker {
			t.Fatalf("read observation (include_run=%v) dropped the closeout marker: got %q want %q", includeRun, out.CloseoutRolloverCommandID, marker)
		}
		return out
	}
	first := read(false)
	read(true)

	// A reader that mutates the run it was handed gets the original again.
	first.Response.Blocks[0].Text = "mutated by the reader"
	read(false)

	// Replacing the result drops the snapshot that backed the earlier run.
	later := seam.TextContent("a later capture of the same result")
	replacement := obs
	replacement.Response = &later
	st.mu.Lock()
	st.setResultLocked(replacement)
	_, stillBacked := st.runs[resultID]
	st.mu.Unlock()
	if stillBacked {
		t.Fatal("replacing the earlier result left its old run snapshot in memory")
	}
	replaced, err := s.ReadChildResultObservation(ctx, seam.ChildResultObservationRequest{ResultID: resultID})
	if err != nil {
		t.Fatalf("read the replaced result: %v", err)
	}
	if replaced.Response == nil || len(replaced.Response.Blocks) != 1 || replaced.Response.Blocks[0].Text != later.Blocks[0].Text {
		t.Fatal("the replaced result did not read back as what replaced it")
	}

	// Dropping the child drops its result and the snapshot backing it.
	if err = s.JobDropped(string(origin), false); err != nil {
		t.Fatalf("drop the earlier child: %v", err)
	}
	st.mu.Lock()
	_, keptBacking := st.runs[resultID]
	_, keptResult := st.results[resultID]
	st.mu.Unlock()
	if keptBacking || keptResult {
		t.Fatal("dropping the earlier child left its result or run snapshot behind")
	}
	if _, err = s.ReadChildResultObservation(ctx, seam.ChildResultObservationRequest{ResultID: resultID}); err == nil {
		t.Fatal("a dropped result still reads")
	}
}
