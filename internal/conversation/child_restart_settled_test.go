package conversation

import (
	"context"
	"encoding/json"

	"os"
	"path/filepath"

	"testing"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (p *restartProfile) jobFile(t *testing.T, origin seam.OpaqueID) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(p.root, "jobs", "child", string(origin)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (p *restartProfile) childRecord(t *testing.T, origin seam.OpaqueID) (childOriginRecord, jobfiles.Job) {
	t.Helper()
	job, err := p.h.Jobs.Read(string(origin))
	if err != nil {
		t.Fatal(err)
	}
	var rec childOriginRecord
	if err = json.Unmarshal(job.Body, &rec); err != nil {
		t.Fatal(err)
	}
	return rec, job
}

// parentEvidence is the parent transcript's size and its inbox items in this
// process: what any delivery to the parent would change.
func (p *restartProfile) parentEvidence(t *testing.T) (int64, int) {
	t.Helper()
	path, _, err := p.s.transcriptFiles.path(string(p.parent.ConversationID))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f := p.s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	items := 0
	for _, r := range f.inbox {
		if r.item.ConversationID == p.parent.ConversationID {
			items++
		}
	}
	return info.Size(), items
}

// roster reads the worker list with every saved producer still open, as a
// Jobs run's producer is while its run exists.
func (p *restartProfile) roster(t *testing.T, ctx context.Context) map[seam.OpaqueID]seam.WorkerRosterRow {
	t.Helper()
	p.s.SetWorkerRosterProducerOpener(func(ctx, lifetime context.Context, wanted seam.WorkProducerIdentity) (*WorkProducer, error) {
		return p.s.NewWorkProducer(lifetime, wanted, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	})
	page, err := p.s.ReadWorkerRoster(ctx, "restart-principal", "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[seam.OpaqueID]seam.WorkerRosterRow{}
	for _, row := range page.Rows {
		if row.State == seam.WorkerRosterAdmitted {
			t.Fatalf("a child of an earlier run is shown waiting for its first run: %s", row.WorkOriginID)
		}
		rows[row.WorkOriginID] = row
	}
	return rows
}
