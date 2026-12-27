package review

import (
	"errors"
	"fmt"
	"os"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// restoreRuns puts back the rows of the runs a refused admission touched, as their sidecars hold them. admit has
// already put the row lists back to their pre-admission pointers, so rows fn appended are gone; what remains is rows
// fn changed in place (a proposal moved, an action settled). Each of those runs is read from its file and its rows
// replace the run's rows slot for slot, every proposal keeping its process-local sequence (the list cursor). A run
// whose first proposal was refused has no file and no rows. If the file cannot be read or does not hold the same
// rows in the same order, the run is dropped from memory and read again by the next review operation.
func (b *book) restoreRuns(runs []string) {
	for _, run := range runs {
		if err := b.restoreRun(run); err != nil {
			b.evict(run)
			b.stamp = jobfiles.ArchiveStamp{} // never a live stamp: the next sync lists the runs and reads this one again
			b.log.Error("review admission could not restore a run", "module", "review", "run_id", run, "cause", err.Error(),
				"effect", "the run's review rows are dropped from memory and read again from its file by the next review operation")
		}
	}
}

func (b *book) restoreRun(run string) error {
	var file runFile
	if err := b.readRun(run, &file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("review: read run %s back: %w", run, err)
	}
	proposals, err := runSlots(b.proposals, file.Proposals, func(p *proposalRow) bool { return string(p.Proposal.RunID) == run },
		func(held, read *proposalRow) bool { return held.Proposal.ID == read.Proposal.ID })
	if err != nil {
		return fmt.Errorf("review: run %s proposals: %w", run, err)
	}
	actions, err := runSlots(b.actions, file.Actions, func(a *actionRow) bool { return a.RunID == run },
		func(held, read *actionRow) bool { return held.Task == read.Task })
	if err != nil {
		return fmt.Errorf("review: run %s actions: %w", run, err)
	}
	captures, err := runSlots(b.captures, file.Captures, func(c *captureRow) bool { return c.RunID == run },
		func(held, read *captureRow) bool { return held.Command == read.Command })
	if err != nil {
		return fmt.Errorf("review: run %s captures: %w", run, err)
	}
	for i, slot := range proposals {
		file.Proposals[i].Seq = b.proposals[slot].Seq
		file.Proposals[i].letGo()
		b.proposals[slot] = file.Proposals[i]
	}
	for i, slot := range actions {
		b.actions[slot] = file.Actions[i]
	}
	for i, slot := range captures {
		b.captures[slot] = file.Captures[i]
	}
	b.log.Debug("review run restored from its file", "module", "review", "run_id", run, "proposals", len(proposals), "actions", len(actions), "captures", len(captures))
	return nil
}

// runSlots is where the run's rows sit in held, checked against the rows read from its file: the same count, and
// the same row (same) in every slot. Nothing is replaced until all three lists have been checked.
func runSlots[T any](held, read []*T, inRun func(*T) bool, same func(held, read *T) bool) ([]int, error) {
	var slots []int
	for i, row := range held {
		if inRun(row) {
			slots = append(slots, i)
		}
	}
	if len(slots) != len(read) {
		return nil, fmt.Errorf("memory holds %d rows, the file %d", len(slots), len(read))
	}
	for i, slot := range slots {
		if !same(held[slot], read[i]) {
			return nil, fmt.Errorf("row %d differs between memory and the file", i)
		}
	}
	return slots, nil
}
