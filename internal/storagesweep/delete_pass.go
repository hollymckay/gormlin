package storagesweep

import (
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// deleteArchivedJobs removes archived child, DAG and goal jobs whose archive time is older than the person's delete
// setting (0 = never; command jobs are deleted by deleteCommandJobs and never wait in the archive). The archive time
// is the stamp written when the job was archived, so a job archived before stamps existed has none and is never
// deleted by age (counted in the receipt). A child that a retained goal lists stays (heldByGoal); a child's own check
// still runs in the delete (joblifecycle.DeleteArchived): a turn running or a result still owed to its parent
// refuses it and the job stays.
func (p *pass) deleteArchivedJobs(workAfter time.Duration) {
	rows, unstamped, err := p.s.cfg.Jobs.ArchiveStamps(p.ctx)
	if err != nil {
		p.itemFailed(p.tally(seam.StorageKindChild), "list_archived", "jobs", err)
		return
	}
	p.unstamped += unstamped
	var due []jobfiles.ArchiveStampRow
	for _, row := range rows {
		if row.At.Before(p.now.Add(-workAfter)) {
			due = append(due, row)
		}
	}
	sort.Slice(due, func(i, j int) bool { return due[i].At.Before(due[j].At) })
	p.s.cfg.Log.Debug("storage sweep: archived jobs due for deletion", "module", "storage", "archived_with_time", len(rows), "unstamped", unstamped, "due", len(due))
	for _, row := range due {
		if p.ctx.Err() != nil {
			return
		}
		job, _, err := p.s.cfg.Jobs.ReadRetained(row.ID)
		if jobfiles.IsMissing(err) {
			p.goneByHand(row.ID, "", "read_archived", err)
			continue
		}
		if err != nil {
			p.itemFailed(p.tally(seam.StorageKindChild), "read_archived", row.ID, err)
			continue
		}
		if !workKind(job.Kind) {
			continue // command jobs (deleteCommandJobs), setup jobs and the like: not this step's to delete
		}
		after := workAfter
		t := p.tally(job.Kind)
		t.considered++
		if job.Kind == seam.StorageKindChild && p.heldByGoal(t, job.ID) {
			continue
		}
		size := p.archivedItemBytes(job.Kind, row.ID, row.Folder)
		err = p.s.cfg.Lifecycle.DeleteArchived(p.ctx, row.ID, By, p.now.Add(-after))
		switch {
		case jobfiles.IsMissing(err):
			p.goneByHand(row.ID, job.Kind, "delete", err)
			continue
		case errors.Is(err, jobfiles.ErrNotArchived), errors.Is(err, jobfiles.ErrArchivedTooRecently), errors.Is(err, jobfiles.ErrArchiveAgeUnknown):
			t.skip("archive_changed")
			p.s.cfg.Log.Info("storage sweep: delete refused, the archive changed", "module", "storage", "job_id", row.ID, "kind", job.Kind, "cause", err, "effect", "kept")
			continue
		case err != nil:
			p.itemFailed(t, "delete", row.ID, err)
			continue
		}
		p.itemDone(t, "delete", row.ID)
		t.deleted++
		t.freed += size
		t.before += size
		p.s.cfg.Log.Debug("storage sweep: archived job deleted", "module", "storage", "kind", job.Kind, "job_id", row.ID, "archived_at", row.At.Format(time.RFC3339), "bytes_freed", size)
		p.holdsMoves++
		p.rest()
	}
}

// goneByHand is an archived job whose envelope disappeared between the listing and this step: a person deleted its
// files by hand or from Admin (ruling gormlin:198). That is the outcome the sweep wanted; it is not a failure.
func (p *pass) goneByHand(id, kind, step string, cause error) {
	p.s.cfg.Log.Info("storage sweep: archived job already gone", "module", "storage", "job_id", id, "kind", kind, "step", step,
		"cause", cause.Error(), "effect", "nothing to delete; not counted as a failure")
}

// heldByGoal says whether a retained goal lists the child job as its work; a goal reads its children while it
// runs and when it is looked at later, so a timer leaves the job alone (a person's own delete does not ask).
func (p *pass) heldByGoal(t *tally, id string) bool {
	if p.retainedHolds == nil {
		p.retainedHolds = sync.OnceValues(func() (Holds, error) { return p.s.cfg.Work.Holds(p.ctx, true) })
	}
	holds, err := p.retainedHolds()
	if err != nil {
		p.itemFailed(t, "holds", id, err)
		return true
	}
	if goal, held := holds.AnyGoalChildren[id]; held {
		t.skip(seam.StorageSkipActiveGoal)
		p.s.cfg.Log.Debug("storage sweep: archived job kept, a goal lists it", "module", "storage", "job_id", id, "goal_id", goal)
		return true
	}
	return false
}

// deleteArchivedTranscripts removes archived conversations whose archive time is older than after. A conversation
// archived before archives were compressed has no recorded archive time and is never deleted by age.
func (p *pass) deleteArchivedTranscripts(after time.Duration) {
	t := p.tally(seam.StorageKindTranscript)
	tr := p.s.cfg.Transcripts
	rows, err := tr.ArchivedTranscripts(p.ctx)
	if err != nil {
		p.itemFailed(t, "list_archived", "transcripts", err)
		return
	}
	cutoff := p.now.Add(-after)
	for _, row := range rows {
		if p.ctx.Err() != nil {
			return
		}
		if row.ArchivedAt.IsZero() {
			p.unstamped++
			continue
		}
		if !row.ArchivedAt.Before(cutoff) {
			continue
		}
		t.considered++
		freed, err := tr.DeleteArchivedForStorageSweep(p.ctx, row.ConversationID, cutoff)
		var busy *conversation.ArchiveBusyError
		switch {
		case errors.As(err, &busy):
			t.skip(busy.Reasons[0])
			continue
		case errors.Is(err, conversation.ErrCatalogActionBusy):
			t.skip("catalog_action_busy")
			continue
		case errors.Is(err, conversation.ErrTranscriptNotArchived), errors.Is(err, conversation.ErrTranscriptArchivedRecently), errors.Is(err, conversation.ErrTranscriptArchiveAgeUnknown):
			t.skip("archive_changed")
			p.s.cfg.Log.Info("storage sweep: delete refused, the archive changed", "module", "storage", "kind", t.kind, "conversation_id", row.ConversationID, "cause", err, "effect", "kept")
			continue
		case err != nil:
			p.itemFailed(t, "delete", string(row.ConversationID), err)
			continue
		}
		p.itemDone(t, "delete", string(row.ConversationID))
		t.deleted++
		t.freed += freed
		t.before += freed
		p.s.cfg.Log.Debug("storage sweep: archived conversation deleted", "module", "storage", "kind", t.kind, "conversation_id", row.ConversationID, "archived_at", row.ArchivedAt.Format(time.RFC3339), "bytes_freed", freed)
		p.rest()
	}
}
