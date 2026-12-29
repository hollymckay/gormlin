package goals

import (
	"sort"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Only unfinished work belongs on the startup queue. An ended goal can
// still owe the first accounting of a completion, a cancellation result or
// a child's outcome. Enqueue the id before publishing that state, dequeue
// after settlement. A crash on either side can leave an extra id but not
// hide a pending operation. Only the goal itself says what work is due.
const pendingFolder = "goal-work"

func (g *goal) pendingWork() bool {
	for _, c := range g.body.Cancellations {
		if cancellationPending(c.State) {
			return true
		}
	}
	for _, c := range g.body.Children {
		if c.State == "outstanding" {
			return true
		}
	}
	for _, r := range completionReceipts(g) {
		found := false
		for _, a := range g.body.Accounting {
			if a.CompletionReceiptID == r.ReceiptID {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

func (s *Store) pendingGoals() ([]*goal, error) {
	names, err := s.homes.Files.List(pendingFolder, ".json")
	if err != nil {
		return nil, err
	}
	var out []*goal
	for _, name := range names {
		id := seam.OpaqueID(strings.TrimSuffix(name, ".json"))
		job, err := s.readJob(id)
		if isMissingGoal(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		g, err := decodeGoal(job)
		if err != nil {
			return nil, err
		}
		if goalEnded(g) {
			out = append(out, g)
		}
	}
	sortGoals(out)
	return out, nil
}

func (s *Store) recovering(lists ...string) ([]*goal, error) {
	goals, err := s.unfinished()
	if err != nil {
		return nil, err
	}
	pending, err := s.pendingGoals()
	if err != nil {
		return nil, err
	}
	for _, row := range pending {
		g, err := s.hist.selected(row.job, lists...)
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
