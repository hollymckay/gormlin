package jobs

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"

	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type archiveRig struct {
	t     *testing.T
	h     *homes.Homes
	s     *Store
	logs  *bytes.Buffer
	stamp time.Time
}

func newArchiveRig(t *testing.T) *archiveRig {
	t.Helper()
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return &archiveRig{t: t, h: h, s: NewStore(h, log), logs: logs, stamp: time.Now().UTC()}
}

// command saves a finished command job started by a DAG run (run "" for none).
func (r *archiveRig) command(id, run string, age int) {
	r.t.Helper()
	target := seam.JobTarget{JobID: seam.OpaqueID(id), JobAttemptID: "attempt"}
	rec := seam.JobRecord{JobTarget: target, ReceiptID: "receipt", State: seam.JobTerminal, Outcome: seam.JobSucceeded,
		CreatedAt: r.stamp.Add(time.Duration(age) * time.Minute), UpdatedAt: r.stamp}
	rec.Producer.HostID = "host"
	if run != "" {
		rec.Producer.Upstream = &seam.JobUpstream{RunID: seam.OpaqueID(run), TaskID: "task"}
	}
	if err := r.s.save(body{Record: rec}); err != nil {
		r.t.Fatal(err)
	}
}

// A cold read of one run must not fill the archive list (gormlin_bugs:270).
// A legacy profile requires explicit preparation; admission maintains it thereafter.
func TestArchivedJobsForRunUseDurableMembership(t *testing.T) {
	r := newArchiveRig(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		r.command(fmt.Sprintf("j%d", i), "run1", i)
		if err := r.h.Jobs.Archive(fmt.Sprintf("j%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	r.command("other", "run2", 1)
	if _, err := r.s.JobsForRun(ctx, "run1"); err == nil {
		t.Fatal("unprepared membership treated as complete")
	}
	if err := PrepareRunIndex(ctx, r.h.Files, r.h.Jobs); err != nil {
		t.Fatal(err)
	}
	got, err := r.s.JobsForRun(ctx, "run1")
	if err != nil || len(got) != 5 || got[0].JobID != "j0" || strings.Contains(r.logs.String(), "archived command jobs read for the job list") {
		t.Fatalf("cold read: %d jobs, %v\n%s", len(got), err, r.logs.String())
	}
	admitted, err := r.s.Admit(ctx, seam.JobStartIntent{Producer: seam.JobProducer{OperationID: "op", ToolCallID: "tool", Upstream: &seam.JobUpstream{RunID: "run1"}}})
	if err != nil {
		t.Fatal(err)
	}
	job := admitted.Job
	if _, err := r.s.Settle(ctx, job.JobTarget, job.Owner, seam.JobSettlement{Outcome: seam.JobFailed, ReasonCode: "no_process", NoProcessCreated: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.h.Jobs.Archive(string(job.JobID)); err != nil {
		t.Fatal(err)
	}
	cold := NewStore(r.h, r.s.log)
	got, err = cold.JobsForRun(ctx, "run1")
	if err != nil || len(got) != 6 || strings.Contains(r.logs.String(), "archived command jobs read for the job list") {
		t.Fatalf("membership after admission and archive: %d jobs, %v\n%s", len(got), err, r.logs.String())
	}
	removed, _, err := r.h.Jobs.ReadRetained("j0")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.h.Jobs.Delete("j0", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := cold.JobsForRun(ctx, "run1"); err == nil {
		t.Fatal("unexplained missing command treated as deleted")
	}
	r.s.JobDeleted(removed)
	if got, err := cold.JobsForRun(ctx, "run1"); err != nil || len(got) != 5 {
		t.Fatalf("after delete receipt: %d jobs, %v", len(got), err)
	}
}
