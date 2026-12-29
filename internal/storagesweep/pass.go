package storagesweep

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Skip reasons this package adds to the ones seam.StorageSkip* names.
const (
	skipInterrupted = "interrupted" // stopped by a restart; it may still be resumed, so it is not archived
	skipAgeUnknown  = "age_unknown" // the job file carries no time, so its age cannot be told
)

// tally is what one pass did to one kind of file.
type tally struct {
	kind                                  string
	considered, archived, deleted, failed int
	before, after, moved, freed           int64 // disk bytes the touched items took before and after; moved = bytes renamed into the archive; freed = bytes deleted
	skipped                               map[string]int
}

func (t *tally) skip(reason string) {
	if t.skipped == nil {
		t.skipped = map[string]int{}
	}
	t.skipped[reason]++
}

func (t *tally) skippedTotal() (n int) {
	for _, c := range t.skipped {
		n += c
	}
	return n
}

func (t *tally) skippedText() string {
	reasons := make([]string, 0, len(t.skipped))
	for r := range t.skipped {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	parts := make([]string, 0, len(reasons))
	for _, r := range reasons {
		parts = append(parts, fmt.Sprintf("%s=%d", r, t.skipped[r]))
	}
	return strings.Join(parts, ",")
}

// pass is one sweep. It reads the settings once, at its start, so a change in Admin applies to the next pass.
type pass struct {
	s       *Sweeper
	ctx     context.Context
	now     time.Time
	trigger string
	tallies map[string]*tally
	order   []string

	// What the owners of work jobs said was in use (work_rule.go), when, and how many moves ago; the children whose
	// delivery to their parent was checked before the placement lease, by the file version checked.
	holds         Holds
	holdsAt       time.Time
	holdsMoves    int
	retainedHolds func() (Holds, error)
	settled       map[string]time.Time
	unstamped     int // archived items with no recorded archive time, which age never deletes
}

func (p *pass) tally(kind string) *tally {
	if t, ok := p.tallies[kind]; ok {
		return t
	}
	t := &tally{kind: kind}
	p.tallies[kind] = t
	p.order = append(p.order, kind)
	return t
}

func hours(n int) time.Duration { return time.Duration(n) * time.Hour }

func (s *Sweeper) pass(ctx context.Context, trigger string) (seam.StorageSweepReply, error) {
	started := s.cfg.Now()
	p := &pass{s: s, ctx: ctx, now: started, trigger: trigger, tallies: map[string]*tally{}, settled: map[string]time.Time{}}
	settings, err := s.cfg.Settings.ReadStorageSettings(ctx)
	if err != nil {
		p.itemFailed(p.tally(seam.StorageKindCommand), "settings", "storage", err)
		reply := p.reply(started)
		p.logFinished(reply)
		return reply, fmt.Errorf("read the storage settings: %w", err)
	}
	s.cfg.Log.Debug("storage sweep started", "module", "storage", "trigger", trigger, "delete_command_jobs_after_hours", settings.DeleteCommandJobsAfterHours,
		"archive_work_jobs_after_days", settings.ArchiveWorkJobsAfterDays, "archive_transcripts_after_days", settings.ArchiveTranscriptsAfterDays,
		"delete_archived_work_jobs_after_days", settings.DeleteArchivedWorkJobsAfterDays,
		"delete_archived_transcripts_after_days", settings.DeleteArchivedTranscriptsAfterDays)
	p.archiveAndDelete(settings)
	p.pruneRunEvidence(settings)
	reply := p.reply(started)
	p.logFinished(reply)
	return reply, ctx.Err()
}

func (p *pass) reply(started time.Time) seam.StorageSweepReply {
	out := seam.StorageSweepReply{Kinds: []seam.StorageSweepKind{}}
	skipped := 0
	for _, kind := range p.order {
		t := p.tallies[kind]
		if t.archived+t.deleted+t.failed+t.skippedTotal() == 0 {
			continue // nothing to say about this kind
		}
		row := seam.StorageSweepKind{Kind: kind, Archived: t.archived, Deleted: t.deleted, Failed: t.failed, BytesBefore: t.before, BytesAfter: t.after, Skipped: []seam.StorageSkipReason{}}
		reasons := make([]string, 0, len(t.skipped))
		for r := range t.skipped {
			reasons = append(reasons, r)
		}
		sort.Strings(reasons)
		for _, r := range reasons {
			row.Skipped = append(row.Skipped, seam.StorageSkipReason{Reason: r, Count: t.skipped[r]})
		}
		out.Kinds = append(out.Kinds, row)
		out.Archived += t.archived
		out.Deleted += t.deleted
		out.Failed += t.failed
		if kind != KindRunEvidence { // the Storage page's hot-storage totals count job files, not run evidence copies
			out.BytesBefore += t.before
			out.BytesAfter += t.after
		}
		skipped += t.skippedTotal()
	}
	out.ElapsedMS = p.s.cfg.Now().Sub(started).Milliseconds()
	switch {
	case out.Archived+out.Deleted+out.Failed == 0 && skipped == 0:
		out.Message = "Nothing was old enough to clean up."
	case out.Archived+out.Deleted+out.Failed == 0:
		out.Message = fmt.Sprintf("Nothing could be cleaned up right now. %d items were skipped.", skipped)
	default:
		parts := []string{}
		if out.Archived > 0 || out.Deleted == 0 {
			parts = append(parts, fmt.Sprintf("Archived %d.", out.Archived))
		}
		if out.Deleted > 0 {
			parts = append(parts, fmt.Sprintf("Deleted %d.", out.Deleted))
		}
		if out.Failed > 0 {
			parts = append(parts, fmt.Sprintf("%d could not be changed and will be tried again next pass.", out.Failed))
		}
		if skipped > 0 {
			parts = append(parts, fmt.Sprintf("%d more were skipped.", skipped))
		}
		out.Message = strings.Join(parts, " ")
	}
	return out
}

// logFinished is the one INFO receipt of a pass, written every pass including one that found nothing. The totals come
// first; then one attribute per kind (command, child, dag, goal, transcript) holding that kind's row, so "what
// happened to transcripts" is one grep. bytes_freed is what the deletes removed from disk.
func (p *pass) logFinished(reply seam.StorageSweepReply) {
	var considered, failed int
	var moved, freed int64
	skipped := map[string]int{}
	args := []any{"module", "storage", "receipt", true, "trigger", p.trigger}
	rows := []any{}
	for _, kind := range append([]string{seam.StorageKindCommand}, append(append([]string{}, workKinds...), seam.StorageKindTranscript)...) {
		t := p.tally(kind)
		considered += t.considered
		failed += t.failed
		moved += t.moved
		freed += t.freed
		for r, n := range t.skipped {
			skipped[r] += n
		}
		rows = append(rows, kind, fmt.Sprintf("considered=%d archived=%d deleted=%d failed=%d skipped=[%s] bytes_before=%d bytes_after=%d freed=%d",
			t.considered, t.archived, t.deleted, t.failed, t.skippedText(), t.before, t.after, t.freed))
	}
	sk := &tally{skipped: skipped}
	args = append(args, "considered", considered, "archived", reply.Archived, "deleted", reply.Deleted, "skipped_by_reason", sk.skippedText(), "failed", failed,
		"bytes_before", reply.BytesBefore, "bytes_after", reply.BytesAfter, "moved_bytes", moved, "bytes_freed", freed, "archived_age_unknown", p.unstamped, "elapsed_ms", reply.ElapsedMS)
	p.s.cfg.Log.Info("storage sweep finished", append(args, rows...)...)
}

// itemFailed is the WARN for one item that could not be changed. The same refusal on the next pass is
// logged at DEBUG, so a job that can never be moved does not repeat a WARN every hour.
func (p *pass) itemFailed(t *tally, what, id string, err error) {
	t.failed++
	key := t.kind + "/" + what + "/" + id
	cause := err.Error()
	level := p.s.cfg.Log.Warn
	if p.s.causes[key] == cause {
		level = p.s.cfg.Log.Debug
	}
	if len(p.s.causes) > 20000 {
		p.s.causes = map[string]string{}
	}
	p.s.causes[key] = cause
	level("storage sweep: item not changed", "module", "storage", "kind", t.kind, "step", what, "id", id, "cause", cause, "effect", "left as it is; tried again next pass")
}

func (p *pass) itemDone(t *tally, what, id string) { delete(p.s.causes, t.kind+"/"+what+"/"+id) }

func (p *pass) rest() { p.restFor(p.s.cfg.Pause) }

func (p *pass) restFor(d time.Duration) {
	if d > 0 {
		select {
		case <-p.ctx.Done():
		case <-time.After(d):
		}
	}
}
