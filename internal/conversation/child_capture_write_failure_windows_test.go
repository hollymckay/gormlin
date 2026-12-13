//go:build windows

package conversation

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// holdJobFile keeps the child's job file open without delete sharing, so the
// replacement rename of that file fails the way an antivirus scan or an indexer
// holding it does. The returned func lets go.
func holdJobFile(t *testing.T, p *restartProfile, origin seam.OpaqueID) func() {
	t.Helper()
	path, err := p.h.Files.Path("jobs/child/" + string(origin) + ".json")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			f.Close()
		}
	}
	t.Cleanup(release)
	return release
}

// The worker's result is captured and published although the write of its job
// file failed: the result is in memory, the failure is a WARN, and the job file
// is written again afterwards without a second record of the result.
func TestChildResultPublishesAfterItsJobWriteFailed(t *testing.T) {
	old := childResultPersistDelays
	childResultPersistDelays = []time.Duration{50 * time.Millisecond, 100 * time.Millisecond}
	t.Cleanup(func() { childResultPersistDelays = old })
	ctx := context.Background()
	p := newRestartProfile(t, ctx)
	logs := &recordedLog{}
	p.log = slog.New(logs)
	p.restart(t, false)
	c := p.admitChild(t, ctx, p.producerIdentity(seam.DAGRunWorkProducerKind, "run-write-failure"), "worker", true)
	origin := c.admission.WorkOriginID
	release := holdJobFile(t, p, origin)

	producer := p.producer(t, ctx, c.admission.Producer)
	source := seam.ChildResultSource{Kind: childSourceProvider, OperationID: c.accepted.OperationID, ReceiptID: c.accepted.ReceiptID}
	command := seam.ChildResultCaptureCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: 1, ChildWorkOriginID: origin, Source: source}
	obs, err := p.s.CaptureChildResult(ctx, producer, command)
	if err != nil || obs.ResultID == "" {
		t.Fatalf("capture after a failed job write: %+v %v", obs, err)
	}
	if rec, _ := savedChildResults(t, p, origin); len(rec.Results) != 0 {
		t.Fatalf("the failed write reached the file (%d results); the failure was not injected", len(rec.Results))
	}
	warn, ok := logs.find("conversation.child.result_write_failed")
	if !ok || warn["result_id"] == "" || warn["cause"] == "" {
		t.Fatalf("no WARN naming the failed write: %v %v", warn, ok)
	}
	if err = checkPendingChildCaptureOrigin(mustRoot(t, p), origin); err != nil {
		t.Fatalf("the failed write left the capture pending: %v", err)
	}
	if page, err := p.s.ReadPendingChildResults(ctx, producer, 0, 25); err != nil || len(page.Results) != 1 {
		t.Fatalf("the captured result is not readable: %+v %v", page, err)
	}
	// The same source again is the same result, not a second one.
	again, err := p.s.CaptureChildResult(ctx, producer, seam.ChildResultCaptureCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: 1, ChildWorkOriginID: origin, Source: source})
	if err != nil || again.ResultID != obs.ResultID {
		t.Fatalf("replay after a failed write: %+v %v", again, err)
	}
	release()

	if _, err = p.s.PublishChildResult(ctx, producer, seam.ChildResultPublishCommand{CommandID: seam.NewOpaqueID(), ProducerRevision: 1,
		ResultID: obs.ResultID, Parent: p.parent, ExpectedConfigRevision: 1, Binding: restartFixtureBinding}); err != nil {
		t.Fatalf("publish after a failed job write: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec, state := savedChildResults(t, p, origin)
		if len(rec.Results) == 1 && rec.Results[0].ResultID == obs.ResultID {
			if state == jobfiles.StateRunning {
				t.Fatalf("the job file holds the result but not its state: %s", state)
			}
			break
		}
		if len(rec.Results) > 1 || time.Now().After(deadline) {
			t.Fatalf("job file holds %d results, want exactly the one captured", len(rec.Results))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func mustRoot(t *testing.T, p *restartProfile) string {
	t.Helper()
	root, err := p.s.childCapturePendingRoot()
	if err != nil {
		t.Fatal(err)
	}
	return root
}
