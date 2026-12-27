package review

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sort"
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

// loadStats is what the last full read of the retained runs touched.
type loadStats struct {
	listed int   // active jobs with a review sidecar, as listed
	loaded int   // runs read into the book
	bytes  int64 // JSON bytes decoded
}

// sync brings the book in step with the active folder: runs whose job left it
// (archived or deleted) are let go, runs that appeared (unarchived) are read.
// The only writer of review sidecars is this book, so after the first full
// read the folder can change only by archive, unarchive or delete, and every
// one of those moves the jobs home's archive stamp. An unchanged stamp means
// the book already matches the folder: a review operation then costs no
// listing. A sidecar left in either home never changes membership by itself.
//
// Once the book has been read, a failed resync (for example one run's own
// sidecar refusing while that run's job write is unconfirmed) is logged and
// the operation serves the rows already held: they are what is on disk, and a
// write to a run is still refused by its own job file if that is unconfirmed.
func (b *book) sync() error {
	stamp := b.jobs.ArchiveStamp()
	if b.synced && stamp == b.stamp {
		return nil
	}
	if !b.synced {
		b.stats = loadStats{} // a first or repeated full read counts from zero
	}
	err := b.resync()
	if err == nil {
		b.stamp, b.synced = stamp, true
		b.resyncFailing.Recover(b.log, "resync", "review resync recovered", "module", "review")
		return nil
	}
	if !b.synced {
		return err
	}
	b.resyncFailing.Fail(b.log, slog.LevelWarn, "resync", err.Error(), "review resync failed", "module", "review", "cause", err.Error(),
		"effect", "rows already read are served; runs archived or unarchived since stay as they were until a resync succeeds")
	return nil
}

func (b *book) resync() error {
	listed, err := b.listRuns()
	if err != nil {
		return err
	}
	b.stats.listed = len(listed)
	onDisk := make(map[string]struct{}, len(listed))
	for _, run := range listed {
		onDisk[run] = struct{}{}
	}
	for run := range b.runs {
		if _, ok := onDisk[run]; !ok {
			b.evict(run)
		}
	}
	loaded := 0
	for _, run := range listed {
		if _, ok := b.runs[run]; ok {
			continue
		}
		if err := b.loadRun(run); err != nil {
			return err
		}
		loaded++
	}
	if loaded > 0 {
		sort.SliceStable(b.proposals, func(i, j int) bool { return b.proposals[i].Seq < b.proposals[j].Seq })
		sort.SliceStable(b.actions, func(i, j int) bool { return b.actions[i].CreatedAt.Before(b.actions[j].CreatedAt) })
		b.log.Debug("review runs loaded", "module", "review", "loaded", loaded, "proposals", len(b.proposals), "actions", len(b.actions))
	}
	return nil
}

func (b *book) loadRun(run string) error {
	var read countedRun
	if err := b.readRun(run, &read); err != nil {
		return fmt.Errorf("review: run %s review file is unreadable: %w", run, err)
	}
	file := read.runFile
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

	b.runs[run] = struct{}{}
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
