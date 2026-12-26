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

// The archive is read once per process: the first call fills the jobs-by-run index from it; a job written since is
// in the index from its write, so a later call neither lists nor opens the archive again (gormlin_bugs:270).
func TestArchivedJobsAreOpenedOncePerProcess(t *testing.T) {
	r := newArchiveRig(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		r.command(fmt.Sprintf("j%d", i), "run1", i)
		if err := r.h.Jobs.Archive(fmt.Sprintf("j%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.s.JobsForRun(ctx, "run1"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.logs.String(), "archived command jobs read for the job list") || !strings.Contains(r.logs.String(), "read=5") {
		t.Fatalf("the first call should read the 5 archived jobs:\n%s", r.logs.String())
	}
	r.logs.Reset()
	r.command("j5", "run1", 5)
	if err := r.h.Jobs.Archive("j5"); err != nil {
		t.Fatal(err)
	}
	got, err := r.s.JobsForRun(ctx, "run1")
	if err != nil || len(got) != 6 || strings.Contains(r.logs.String(), "archived command jobs read") {
		t.Fatalf("the run's jobs should come from the index, the new one included, without reading the archive: %d jobs %v\n%s", len(got), err, r.logs.String())
	}
}
