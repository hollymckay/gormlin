package review

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// admit is for mutations BEFORE an external effect. Existing observations must
// first be retained; a refused admission restores memory to its pre-call state.
// Unlike with, it must never wrap the recording of an already performed effect.
// Admissions touch one run, matching the atomic sidecar write boundary.
//
// The flush before fn makes every run's rows in memory equal its sidecar, so a
// refusal needs no copy of the whole book: the row lists are kept as they were
// (a copy of their pointers), and the runs fn touched (marked dirty; every row
// mutation marks its run) are read back from their sidecars (restoreRuns). The
// whole-book copy this replaces re-encoded ~80 MB on every admission, about
// 430 ms under the book mutex (gormlin_bugs:281).
func (b *book) admit(fn func() error) error { return b.admitTo("", fn) }

// Append only after reading the target run under this same lock. A lazy book
// must never overwrite proposals it has not needed to address yet.
func (b *book) admitTo(run string, fn func() error) error {
	if err := b.gate.await(context.Background(), "", innerWaitBound, b.log); err != nil {
		return err
	}
	asked := time.Now()
	b.mu.Lock()
	defer b.unlock()
	started := time.Now()
	if err := b.sync(); err != nil {
		return err
	}
	if run != "" {
		if err := b.loadActive(run, true); err != nil {
			return err
		}
	}
	if err := b.flush(); err != nil {
		return err
	}
	proposals, actions, captures, seq := slices.Clone(b.proposals), slices.Clone(b.actions), slices.Clone(b.captures), b.seq
	err := fn()
	touched := make([]string, 0, len(b.dirty))
	for run := range b.dirty {
		touched = append(touched, run)
	}
	if err == nil && len(touched) > 1 {
		err = fmt.Errorf("review: admission cannot mutate multiple runs")
	}
	if err == nil {
		err = b.flush()
	}
	outcome := "admitted"
	if err != nil {
		outcome = "rolled_back"
		b.proposals, b.actions, b.captures, b.seq = proposals, actions, captures, seq
		b.dirty = map[string]struct{}{}
		restoreFrom := time.Now()
		b.restoreRuns(touched)
		b.log.Warn("review admission rolled back", "module", "review", "cause", err.Error(), "runs_touched", len(touched), "runs", touched,
			"restore_ms", time.Since(restoreFrom).Milliseconds(), "effect", "external effect not started; prior review state retained")
	}
	elapsed := time.Since(started)
	level := slog.LevelDebug
	if elapsed >= admitSlow {
		level = slog.LevelInfo // every review read and control waits behind the book mutex this long
	}
	b.log.Log(context.Background(), level, "review admission", "module", "review", "outcome", outcome, "runs_touched", len(touched),
		"proposals", len(b.proposals), "actions", len(b.actions), "lock_wait_ms", started.Sub(asked).Milliseconds(), "admit_ms", elapsed.Milliseconds())
	return err
}

// admitSlow is when the admission receipt is logged at Info rather than Debug.
const admitSlow = 100 * time.Millisecond
