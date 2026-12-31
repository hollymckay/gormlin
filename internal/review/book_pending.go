package review

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Only this file is read unconditionally. A chat change still awaiting a
// decision needs just its identity for the page's startup "shown" query.
const pendingPath = "jobs-index/review-pending.json"

type pendingRun struct {
	Creating bool          `json:"creating,omitempty"`
	Recover  bool          `json:"recover,omitempty"`
	Shown    seam.OpaqueID `json:"shown,omitempty"`
	Created  time.Time     `json:"created"`
}

type pendingFile struct {
	Version int                   `json:"version"`
	Runs    map[string]pendingRun `json:"runs"`
}

func (p pendingRun) newer(other pendingRun) bool {
	return p.Shown != "" && (other.Shown == "" || p.Created.After(other.Created) || p.Created.Equal(other.Created) && p.Shown > other.Shown)
}

func interruptedState(state string) bool {
	switch state {
	case "running", "ref_pending", "launching", "reconciling", "repairing_index", "repairing_revert", "cancel_requested":
		return true
	}
	return false
}

func obligations(run string, file runFile) (p pendingRun) {
	if chatRun(seam.OpaqueID(run)) {
		for _, row := range file.Proposals {
			next := pendingRun{Shown: row.Proposal.ID, Created: row.Proposal.CreatedAt}
			if row.Proposal.State == "proposed" && next.newer(p) {
				p = next
			}
		}
	}
	for _, a := range file.Actions {
		if a.State == "queued" || interruptedState(a.State) {
			p.Recover = true
			break
		}
	}
	return p
}

func (b *book) readPending() error {
	if b.pending != nil || b.files == nil {
		return nil
	}
	var doc pendingFile
	err := b.files.ReadJSON(pendingPath, &doc)
	if errors.Is(err, os.ErrNotExist) {
		// Pre-index Jobs profiles require offline preparation. Keep the
		// first atomic write outside reviews/ so even a crash creating the
		// index cannot masquerade as an existing book with a lost index.
		dir, e := b.files.Path(chatFolder)
		if e != nil {
			return e
		}
		if _, e = os.Stat(dir); errors.Is(e, os.ErrNotExist) {
			doc = pendingFile{Version: 1, Runs: make(map[string]pendingRun)}
			if err := b.files.WriteJSON(pendingPath, doc); err != nil {
				return fmt.Errorf("review: initialize pending runs: %w", err)
			}
			b.pending = doc.Runs
			b.log.Info("review recovery index new", "module", "review", "cause", "no review home")
			return nil
		} else if e != nil {
			return e
		}
	}
	if err != nil {
		return fmt.Errorf("review: read pending runs (use --prepare-job-recovery): %w", err)
	}
	if doc.Version != 1 || doc.Runs == nil {
		return errors.New("review: invalid pending index; use --prepare-job-recovery")
	}
	for id, p := range doc.Runs {
		if !validRunName(id) || (!p.Recover && p.Shown == "") || (p.Shown != "" && !chatRun(seam.OpaqueID(id))) {
			return errors.New("review: invalid pending entry; use --prepare-job-recovery")
		}
	}
	b.pending = doc.Runs
	return nil
}

func (b *book) savePending() error {
	return b.files.WriteJSON(pendingPath, pendingFile{Version: 1, Runs: b.pending})
}

func (b *book) setPending(run string, p pendingRun) {
	if p == (pendingRun{}) {
		delete(b.pending, run)
	} else {
		b.pending[run] = p
	}
}

// Reserve recovery BEFORE changing either an effect or a release gate. A
// crash can leave one extra ID, never a queued effect without its ID. Lookup
// hints also precede the record; only the record can authorize an operation.
func (b *book) retainRun(run string, file runFile) error {
	if b.files == nil {
		return b.writeRun(run, file)
	}
	old := b.pending[run]
	if !old.Recover {
		_, retained := b.runs[run]
		b.pending[run] = pendingRun{Creating: !retained, Recover: true, Shown: old.Shown, Created: old.Created}
		if err := b.savePending(); err != nil {
			b.setPending(run, old)
			return fmt.Errorf("reserve recovery: %w", err)
		}
	}
	if err := b.indexKeys(run, file); err != nil {
		return err
	}
	if err := b.writeRun(run, file); err != nil {
		return err
	}
	// The admission is now durable. Never tell admit to roll it back because
	// a derived file failed: keep the write-ahead ID for exact repair.
	b.finishPending(run, file)
	return nil
}

func (b *book) finishPending(run string, file runFile) {
	next := obligations(run, file)
	// Loaded rows answer the release gate while the effect is in flight.
	// Only publish the compact gate before clearing the last reservation.
	var err error
	if !next.Recover {
		if err = b.writeCleanup(run, file); err != nil {
			next.Recover = true
		}
	}
	if next != b.pending[run] {
		b.setPending(run, next)
		if err == nil {
			err = b.savePending()
		}
	}
	if err != nil {
		b.log.Warn("review recovery finalization failed", "module", "review", "run_id", run, "cause", err.Error(), "effect", "review retained; retry from exact pending run on restart")
	}
}

// PrepareRecovery is the exclusive, offline legacy import. Archived reviews
// need lookup keys too, but remain inactive until the job is restored. Publish
// the pending set only after every source and derived record succeeded.
func PrepareRecovery(ctx context.Context, files *filestore.Store, jobs *jobfiles.Store) error {
	if files == nil || jobs == nil {
		return errors.New("review: preparation needs both file stores")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b := newBook(jobs, slog.Default())
	b.files, b.pending = files, make(map[string]pendingRun)
	active, err := b.listRuns()
	if err != nil {
		return err
	}
	archived, err := jobs.ArchivedIDs(ctx, "dag")
	if err != nil {
		return err
	}
	for i, run := range append(active, archived...) {
		if err := ctx.Err(); err != nil {
			return err
		}
		var file runFile
		if err := b.readRun(run, &file); err != nil {
			if i >= len(active) && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("review: prepare %s: %w", run, err)
		}
		if err := file.checkRows(run); err != nil {
			return err
		}
		// A release decision must never be derived from a file whose
		// integrity would have refused cleanup under the old load gate.
		for _, row := range file.Proposals {
			if err := row.Proposal.verifyOrigin(); err != nil {
				return fmt.Errorf("review: prepare %s proposal %s: %w", run, row.Proposal.ID, err)
			}
		}
		if err := b.indexKeys(run, file); err != nil {
			return fmt.Errorf("review: prepare %s: %w", run, err)
		}
		if err := b.writeCleanup(run, file); err != nil {
			return fmt.Errorf("review: prepare %s: %w", run, err)
		}
		b.setPending(run, obligations(run, file))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.savePending(); err != nil {
		return err
	}
	b.log.InfoContext(ctx, "review recovery prepared", "module", "review", "active", len(active), "archived_jobs", len(archived), "pending", len(b.pending))
	return nil
}
