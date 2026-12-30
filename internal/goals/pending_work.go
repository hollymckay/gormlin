package goals

import (
	"context"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Derive the queue from durable records at boot and after every save. Each
// recovery visits only the goals owing its particular kind of work.
type workDue uint8

const (
	oweCancellation workDue = 1 << iota
	oweCommand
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
	for _, c := range g.body.Children {
		if c.Kind == childKindJob && c.State == "outstanding" {
			due |= oweCommand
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
		if g.layout != nil && i < len(g.layout.completions) && a.SnapshotID == "" {
			checked := g.layout.completions[i].checked
			for _, m := range g.body.Memberships[checked:] {
				if m.GoalRevision <= r.Revision {
					return false
				}
			}
			return true
		}
		return membershipsCovered(g.body.Memberships, r.Revision, a.Accounting.Attempts)
	}
	return false
}

func (m membershipRecord) membership() seam.GoalUsageMembership {
	return seam.GoalUsageMembership{AttemptID: m.AttemptID, GoalRevision: m.GoalRevision, WorkRole: m.WorkRole}
}

func membershipSet(ms []membershipRecord, rev uint64) map[seam.GoalUsageMembership]bool {
	missing := make(map[seam.GoalUsageMembership]bool, len(ms))
	for _, m := range ms {
		if m.GoalRevision <= rev {
			missing[m.membership()] = true
		}
	}
	return missing
}
func membershipsCovered(ms []membershipRecord, rev uint64, attempts []seam.GoalAttemptAccounting) bool {
	missing := membershipSet(ms, rev)
	for _, a := range attempts {
		delete(missing, a.Membership)
	}
	return len(missing) == 0
}

func (s *Store) pendingGoals(ctx context.Context) ([]goalRow, error) {
	if err := s.ensureAttributionIndex(ctx); err != nil {
		return nil, err
	}
	return s.indexRows(true), nil
}
func (s *Store) recovering(ctx context.Context, want workDue, lists ...string) ([]*goal, error) {
	goals, err := s.unfinished()
	if err != nil {
		return nil, err
	}
	pending, err := s.pendingGoals(ctx)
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
		g, err := s.selected(ctx, job, lists...)
		if err != nil {
			return nil, err
		}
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
