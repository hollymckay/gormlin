package storagesweep

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// workKinds are the job kinds the work pass archives, with the reason each gives when it is not finished.
// dag_command is not among them (see the package comment).
var workKinds = []string{seam.StorageKindChild, seam.StorageKindDAG, seam.StorageKindGoal}

func workKind(kind string) bool {
	for _, k := range workKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// notFinishedWork is why a work job that is not final is left alone: a goal that is active or blocked is not
// finished, a DAG run that is running or held is not terminal, a child that is running is running.
func notFinishedWork(kind, state string) string {
	switch {
	case kind == seam.StorageKindGoal:
		return seam.StorageSkipGoalNotFinished
	case kind == seam.StorageKindDAG:
		return seam.StorageSkipRunNotTerminal
	}
	return notFinishedReason(state)
}

// holdsFor returns what the owners say is in use. It reads them at the pass's first need and again every few
// seconds or every few dozen moves: a goal can start using a job after the read, so the answer is a view of one
// moment (the rule under the placement lease checks the same view, and the job's own state, again).
func (p *pass) holdsFor() (Holds, error) {
	const reuse, moves = 5 * time.Second, 25
	h := p.holds
	stale := p.holdsAt.IsZero() || p.s.cfg.Now().Sub(p.holdsAt) > reuse || p.holdsMoves >= moves
	if !stale {
		return h, nil
	}
	h, err := p.s.cfg.Work.Holds(p.ctx, false)
	if err != nil {
		return Holds{}, err
	}
	p.holds, p.holdsAt, p.holdsMoves = h, p.s.cfg.Now(), 0
	return h, nil
}

// childProducer is the part of a child job's body the sweep reads: which DAG run made it.
type childProducer struct {
	Admission struct {
		Producer struct {
			Kind       string `json:"kind"`
			ResourceID string `json:"resource_id"`
		} `json:"producer"`
	} `json:"admission"`
}

// workRule is the one decision for a child, DAG or goal job, applied under the job's placement lease on the job as
// it is then. A child whose result is owed to its parent was refused before the lease (ChildSettled reads the
// parent's transcript, which is not done under the lifecycle lock) and is accepted here only while its envelope is
// the very one that was checked.
func (p *pass) workRule(cutoff time.Time) func(jobfiles.Job) error {
	return func(job jobfiles.Job) error {
		holds := p.holds // the view the pass last read; the pass goroutine is the only one that changes it
		if !workKind(job.Kind) {
			return refusal{code: "wrong_kind"}
		}
		if !finished(job.State) {
			return refusal{code: notFinishedWork(job.Kind, job.State)}
		}
		if goal, held := holds.ActiveGoalChildren[job.ID]; held {
			return refusal{"active_goal", errors.New("goal " + goal + " is still working with this job")}
		}
		at := jobTime(job)
		switch {
		case at.IsZero():
			return refusal{code: skipAgeUnknown}
		case !at.Before(cutoff):
			return refusal{code: "too_young"}
		}
		if job.Kind == seam.StorageKindChild {
			var body childProducer
			if err := json.Unmarshal(job.Body, &body); err != nil {
				return refusal{"invalid_body", err}
			}
			if body.Admission.Producer.Kind == seam.DAGRunWorkProducerKind && holds.UnfinishedRuns[body.Admission.Producer.ResourceID] {
				return refusal{code: seam.StorageSkipRunNotTerminal}
			}
			if checked, ok := p.settled[job.ID]; !ok || !checked.Equal(job.UpdatedAt) {
				return refusal{"undelivered_result", errors.New("the child's delivery was not checked for this version of its file")}
			}
		}
		restored, ok, err := p.s.cfg.Jobs.RestoredAt(job.ID)
		switch {
		case err != nil:
			return refusal{"restore_stamp_unreadable", err}
		case ok && restored.After(cutoff):
			return refusal{code: "recently_restored"}
		}
		return nil
	}
}
