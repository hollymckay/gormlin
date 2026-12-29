package goals

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Derive the queue from durable records at boot and after every save. Each
// recovery visits only the goals owing its particular kind of work.
type workDue uint8

const (
	oweCancellation workDue = 1 << iota
	oweCommand
	oweChild
	oweAttribution
	oweAccounting
)

func (g *goal) pendingWork() (due workDue) {
	if !goalEnded(g) {
		return 0
	}
	for _, c := range g.body.Cancellations {
		if cancellationPending(c.State) {
			due |= oweCancellation
		}
	}
	attributed := settledAttributions(g)
	for _, c := range g.body.Children {
		if c.Kind == childKindJob {
			if c.State == "outstanding" {
				due |= oweCommand
			}
			continue
		}
		if c.State == "outstanding" {
			due |= oweChild
		}
		if !attributed[c.WorkOriginID] {
			due |= oweAttribution
		}
	}
	for _, r := range completionReceipts(g) {
		if !g.settled(r) {
			due |= oweAccounting
		}
	}
	return due
}

func (g *goal) settled(r seam.GoalReceipt) bool {
	if len(g.body.Unallocated) > 0 {
		return false
	}
	for i := len(g.body.Accounting) - 1; i >= 0; i-- {
		a := g.body.Accounting[i]
		if a.CompletionReceiptID != r.ReceiptID {
			continue
		}
		if a.State != "settled" || a.GoalRevision != r.Revision {
			return false
		}
		// A projected header has already been checked on the open sidecar.
		if g.hist == nil {
			return true
		}
		return membershipsCovered(g.body.Memberships, r.Revision, a.Accounting.Attempts, func(a seam.GoalAttemptAccounting) seam.GoalUsageMembership { return a.Membership })
	}
	return false
}

func membershipsCovered[T any](ms []membershipRecord, rev uint64, attempts []T, membership func(T) seam.GoalUsageMembership) bool {
	seen := make(map[seam.GoalUsageMembership]bool, len(attempts))
	for _, a := range attempts {
		seen[membership(a)] = true
	}
	for _, m := range ms {
		if m.GoalRevision <= rev && !seen[seam.GoalUsageMembership{AttemptID: m.AttemptID, WorkRole: m.WorkRole, GoalRevision: m.GoalRevision}] {
			return false
		}
	}
	return true
}

func (s *Store) pendingGoals() ([]goalRow, error) {
	if err := s.ensureAttributionIndex(); err != nil {
		return nil, err
	}
	return s.indexRows(true), nil
}
func (s *Store) recovering(want workDue, lists ...string) ([]*goal, error) {
	goals, err := s.unfinished()
	if err != nil {
		return nil, err
	}
	pending, err := s.pendingGoals()
	if err != nil {
		return nil, err
	}
	for _, row := range pending {
		if row.owes&want == 0 {
			continue
		}
		job, err := s.readJob(row.id)
		if isMissingGoal(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		g, err := s.hist.selected(job, lists...)
		if err != nil {
			return nil, err
		}
		s.overlay(g)
		goals = append(goals, g)
	}
	sortGoals(goals)
	return goals, nil
}

func sortGoals(goals []*goal) {
	sort.SliceStable(goals, func(i, j int) bool {
		if !goals[i].job.CreatedAt.Equal(goals[j].job.CreatedAt) {
			return goals[i].job.CreatedAt.Before(goals[j].job.CreatedAt)
		}
		return goals[i].job.ID < goals[j].job.ID
	})
}
