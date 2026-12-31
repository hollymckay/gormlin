package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// countedRun is a run's review file that also remembers how many bytes it was
// decoded from, so the load can say how much history it read.
type countedRun struct {
	runFile
	size int
}

func (c *countedRun) UnmarshalJSON(data []byte) error {
	c.size = len(data)
	return json.Unmarshal(data, &c.runFile)
}

// loadStats is the work done by recovery.
type loadStats struct {
	listed int   // pending IDs, not a sidecar listing
	loaded int   // runs read into the book
	bytes  int64 // JSON bytes decoded
}

// An archive stamp change invalidates only membership of loaded runs and
// dormant pending IDs. Never enumerate job history to answer this question.
func (b *book) sync() error {
	stamp := b.jobs.ArchiveStamp()
	if b.synced && stamp == b.stamp {
		return nil
	}
	if err := b.resync(); err != nil {
		b.resyncFailing.Fail(b.log, slog.LevelWarn, "resync", err.Error(), "review resync failed", "module", "review", "cause", err.Error(), "effect", "review operation refused until active membership is confirmed")
		return err
	}
	b.stamp, b.synced = stamp, true
	b.resyncFailing.Recover(b.log, "resync", "review resync recovered", "module", "review")
	return nil
}

func (b *book) resync() error {
	if err := b.readPending(); err != nil {
		return err
	}
	for run := range b.runs {
		if chatRun(seam.OpaqueID(run)) {
			continue
		}
		// Previously hydrated runs only need an active membership check,
		// not a second read of every DAG body on every archive stamp.
		var err error
		if b.files != nil {
			var name string
			name, err = b.files.Path(jobfiles.EnvelopePath("dag", run, false))
			if err == nil {
				_, err = os.Stat(name)
			}
		} else {
			_, err = b.jobs.Read(run)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err != nil {
			b.evict(run)
		}
	}
	var queued []string
	for run, p := range b.pending {
		if p.Recover {
			queued = append(queued, run)
		}
	}
	if !b.synced {
		b.stats.listed = len(queued)
	}
	slices.Sort(queued)
	for _, run := range queued {
		if err := b.ensureRun(run); err != nil {
			return err
		}
	}
	return nil
}

// ensureRun loads an exact active run. ReadSidecar alone would also accept
// archived jobs; their effects must stay dormant until restoration.
func (b *book) ensureRun(run string) error { return b.loadActive(run, false) }

// An absent or archived envelope means "no rows" for a query, but must
// refuse an append. WriteSidecar itself also accepts archived jobs.
func (b *book) loadActive(run string, appending bool) error {
	if _, ok := b.runs[run]; ok {
		return nil
	}
	if !validRunName(run) {
		return errors.New("review: invalid run id")
	}
	if !chatRun(seam.OpaqueID(run)) {
		job, err := b.jobs.Read(run)
		if errors.Is(err, os.ErrNotExist) {
			if appending {
				return err
			}
			if !b.pending[run].Recover {
				return nil
			}
			// A pending ID can leave the active folder through either
			// archive or delete. Do not open an archived body to tell.
			err = b.jobs.WithSidecarPathReadOnly(run, jobfiles.ReviewExt, func(string) error { return nil })
			if errors.Is(err, os.ErrNotExist) {
				return b.missing(run)
			}
			return err
		}
		if err != nil {
			return err
		}
		if job.Kind != "dag" {
			if appending {
				return errNotFound
			}
			return nil
		}
	}
	err := b.loadRun(run)
	if errors.Is(err, os.ErrNotExist) {
		if p, ok := b.pending[run]; ok && !p.Creating {
			return fmt.Errorf("review: missing retained source for pending run %s: %w", run, err)
		}
		return b.missing(run)
	}
	return err
}

func (b *book) missing(run string) error {
	if _, ok := b.pending[run]; !ok {
		return nil
	}
	b.log.Warn("review pending source absent", "module", "review", "run_id", run, "effect", "no effect replayed; dropping stale reservation")
	old := b.pending[run]
	delete(b.pending, run)
	if err := b.savePending(); err != nil {
		b.pending[run] = old
		return err
	}
	return nil
}

// Only an explicit, unfiltered history request asks for every active run.
func (b *book) loadHistory(run string) error {
	if run != "" {
		return b.ensureRun(run)
	}
	listed, err := b.listRuns()
	if err != nil {
		return err
	}
	for _, id := range listed {
		if _, ok := b.runs[id]; !ok {
			if err := b.loadRun(id); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *book) loadRun(run string) error {
	var read countedRun
	if err := b.readRun(run, &read); err != nil {
		return fmt.Errorf("review: run %s review file is unreadable: %w", run, err)
	}
	file := read.runFile
	if err := file.checkRows(run); err != nil {
		return err
	}
	for _, row := range file.Proposals {
		if err := row.Proposal.verifyOrigin(); err != nil {
			return fmt.Errorf("review: run %s holds an invalid proposal: %w", run, err)
		}
	}
	for _, row := range file.Proposals {
		if row.Proposal.Worktree != nil && row.Proposal.State == "conflict" {
			row.Proposal.State = "failed"
			row.Proposal.Revision++
			b.dirty[run] = struct{}{}
		}
		// Listing order is process-local. Archived rows may carry reused old sequences.
		b.seq++
		row.Seq = b.seq
		row.letGo()
		b.proposals = append(b.proposals, row)
	}
	b.actions = append(b.actions, file.Actions...)
	b.captures = append(b.captures, file.Captures...)
	// Loaded sidecars have no live feedback wake in this process. Reopen only
	// this run's targets; existing live actions in other runs stay untouched.
	for _, action := range file.Actions {
		if action.Action == "request_changes" && action.State == "queued" {
			if err := b.interruptFeedbackActionLocked(action, "Feedback was restored without its live inbox. Its outcome is unknown; inspect the conversation before requesting changes again."); err != nil {
				b.evict(run)
				return err
			}
		}
	}

	// A newly restored run might have been archived at boot. Settle only
	// its effects, never an operation the current executor has claimed.
	if b.synced && b.notify != nil {
		if err := b.settleInterrupted(file.Actions); err != nil {
			b.evict(run)
			return err
		}
	}
	b.runs[run] = struct{}{}
	sort.SliceStable(b.actions, func(i, j int) bool { return b.actions[i].CreatedAt.Before(b.actions[j].CreatedAt) })
	if b.pending[run].Recover {
		// A loaded row may already have been changed (feedback interruption).
		// Keep the reservation through its flush, even if now terminal.
		if _, dirty := b.dirty[run]; !dirty {
			b.finishPending(run, file)
		}
		if b.synced && b.notify != nil {
			b.notify()
		}
	}
	b.log.Debug("review run loaded", "module", "review", "run_id", run, "bytes", read.size, "pending", b.pending[run].Recover)
	b.stats.loaded++
	b.stats.bytes += int64(read.size)
	b.changed(run)
	return nil
}

// evict drops a run's rows from memory once its sidecar left the active folder.
func (b *book) evict(run string) {
	b.proposals = slices.DeleteFunc(b.proposals, func(p *proposalRow) bool { return string(p.Proposal.RunID) == run })
	b.actions = slices.DeleteFunc(b.actions, func(a *actionRow) bool { return a.RunID == run })
	b.captures = slices.DeleteFunc(b.captures, func(c *captureRow) bool { return c.RunID == run })
	delete(b.runs, run)
	delete(b.dirty, run)
	b.changed(run)
	b.log.Debug("review run left the active folder", "module", "review", "run_id", run)
}
