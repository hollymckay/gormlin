package goalruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReconcileUsageAttributionPage repairs only child work whose exact goal link,
// parent snapshot, child origin, invocation, and canonical usage attempt agree.
func (r *Runtime) ReconcileUsageAttributionPage(ctx context.Context, cursor string, limit int) (string, bool, error) {
	if r == nil || r.store == nil {
		return "", false, fmt.Errorf("goal attribution recovery requires an available store")
	}
	page, err := r.store.GoalChildAttributionRecoveryPage(ctx, cursor, limit)
	if err != nil {
		return "", false, err
	}
	var failures []error
	productive := false
	for _, candidate := range page.Candidates {
		if err = ctx.Err(); err != nil {
			return page.NextCursor, productive, errors.Join(errors.Join(failures...), err)
		}
		changed, reconcileErr := r.reconcileChildAttribution(ctx, candidate, goals.GoalAttributionInputs{})
		productive = productive || changed
		if reconcileErr != nil {
			failures = append(failures, reconcileErr)
		}
	}
	return page.NextCursor, productive, errors.Join(failures...)
}

// ReconcileUsageAttribution repeats bounded cursor passes only after durable
// snapshot or membership inserts, allowing earlier descendants to see a newly
// repaired parent. This explicit working-set repair is not a startup task.
func (r *Runtime) ReconcileUsageAttribution(ctx context.Context, limit int) error {
	if r == nil || r.store == nil {
		return fmt.Errorf("goal attribution recovery requires an available store")
	}
	r.tally.reset()
	if err := r.store.RecoverRetainedGoalChildren(ctx); err != nil {
		return err
	}
	var failures []error
	for pass := 1; ctx.Err() == nil; pass++ {
		productivePass := false
		r.tally.startPass()
		passStarted := time.Now()
		for cursor := ""; ctx.Err() == nil; {
			next, productive, err := r.ReconcileUsageAttributionPage(ctx, cursor, limit)
			productivePass = productivePass || productive
			if err != nil {
				failures = append(failures, err)
			}
			if next == "" {
				break
			}
			if next == cursor {
				failures = append(failures, fmt.Errorf("goal attribution recovery cursor repeated"))
				return errors.Join(errors.Join(failures...), ctx.Err())
			}
			cursor = next
		}
		counts := r.tally.counts()
		slog.Default().Info("goal usage attribution recovery pass", "module", "goals", "pass", pass, "candidates", counts.Candidates, "newly_attributed_so_far", counts.NewlyAttributed,
			"already_attributed", counts.AlreadyAttributed, "productive", productivePass, "another_pass", productivePass, "elapsed_ms", time.Since(passStarted).Milliseconds())
		if !productivePass {
			return errors.Join(errors.Join(failures...), ctx.Err())
		}
	}
	return errors.Join(errors.Join(failures...), ctx.Err())
}

func (r *Runtime) reconcileChildAttribution(ctx context.Context, candidate seam.GoalChildAttributionCandidate, inputs goals.GoalAttributionInputs) (bool, error) {
	r.tally.add(func(c *AttributionRecoveryCounts) { c.Candidates++ })
	if !candidate.ParentSnapshotValid {
		r.tally.add(func(c *AttributionRecoveryCounts) { c.Incomplete++ })
		r.tally.notAttributable("parent_goal_snapshot_unavailable")
		return false, fmt.Errorf("child %s: exact parent goal snapshot is unavailable or inconsistent", candidate.WorkOriginID)
	}
	if r.childAttributionReader == nil || r.usageOperations == nil {
		return false, fmt.Errorf("goal attribution recovery readers are unavailable")
	}
	source, err := r.childAttributionReader.ReadGoalChildAttributionSource(ctx, candidate.ParentOperationID, candidate.WorkOriginID)
	if err != nil {
		r.tally.add(func(c *AttributionRecoveryCounts) { c.Incomplete++ })
		reason := "child_execution_evidence_unavailable"
		var typed seam.TypedError
		if errors.As(err, &typed) && typed.UnderlyingCause.Type != "" {
			reason = typed.UnderlyingCause.Type
			err = fmt.Errorf("child %s of parent operation %s: %w (reason %s)", candidate.WorkOriginID, candidate.ParentOperationID, err, typed.UnderlyingCause.Type)
		}
		r.tally.notAttributable(reason)
		return false, err
	}
	if source.OperationID == "" || source.WorkOriginID != candidate.WorkOriginID || source.ParentOperationID != candidate.ParentOperationID || source.PrincipalID != candidate.PrincipalID {
		return false, fmt.Errorf("child %s: inconsistent execution evidence", candidate.WorkOriginID)
	}
	// Only positive contradictory evidence can qualify an earlier link.
	corrected := false
	sources := inputs.Sources[candidate.WorkOriginID]
	if inputs.Known == nil || len(sources) > 1 || len(sources) == 1 && !sources[source.OperationID] {
		corrected, err = r.store.RecordGoalUsageAttributionRepair(ctx, seam.GoalUsageAttributionRepair{Candidate: candidate, Source: source,
			Disposition: "source_verified", ObservedAt: time.Now().UTC()})
		if err != nil {
			return false, err
		}
	}
	attempts, err := r.usageOperations.AttemptsByOperation(ctx, source.OperationID)
	if err != nil {
		return corrected, err
	}
	if len(attempts) == 0 {
		r.tally.add(func(c *AttributionRecoveryCounts) { c.NoUsageAttempts++ })
		r.tally.notAttributable("no_usage_attempts")
		return corrected, nil
	}
	var failures []error
	productive := corrected
	// One write for all of this child's attempts: a save per attempt rewrote
	// the goal file once per usage attempt (927 times at the 2026-11-22 restart).
	repairs := make([]seam.GoalUsageAttributionRepair, 0, len(attempts))
	for _, attempt := range attempts {
		if attempt.Attribution.OperationID != source.OperationID || attempt.Attribution.AttemptID == "" ||
			attempt.Attribution.ConversationID != "" && attempt.Attribution.ConversationID != source.ConversationID {
			failures = append(failures, fmt.Errorf("usage attempt does not match the exact child operation"))
			continue
		}
		if m, ok := inputs.Known[attempt.Attribution.AttemptID]; ok && m.GoalRevision == candidate.GoalRevision && m.WorkRole == "delegated" {
			continue
		}
		repairs = append(repairs, seam.GoalUsageAttributionRepair{Candidate: candidate, Source: source, AttemptID: attempt.Attribution.AttemptID,
			Disposition: "attributed", ObservedAt: time.Now().UTC()})
	}
	changes, recordErr := r.store.RecordGoalUsageAttributionRepairs(ctx, repairs)
	for _, changed := range changes {
		r.tally.attributed(changed)
		productive = productive || changed
	}
	if recordErr != nil {
		failures = append(failures, recordErr)
	}
	return productive, errors.Join(failures...)
}
