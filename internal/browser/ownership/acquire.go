package ownership

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Acquire's serial slot orders native gate changes, but never blocks priority
// revocation. Each publication and dependency wait is bound to its own epoch.
// Admission is by registered ownership principal, so every surface uses the
// same accepted identity, auto-acquire latch, grant order and refusal codes.
// humanInput is the newest human message the operation has received; the
// Allow agent grant is ordered against it (grant_order.go). A withdrawn
// surface cannot renew its lease.
func (a *Authority) Acquire(ctx context.Context, actor seam.BrowserActor, humanInput seam.OpaqueID, lifetime <-chan struct{}) (func() error, error) {
	if !validActor(actor) || done(lifetime) {
		return nil, fmt.Errorf("browser ownership: missing or expired accepted identity")
	}
	if !a.beginOperation() {
		return nil, fmt.Errorf("browser ownership: authority is shutting down")
	}
	defer a.operations.Done()
	if !a.enter() {
		// Wait for the serial slot, bounded so a hung transition cannot hang the caller.
		select {
		case a.serial <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(controlTransitionWait):
			return nil, fmt.Errorf("browser ownership: the browser is still changing hands; try again in a moment")
		}
	}
	defer a.leave()
	before := a.Snapshot()
	s := clone(before)
	a.mu.Lock()
	sight := a.sightLocked(actor.OperationID, humanInput, lifetime)
	grant := a.grant
	a.mu.Unlock()
	if s.State == "agent" {
		if s.Owner == nil || *s.Owner != actor {
			ownerOperation := seam.OpaqueID("")
			if s.Owner != nil {
				ownerOperation = s.Owner.OperationID
			}
			return nil, a.refusal(actor, s, "another_operation_owns_input", fmt.Sprintf("another operation owns input (accepted operation %s currently owns browser input)", ownerOperation))
		}
		if s.ExpiresAt == nil || !time.Now().Before(*s.ExpiresAt) {
			return nil, a.refusal(actor, s, "lease_expired", "this browser input lease expired; the same accepted operation may retry after ownership returns to human")
		}
		expires := time.Now().UTC().Add(leaseDuration)
		s.ExpiresAt = &expires
		if err := a.persist(before, &s, "renewed"); err != nil {
			return nil, err
		}
		if !a.publishIf(s, before.Revision) {
			return nil, revoked()
		}
		return a.guard(s.Revision, actor.OperationID), nil
	}
	if s.State != "human" {
		reason := "transition_pending"
		message := "browser ownership transition is pending; retry this accepted operation after it settles"
		if s.State == "unavailable" {
			reason = "ownership_unavailable"
			message = "browser ownership is unavailable; operator/native recovery is required"
		}
		return nil, a.refusal(actor, s, reason, message)
	}
	if !s.AutoAcquire {
		if s.Resumable && s.PreviousOwner != nil && s.PreviousOwner.OperationID == actor.OperationID {
			return nil, a.refusal(actor, s, "operator_revoked_grant_resumable", fmt.Sprintf("browser ownership was revoked by %s; use Watch it work to resume this exact operation %s", s.Cause, actor.OperationID))
		}
		if s.Resumable && s.PreviousOwner != nil {
			return nil, a.refusal(actor, s, "operator_revoked_grant_other_operation", fmt.Sprintf("browser ownership was revoked by %s; use Watch it work only for displaced operation %s, or Allow agent for a new operation", s.Cause, s.PreviousOwner.OperationID))
		}
		return nil, a.refusal(actor, s, "operator_revoked_grant", fmt.Sprintf("browser ownership was revoked by %s; use Allow agent before sending a new operation", s.Cause))
	}
	if sight.grant < grant {
		return nil, a.refusal(actor, s, "accepted_before_latest_grant", "the latest Allow agent applies to work started by a message sent after it; ask the person to send a new message",
			"grant", grant, "sighted_under_grant", sight.grant, "human_input_id", humanInput)
	}
	a.log.Info("browser ownership acquisition admitted", "module", "browser", "operation_id", actor.OperationID,
		"endpoint_id", actor.EndpointID, "target_id", a.target, "generation", a.generation, "revision", before.Revision)
	s.Revision++
	s.State, s.Owner, s.Cause, s.Resumable = "transition", &actor, "acquiring", false
	a.mu.Lock()
	if a.state.Revision != before.Revision {
		a.mu.Unlock()
		return nil, revoked()
	}
	a.ownerDone = lifetime
	a.setLocked(s)
	a.mu.Unlock()
	a.notify()
	if err := a.persist(before, &s, "acquiring"); err != nil {
		return nil, a.fail(s, err)
	}
	if err := a.nativeEpoch(ctx, s.Revision, string(actor.StandingAgentID)); err != nil {
		return nil, a.fail(s, err)
	}
	if err := a.finishAgent(s, "acquired"); err != nil {
		return nil, err
	}
	return a.guard(s.Revision, actor.OperationID), nil
}

func (a *Authority) finishAgent(s seam.BrowserOwnership, cause string) error {
	before := a.Snapshot()
	if before.Revision != s.Revision {
		return revoked()
	}
	a.mu.RLock()
	ended := done(a.ownerDone)
	a.mu.RUnlock()
	if ended {
		return a.fail(s, fmt.Errorf("browser ownership: operation ended during acquisition"))
	}
	expires := time.Now().UTC().Add(leaseDuration)
	s.State, s.ExpiresAt, s.EffectUnobserved = "agent", &expires, false
	if err := a.persist(before, &s, cause); err != nil {
		return a.fail(s, err)
	}
	if !a.publishIf(s, s.Revision) {
		return revoked()
	}
	return nil
}

func (a *Authority) guard(revision uint64, op seam.OpaqueID) func() error {
	return func() error {
		a.mu.RLock()
		defer a.mu.RUnlock()
		s := a.state
		if s.State != "agent" || s.Revision != revision || s.Owner == nil || s.Owner.OperationID != op || s.ExpiresAt == nil || !time.Now().Before(*s.ExpiresAt) || done(a.ownerDone) {
			return revoked()
		}
		// The person acted in the page while this operation drives it, so the
		// rest of the action stops here, at its next native unit (operator_mark.go,
		// errOperatorTookOver): the mark waits for the next browser tool call.
		// This guard is not given a tab, so a click in a tab other than the one
		// the action drives stops it too; it is refused, never done elsewhere.
		if mark := a.tookOver; mark != nil && mark.operation == op {
			return errOperatorTookOver()
		}
		return nil
	}
}

// HumanGuard fences both admission and queued execution against this revision.
func (a *Authority) HumanGuard(expected ...uint64) func() error {
	revision := a.Snapshot().Revision
	if len(expected) > 0 {
		revision = expected[0]
	}
	return func() error {
		a.mu.RLock()
		defer a.mu.RUnlock()
		if a.state.State != "human" || a.state.Revision != revision {
			return fmt.Errorf("browser ownership: human_does_not_own_input")
		}
		return nil
	}
}
