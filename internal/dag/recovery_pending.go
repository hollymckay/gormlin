package dag

import (
	"context"
	"errors"
	"os"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Interrupted is terminal for DAG but not for every kind of job. A migrated
// obligation is marked on the listed envelope, never inferred from Read(id).
func settledInterruption(env jobfiles.Job) bool {
	return env.State == jobfiles.StateInterrupted && !env.RecoveryPending
}

// Execution, evidence export and checkout cleanup are independent. In
// particular a dirty checkout does not call for reopening its worker chats.
func needsExecution(r *runDoc) bool {
	if !terminalDAGRun(r.State) || !settledRun(r) {
		return true
	}
	for _, c := range r.Cancels {
		if c.Response == "" {
			return true
		}
	}
	for i := range r.HoldWakes {
		if w := &r.HoldWakes[i]; !w.Admitted && noticeTrue(r, w) {
			return true
		}
	}
	for _, t := range r.Tasks {
		// A restart can leave a cut-off task and its dependents waiting
		// for a human retry. Neither is schedulable on its own.
		if t.Pending != nil || t.QueuedRetry != nil || t.MergeConflict != nil || t.waitingToRetry() || t.Reason == reasonRetryChildUnconfirmed {
			return true
		}
		if !terminalTaskForCleanup(t) && !(r.State == "interrupted" && !r.StopRequested && (t.State == "interrupted" || t.State == "pending" && t.Current == "" && !dependenciesSettled(r, t))) {
			return true
		}
		if a := r.currentAttempt(t); a != nil && a.State == "completed" && a.Worktree != nil && a.Worktree.State == "active" {
			return true // an offer was interrupted
		}
	}
	return false
}

// An interrupted run may also have a pending sibling whose dependencies
// just finished. Use the same readiness test as reconciliation.
func dependenciesSettled(r *runDoc, t *taskDoc) bool {
	parents := map[seam.OpaqueID]bool{}
	for _, e := range r.Edges {
		if e.Child == t.ID {
			parents[e.Parent] = true
		}
	}
	settled := 0
	for p := range parents {
		pt := r.task(p)
		if pt == nil || pt.State != "completed" {
			continue
		}
		if a := r.currentAttempt(pt); a != nil && hasOutcome(a, string(seam.OutcomeCompleted)) {
			settled++
		}
	}
	return len(parents) > 0 && settled == len(parents)
}

func needsEvidence(r *runDoc) bool {
	return !terminalDAGRun(r.State) || r.EvidenceRevision == nil || *r.EvidenceRevision != r.Revision
}

func needsRegistry(r *runDoc) bool { return needsExecution(r) || needsEvidence(r) }

// This bit travels in the same write as the obligation, not a follow-up
// event. Nonterminal envelopes are already discoverable by state.
func recoveryPending(r *runDoc) bool {
	return terminalDAGRun(r.State) && (needsRegistry(r) || terminalRunForCleanup(r) && liveWorktrees(r) != 0)
}

// LegacyRecoveryPending classifies operational obligations from one old run.
// The old format had NO evidence acknowledgement: the migration must also
// check LegacyEvidencePending against the exact external v2 receipt.
func LegacyRecoveryPending(job jobfiles.Job) (bool, error) {
	r, err := decodeRun(job)
	if err != nil {
		return false, err
	}
	if r.EvidenceRevision == nil {
		r.EvidenceRevision = &r.Revision
	}
	state := envelopeState(r)
	return job.State != state || job.Cause != runCause(r, state) || recoveryPending(r), nil
}

// LegacyEvidencePending is for offline migration. The evidence owner lives
// above dag in the import graph. Match its evidence_record.go v2 identity;
// a missing or older record owes an export, not a scan of history at boot.
func LegacyEvidencePending(files *filestore.Store, job jobfiles.Job) (bool, error) {
	r, err := decodeRun(job)
	if err != nil || !terminalDAGRun(r.State) {
		return false, err
	}
	id, revision := job.ID, r.Revision
	var rec struct {
		Schema   string `json:"schema"`
		ID       string `json:"run_id"`
		Revision int64  `json:"run_revision"`
	}
	err = files.ReadJSON("run-artifacts/evidence/"+id+".json", &rec)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return rec.Schema != "gormlin.run_artifacts.evidence-record.v2" || rec.ID != id || rec.Revision != revision, nil
}

// ConfirmRunEvidence only acknowledges an export of the same terminal
// revision. This is recovery metadata, not a run transition: bumping Revision
// would itself invalidate the just-committed evidence. A concurrent change
// wins and keeps its own export pending.
func (s *Store) ConfirmRunEvidence(ctx context.Context, id seam.OpaqueID, revision int64) error {
	saved := false
	err := s.mutateRun(id, true, func(r *runDoc) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !terminalDAGRun(r.State) || r.Revision != revision || !needsEvidence(r) {
			return errNoChange
		}
		r.EvidenceRevision = &revision
		saved = true
		return nil
	}, nil)
	if err == nil && saved {
		s.log.Info("DAG evidence recovery acknowledged", "module", "dag", "receipt", true, "run_id", id, "revision", revision)
	}
	return err
}
