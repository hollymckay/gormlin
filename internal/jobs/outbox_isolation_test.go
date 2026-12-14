package jobs

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func outboxIsolationFixture(t *testing.T) (*Store, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return NewStore(h, log), &logs
}

func finishOutboxIsolationJob(t *testing.T, s *Store, jobID seam.OpaqueID) (seam.JobTarget, seam.JobResultOutboxRecord) {
	t.Helper()
	target := seam.JobTarget{JobID: jobID, JobAttemptID: "attempt"}
	owner := seam.HostProcessIdentity{MachineID: "machine", PID: 7, CreationToken: "token"}
	at := time.Now().UTC()
	b := body{Record: seam.JobRecord{JobTarget: target, JobStartIntent: seam.JobStartIntent{Owner: owner}, ReceiptID: "receipt", State: seam.JobRunning, CreatedAt: at, UpdatedAt: at},
		Waiter: &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}},
			State: seam.JobWaiterTransferred, TransferCommandID: "transfer"}}
	if err := s.save(b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Settle(context.Background(), target, owner, seam.JobSettlement{Outcome: seam.JobInterrupted, ReasonCode: "interrupted"}); err != nil {
		t.Fatal(err)
	}
	_, row, err := s.ReadForeground(context.Background(), target)
	if err != nil || row == nil {
		t.Fatalf("retained result = %+v, %v", row, err)
	}
	return target, *row
}

func TestOutboxStaleProjectionDoesNotBlockHealthyDeliveries(t *testing.T) {
	ctx := context.Background()
	s, logs := outboxIsolationFixture(t)
	stale, original := finishOutboxIsolationJob(t, s, "stale-job")
	_, first := finishOutboxIsolationJob(t, s, "first-healthy")
	_, second := finishOutboxIsolationJob(t, s, "second-healthy")
	// A superseded wrapper-local view must never be published or overwrite its retained result.
	s.outbox[original.ResultID].Result.ReasonCode = "stale-projection"
	logs.Reset()
	rows, err := s.QueuedJobResults(ctx, 4)
	if err != nil || len(rows) != 2 || rows[0].ResultID != first.ResultID || rows[1].ResultID != second.ResultID {
		t.Fatalf("healthy results did not reach publisher in order: %v; %v", rows, err)
	}
	for _, row := range rows {
		if _, _, _, err := s.ReadJobResultSource(ctx, row.ResultID); err != nil {
			t.Fatalf("publisher could not read healthy source: %v", err)
		}
		pub := &seam.JobResultPublication{ResultID: row.ResultID, ReceiptID: "publication", Wake: seam.WakeAdmission{
			SchemaVersion: seam.WakeAdmissionSchema, WorkOriginID: "wake", CommandID: "command", OperationID: "operation",
			TraceID: "trace", ReceiptID: "wake-receipt", ProducerRevision: 1, WakeSequence: 1, Frame: seam.FrameCoordinate{FrameID: "frame"},
		}}
		recorded, err := s.RecordJobResultDelivery(ctx, row.ResultID, row.Revision, seam.JobResultDelivery{State: seam.JobResultEnrolled, Publication: pub})
		if err != nil || recorded.State != seam.JobResultEnrolled || !reflect.DeepEqual(recorded.Publication, pub) {
			t.Fatalf("healthy job delivery not recorded: %v; %v", recorded, err)
		}
	}
	for range 3 {
		rows, err = s.QueuedJobResults(ctx, 4)
		if len(rows) != 0 || err != nil {
			t.Fatalf("isolated projection retried: %v; %v", rows, err)
		}
	}
	// Reopen the result store to prove eviction was confined to its process-local queue.
	reopened := newStore(s.files, s.jobs, s.log)
	_, retained, err := reopened.ReadForeground(ctx, stale)
	if err != nil || retained == nil || !reflect.DeepEqual(*retained, original) {
		t.Fatalf("original result was changed or lost: %v; %v", retained, err)
	}
	// The regular recovery path can publish the durable row, not its stale projection.
	n, err := reopened.RebuildOutbox(ctx, func(_ context.Context, _ seam.OpaqueID, sourceRef string, _ time.Time) (bool, error) {
		return sourceRef != JobResultSourceRef(stale.JobID), nil
	})
	if err != nil || n != 1 {
		t.Fatalf("original did not rebuild for delivery: %d %v", n, err)
	}
	rows, err = reopened.QueuedJobResults(ctx, 4)
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0], original) {
		t.Fatalf("recovery published a stale or changed result: %v %v", rows, err)
	}
	var errors, warnings int
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "level=WARN") {
			warnings++
		}
		if !strings.Contains(line, "level=ERROR") {
			continue
		}
		errors++
		for _, marker := range []string{"job_id=stale-job", "result_id=" + string(original.ResultID), "ERR-JOB-CONFLICT"} {
			if !strings.Contains(line, marker) {
				t.Errorf("missing %q in %s", marker, line)
			}
		}
	}
	if errors != 1 || warnings != 0 {
		t.Fatalf("want one stale ERROR and no WARN; got %d ERROR %d WARN\n%s", errors, warnings, logs)
	}
}

func TestOutboxUnreadableRowWarnsOnceAndRecovers(t *testing.T) {
	ctx := context.Background()
	s, logs := outboxIsolationFixture(t)
	unreadable, original := finishOutboxIsolationJob(t, s, "unreadable")
	_, healthy := finishOutboxIsolationJob(t, s, "healthy")
	saved, err := s.jobs.Read(string(unreadable.JobID))
	if err != nil {
		t.Fatal(err)
	}
	corrupt := saved
	corrupt.Body = []byte(`"temporarily unreadable job body"`)
	if err = s.jobs.Write(corrupt); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	for range 4 {
		rows, retry, err := s.QueuedJobResultsForDelivery(ctx, 4)
		if err != nil || !retry || len(rows) != 1 || rows[0].ResultID != healthy.ResultID {
			t.Fatalf("read error held a healthy sibling or lost retry: %v %t %v", rows, retry, err)
		}
	}
	if err = s.jobs.Write(saved); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rows, retry, err := s.QueuedJobResultsForDelivery(ctx, 4)
		if err != nil || retry || len(rows) != 2 || rows[0].ResultID != original.ResultID {
			t.Fatalf("recovering the original did not end its retry: %v %t %v", rows, retry, err)
		}
	}
	out := logs.String()
	if strings.Count(out, "level=WARN msg=\"job result outbox row unreadable") != 1 ||
		!strings.Contains(out, "failures=3") || strings.Count(out, "level=INFO msg=\"job result outbox row recovered") != 1 ||
		strings.Contains(out, "level=ERROR") {
		t.Fatalf("unexpected streak levels: %s", out)
	}
}

func TestOutboxUnreadableRowWarnsAfterThirtySeconds(t *testing.T) {
	s, _ := outboxIsolationFixture(t)
	s.outboxOrder.reads = make(map[seam.OpaqueID]outboxReadStreak)
	at := time.Now()
	if level, _ := s.noteUnreadableOutboxRowLocked("elapsed", at); level != slog.LevelInfo {
		t.Fatal(level)
	}
	if level, n := s.noteUnreadableOutboxRowLocked("elapsed", at.Add(30*time.Second)); level != slog.LevelWarn || n != 2 {
		t.Fatalf("second failed read after 30 seconds: %v, %d", level, n)
	}
	if level, _ := s.noteUnreadableOutboxRowLocked("elapsed", at.Add(time.Minute)); level != slog.LevelInfo {
		t.Fatal(level)
	}
}
