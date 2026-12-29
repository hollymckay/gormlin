package storagesweep

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// archiveWorkJobs moves finished child, DAG and goal jobs older than cutoff into the archive. A job of a goal that
// is not finished, of a DAG run that has not finished, or whose result is still owed to its parent, stays where it
// is; each skip carries its reason in the receipt.
func (p *pass) archiveWorkJobs(cutoff time.Time) {
	if p.s.cfg.Work == nil {
		return
	}
	rule := p.workRule(cutoff)
	for _, kind := range workKinds {
		if p.ctx.Err() != nil {
			return
		}
		p.archiveKind(kind, cutoff, rule, p.workBefore(kind))
	}
}

// workRules is the rule of each work kind for finishing an archive an earlier pass left half done.
func (p *pass) workRules(cutoff time.Time) map[string]func(jobfiles.Job) error {
	rules := map[string]func(jobfiles.Job) error{}
	if p.s.cfg.Work == nil {
		return rules
	}
	rule := p.workRule(cutoff)
	for _, kind := range workKinds {
		rules[kind] = rule
	}
	return rules
}

// workBefore is the look made without the placement lease at one job that is old enough and not running: what an
// unfinished goal or run still uses, and for a child whether its result reached its parent. It returns the reason
// to leave the job, or "" to try it.
func (p *pass) workBefore(kind string) func(jobfiles.Job) string {
	return func(job jobfiles.Job) string {
		t := p.tally(kind)
		if !finished(job.State) {
			return notFinishedWork(kind, job.State)
		}
		holds, err := p.holdsFor()
		if err != nil {
			p.itemFailed(t, "holds", kind, err)
			return "holds_unreadable"
		}
		if goal, held := holds.ActiveGoalChildren[job.ID]; held {
			p.s.cfg.Log.Debug("storage sweep: job belongs to a goal that is not finished", "module", "storage", "kind", kind, "job_id", job.ID, "goal_id", goal)
			return seam.StorageSkipActiveGoal
		}
		if kind != seam.StorageKindChild {
			return ""
		}
		full, _, err := p.s.cfg.Jobs.ReadRetained(job.ID)
		if err != nil {
			p.itemFailed(t, "read", job.ID, err)
			return "unreadable"
		}
		if err = p.s.cfg.Work.ChildSettled(p.ctx, full); err != nil {
			p.s.cfg.Log.Debug("storage sweep: child result not yet delivered", "module", "storage", "job_id", job.ID, "cause", err.Error())
			return seam.StorageSkipUndeliveredResult
		}
		p.settled[job.ID] = full.UpdatedAt
		return ""
	}
}
