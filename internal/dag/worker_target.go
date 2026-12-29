package dag

import (
	"context"
	"slices"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// QualifyWorkerTarget reads the exact DAG target for an already accepted
// work invocation. It never checks parked-tool liveness or authorizes the
// actor.
func (s *Store) QualifyWorkerTarget(ctx context.Context, id seam.DAGWorkerIdentity) (seam.DAGWorkerTarget, error) {
	if s == nil {
		return seam.DAGWorkerTarget{}, invalid("worker_store", "The DAG store is missing.")
	}
	return s.qualifyWorkerOrigin(ctx, id, false)
}

func (s *Store) qualifyWorkerTarget(ctx context.Context, id seam.DAGWorkerIdentity) (seam.DAGWorkerTarget, error) {
	return s.qualifyWorkerOrigin(ctx, id, false)
}

// QualifyReviewOrigin preserves accepted provenance for post-result review.
// It grants no live worker control or permission to retry a DAG attempt.
func (s *Store) QualifyReviewOrigin(ctx context.Context, id seam.DAGWorkerIdentity) (seam.DAGWorkerTarget, error) {
	if s == nil {
		return seam.DAGWorkerTarget{}, invalid("review_store", "The DAG store is missing.")
	}
	return s.qualifyWorkerOrigin(ctx, id, true)
}

// runOfOrigin returns a private copy of the run whose attempt owns origin.
func (s *Store) runOfOrigin(origin seam.OpaqueID) (*runDoc, error) {
	var found *runDoc
	err := s.readAll(func(all []*runRow) error {
		for _, r := range all {
			if slices.Contains(r.origins, origin) {
				c, _, err := s.readIndexedRun(r.RunID, r)
				found = c
				return err
			}
		}
		return nil
	})
	return found, err
}

func (s *Store) qualifyWorkerOrigin(ctx context.Context, id seam.DAGWorkerIdentity, reviewOnly bool) (seam.DAGWorkerTarget, error) {
	var out seam.DAGWorkerTarget
	if id.OperationID == "" || id.StandingAgentID == "" || id.ConfigRevision.IsZero() ||
		id.Origin.Kind != "work" || id.Origin.Work == nil || id.Origin.Work.WorkOriginID == "" {
		return out, invalid("worker_identity", "The accepted worker identity is incomplete.")
	}
	w := id.Origin.Work
	run, err := s.runOfOrigin(w.WorkOriginID)
	if err != nil {
		return out, err
	}
	if run == nil {
		return out, invalid("worker_attempt_missing", "The current DAG worker attempt is unavailable.")
	}
	task, attempt := run.attemptByOrigin(w.WorkOriginID)
	if task.Current != attempt.ID {
		return out, invalid("worker_attempt_terminal", "The current DAG worker attempt is no longer active.")
	}
	qualified, err := s.conversations.ReadQualifiedWorkInvocation(ctx, w.WorkOriginID, id.OperationID)
	if err != nil {
		return out, err
	}
	// The invocation, its command and the attempt's admission are the host's
	// own records of this worker: they are used, not cross-checked.
	invocation := qualified.Invocation
	accepted := invocation.Accepted
	if !reviewOnly && terminalAttempt(attempt.State) {
		return out, invalid("worker_attempt_terminal", "The current DAG worker attempt is no longer active.")
	}
	if reviewOnly && run.StopRequested {
		return out, invalid("review_run_stopped", "Review continuation is unavailable for a stopped run.")
	}
	ad := attempt.Admission
	if ad == nil {
		return out, invalid("worker_child_missing", "The accepted child admission is missing.")
	}
	acceptedRevision, _ := strconv.ParseUint(accepted.ConfigRevision.String(), 10, 64)
	return seam.DAGWorkerTarget{
		RunID: run.RunID, TaskID: task.ID, AttemptID: attempt.ID,
		WorkOriginID: w.WorkOriginID, InvocationID: invocation.InvocationID, OperationID: id.OperationID,
		PrincipalID: seam.OpaqueID(run.Principal), StandingAgentID: ad.Child.StandingAgentID,
		ConfigRevision: acceptedRevision, Child: seam.ConversationCoordinate{ConversationID: accepted.ConversationID,
			StandingAgentID: accepted.StandingAgentID, HeadID: accepted.ConversationHeadID, Generation: accepted.ExpectedConversationGeneration},
	}, nil
}
