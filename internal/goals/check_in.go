package goals

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// CheckInCandidate is an active goal parked on child work or an operator Stop,
// whose agent has made no request since IdleSince.
type CheckInCandidate struct {
	GoalID      seam.OpaqueID
	PrincipalID seam.OpaqueID
	IdleSince   time.Time
	Outstanding int
	// HostRestart marks a goal whose last turn the previous process's shutdown
	// cut off: it is due at once, not after the interval, and its turn is told
	// so. InterruptedOperationID is that turn; BootEpoch this process's boot.
	HostRestart            bool
	InterruptedOperationID seam.OpaqueID
	BootEpoch              seam.OpaqueID
	// StartupResume is the exact operator receipt the published host must handle.
	StartupResume *seam.GoalReceipt
	// Crash marks a HostRestart candidate whose previous process crashed
	// instead of shutting down: its one resume after a crash (crash_resume.go).
	Crash            bool
	CrashResumeCount int
	// ProviderRetry marks a goal waiting out a transient model-provider
	// failure whose backoff is over (continuation_provider_wait.go): due at its
	// own moment, not after the interval. ProviderFailures is the run's length;
	// ProviderCause the last failure's cause.
	ProviderRetry    bool
	ProviderFailures int
	ProviderCause    string
}

// DueCheckIns lists active goals parked on child work or an operator Stop
// whose agent has been idle for at least the interval. A goal
// with a turn in flight, a continuation admitted, or a state other than
// active is never listed: its own next boundary decides.
func (s *Store) DueCheckIns(ctx context.Context, now time.Time, interval time.Duration) ([]CheckInCandidate, error) {
	goals, err := s.unfinished()
	if err != nil {
		return nil, err
	}
	var out []CheckInCandidate
	for _, g := range goals {
		if receipt := startupResumeReceipt(g); receipt != nil {
			out = append(out, CheckInCandidate{GoalID: g.id(), PrincipalID: g.body.PrincipalID,
				IdleSince: receipt.CreatedAt, StartupResume: receipt})
			continue
		}
		if claim, ok := hostInterrupted(g, s.epoch); ok {
			candidate := CheckInCandidate{GoalID: g.id(), PrincipalID: g.body.PrincipalID, IdleSince: claim.At,
				HostRestart: true, InterruptedOperationID: claim.OperationID, BootEpoch: s.epoch, Crash: claim.Crash}
			if g.body.CrashResume != nil {
				candidate.CrashResumeCount = g.body.CrashResume.Count
			}
			out = append(out, candidate)
			continue
		}
		if at, failures, waiting := providerRetryAt(g); waiting {
			if !now.Before(at) {
				last := g.body.Decisions[len(g.body.Decisions)-1]
				cause := ""
				if last.TurnFailure != nil {
					cause = last.TurnFailure.Cause
				}
				out = append(out, CheckInCandidate{GoalID: g.id(), PrincipalID: g.body.PrincipalID, IdleSince: last.RecordedAt,
					ProviderRetry: true, ProviderFailures: failures, ProviderCause: cause})
			}
			continue
		}
		idle, parked := parkedSince(g)
		if !parked || now.Sub(idle) < interval {
			continue
		}
		n := len(g.body.Decisions)
		out = append(out, CheckInCandidate{GoalID: g.id(), PrincipalID: g.body.PrincipalID, IdleSince: idle,
			Outstanding: outstandingChildCount(g) + len(g.body.Decisions[n-1].OutstandingDAGRuns)})
	}
	return out, nil
}

// NextCheckIn is the earliest moment an active parked goal
// becomes due for a check-in under the same rule as DueCheckIns: its agent
// idle for interval. False when no goal is parked. A goal's decisions,
// memberships and state change only through its file's save, which raises
// Subscribe, so the moment is read again then.
func (s *Store) NextCheckIn(ctx context.Context, interval time.Duration) (time.Time, bool, error) {
	goals, err := s.unfinished()
	if err != nil {
		return time.Time{}, false, err
	}
	var next time.Time
	for _, g := range goals {
		if receipt := startupResumeReceipt(g); receipt != nil {
			if next.IsZero() || receipt.CreatedAt.Before(next) {
				next = receipt.CreatedAt
			}
			continue
		}
		if claim, ok := hostInterrupted(g, s.epoch); ok {
			// Due at once: the moment is the interruption itself, already past.
			if next.IsZero() || claim.At.Before(next) {
				next = claim.At
			}
			continue
		}
		if at, _, waiting := providerRetryAt(g); waiting {
			if next.IsZero() || at.Before(next) {
				next = at
			}
			continue
		}
		if idle, parked := parkedSince(g); parked {
			if at := idle.Add(interval); next.IsZero() || at.Before(next) {
				next = at
			}
		}
	}
	return next, !next.IsZero(), nil
}

// parkedSince reports whether the goal is active with its latest boundary
// waiting on child work, and since when its own agent has been idle: the later
// of that boundary and the agent's last request under the goal.
func parkedSince(g *goal) (time.Time, bool) {
	n := len(g.body.Decisions)
	if g.body.State != seam.GoalActive || n == 0 {
		return time.Time{}, false
	}
	outcome := g.body.Decisions[n-1].Outcome
	if outcome != seam.GoalBoundaryAwaitChildren && outcome != seam.GoalBoundaryAwaitOperator {
		return time.Time{}, false
	}
	return agentIdleSince(g, g.body.Decisions[n-1].RecordedAt), true
}

// agentIdleSince is the later of a boundary and the agent's last primary
// request under the goal.
func agentIdleSince(g *goal, boundary time.Time) time.Time {
	idle := boundary
	for i := len(g.body.Memberships) - 1; i >= 0; i-- {
		if m := g.body.Memberships[i]; m.WorkRole == "primary" {
			if m.LinkedAt.After(idle) {
				idle = m.LinkedAt
			}
			break
		}
	}
	return idle
}
