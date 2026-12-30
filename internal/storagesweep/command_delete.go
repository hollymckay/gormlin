package storagesweep

import (
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// commandBatch is how many command jobs a pass deletes before it rests, so the job lifecycle is free for the
// person's own actions between batches without paying a rest for every one of thousands of small files.
const commandBatch = 64

// commandCounts is what one pass did to finished command jobs, for its receipt.
type commandCounts struct {
	hot, archived                                          int // command jobs listed in the hot folder and in the archive
	deleted, tooYoung, ageUnknown, keptRunning             int
	keptUndelivered, keptResources, keptGoal, keptRestored int
	failed                                                 int
	freed                                                  int64
}

// deleteCommandJobs deletes the command jobs that finished more than after ago (gormlin:199): a command's result
// is already in its conversation, so its job file has no further use and is not archived. It also deletes the
// command jobs earlier versions archived (jobs/archive/command). Each delete is the job lifecycle's own
// (DeleteFinished), so its checks decide: a running or held job is refused, and so is one whose result is still
// owed to its conversation or that may still hold process resources (jobs.VerifyUnattendedDelete). A command job a
// goal that is still going lists as its work stays, and so does one a person restored within the age. One INFO
// receipt per pass says what happened.
func (p *pass) deleteCommandJobs(after time.Duration) {
	t := p.tally(seam.StorageKindCommand)
	started := time.Now()
	var c commandCounts
	defer func() { p.logCommandReceipt(c, after, started) }()
	cutoff := p.now.Add(-after)
	hot, err := p.s.cfg.Jobs.ListEnvelopes(seam.StorageKindCommand)
	if err != nil {
		c.failed++
		p.itemFailed(t, "list", "command", err)
		return
	}
	c.hot = len(hot)
	for _, job := range hot {
		if p.ctx.Err() != nil {
			return
		}
		p.considerCommand(t, &c, job, cutoff, false)
	}
	archived, err := p.s.cfg.Jobs.ArchivedIDs(p.ctx, seam.StorageKindCommand)
	if err != nil {
		c.failed++
		p.itemFailed(t, "list_archived", "command", err)
		return
	}
	c.archived = len(archived)
	for _, id := range archived {
		if p.ctx.Err() != nil {
			return
		}
		job, inArchive, err := p.s.cfg.Jobs.ReadRetained(id)
		switch {
		case jobfiles.IsMissing(err) || (err == nil && !inArchive):
			continue // deleted or restored since it was listed; a restored one is in the hot list next pass
		case err != nil:
			t.considered++
			c.failed++
			p.itemFailed(t, "read_archived", id, err)
			continue
		}
		p.considerCommand(t, &c, job, cutoff, true)
	}
}

// considerCommand decides one command job from what was listed and, when it is old enough and not running, deletes it.
func (p *pass) considerCommand(t *tally, c *commandCounts, job jobfiles.Job, cutoff time.Time, inArchive bool) {
	t.considered++
	at := jobTime(job)
	switch {
	case job.State == jobfiles.StateRunning || job.State == jobfiles.StateHeld:
		c.keptRunning++
		t.skip(notFinishedReason(job.State))
		return
	case at.IsZero():
		c.ageUnknown++
		t.skip(skipAgeUnknown)
		return
	case !at.Before(cutoff):
		c.tooYoung++
		t.skip("too_young")
		return
	}
	if reason := p.commandKept(t, c, job, cutoff, inArchive); reason != "" {
		t.skip(reason)
		p.s.cfg.Log.Debug("storage sweep: command job kept", "module", "storage", "job_id", job.ID, "reason", reason)
		return
	}
	size := p.itemBytes(jobfiles.KindFolder(seam.StorageKindCommand), job.ID)
	if inArchive {
		size = p.archivedItemBytes(seam.StorageKindCommand, job.ID, "")
	}
	err := p.s.cfg.Lifecycle.DeleteFinished(p.ctx, job.ID, By)
	switch {
	case errors.Is(err, jobs.ErrResourcesRetained):
		c.keptResources++
		p.commandRefused(t, job.ID, seam.StorageSkipResourcesRetained, err)
		return
	case errors.Is(err, jobs.ErrResultOwed):
		c.keptUndelivered++
		p.commandRefused(t, job.ID, seam.StorageSkipUndeliveredResult, err)
		return
	case err != nil:
		c.failed++
		p.itemFailed(t, "delete", job.ID, err)
		return
	}
	p.itemDone(t, "delete", job.ID)
	c.deleted++
	c.freed += size
	t.deleted++
	t.freed += size
	t.before += size
	if c.deleted%commandBatch == 0 {
		p.rest()
	}
}

// commandKept is the look before the delete at what only the sweep knows: a goal that is still going lists the job
// as its work, or a person restored it from the archive within the age. It returns the reason to keep it, or "".
func (p *pass) commandKept(t *tally, c *commandCounts, job jobfiles.Job, cutoff time.Time, inArchive bool) string {
	if p.s.cfg.Work != nil {
		holds, err := p.holdsFor()
		if err != nil {
			c.failed++
			p.itemFailed(t, "holds", job.ID, err)
			return "holds_unreadable"
		}
		if _, held := holds.ActiveGoalChildren[job.ID]; held {
			c.keptGoal++
			return seam.StorageSkipActiveGoal
		}
	}
	if inArchive {
		return ""
	}
	restored, ok, err := p.s.cfg.Jobs.RestoredAt(job.ID)
	switch {
	case err != nil:
		c.keptRestored++
		return "restore_stamp_unreadable"
	case ok && restored.After(cutoff):
		c.keptRestored++
		return "recently_restored"
	}
	return ""
}

// commandRefused counts a job the lifecycle's own check kept; the cause goes to DEBUG and the pass receipt counts it.
func (p *pass) commandRefused(t *tally, id, reason string, err error) {
	t.skip(reason)
	p.s.cfg.Log.Debug("storage sweep: command job kept", "module", "storage", "job_id", id, "reason", reason, "cause", err.Error())
}

// logCommandReceipt is the one INFO line a pass writes about command jobs, including a pass that deleted nothing.
func (p *pass) logCommandReceipt(c commandCounts, after time.Duration, started time.Time) {
	p.s.cfg.Log.Info("storage sweep: finished commands deleted", "module", "storage", "receipt", true, "trigger", p.trigger,
		"older_than_hours", int(after/time.Hour), "listed_hot", c.hot, "listed_archived", c.archived, "deleted", c.deleted,
		"too_young", c.tooYoung, "age_unknown", c.ageUnknown, "kept_running", c.keptRunning, "kept_undelivered", c.keptUndelivered,
		"kept_resources", c.keptResources, "kept_goal", c.keptGoal, "kept_restored", c.keptRestored, "failed", c.failed,
		"bytes_freed", c.freed, "elapsed_ms", time.Since(started).Milliseconds())
}
