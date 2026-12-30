package goals

import (
	"context"
	"fmt"
	"sort"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// AppendEfficiencyAssessment keeps a computed assessment in the goal it is about.
func (s *Store) AppendEfficiencyAssessment(ctx context.Context, assessment seam.GoalEfficiencyAssessment) error {
	if assessment.GoalID == "" || assessment.AssessmentID == "" {
		return fmt.Errorf("goals: efficiency assessment needs its goal and id")
	}
	return s.mutate(assessment.GoalID, func(g *goal) error {
		g.body.Assessments = append(g.body.Assessments, assessment)
		return nil
	})
}

// EfficiencyAssessments returns the stored assessments of the goals in scope,
// oldest first.
func (s *Store) EfficiencyAssessments(ctx context.Context, goalID, standing seam.OpaqueID) ([]seam.GoalEfficiencyAssessment, error) {
	goals, err := s.withLists(ctx, "efficiency_assessments")
	if err != nil {
		return nil, err
	}
	out := []seam.GoalEfficiencyAssessment{}
	for _, g := range goals {
		if (goalID != "" && g.id() != goalID) || (standing != "" && g.body.StandingAgentID != standing) {
			continue
		}
		out = append(out, g.body.Assessments...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// EfficiencyAcceptances returns the principal's acceptance events, oldest
// first, for one goal or for every goal of one standing agent.
func (s *Store) EfficiencyAcceptances(ctx context.Context, principal, goalID, standing seam.OpaqueID) ([]seam.GoalEfficiencyAcceptanceEvent, error) {
	var goals []*goal
	var err error
	if goalID == "" && standing == "" {
		// Cross-goal lineage must still find a predecessor after its goal is archived.
		var jobs *jobfiles.Store
		var retained []jobfiles.Job
		jobs, err = s.jobs()
		if err == nil {
			retained, err = jobs.ListRetainedStrict(KindGoal)
		}
		if err == nil {
			for _, job := range retained {
				var g *goal
				g, err = s.hist.selected(ctx, job, "efficiency_acceptances")
				if err != nil {
					break
				}
				goals = append(goals, g)
			}
		}
	} else {
		goals, err = s.withLists(ctx, "efficiency_acceptances")
	}
	if err != nil {
		return nil, err
	}
	out := []seam.GoalEfficiencyAcceptanceEvent{}
	for _, g := range goals {
		if (goalID != "" && g.id() != goalID) || (standing != "" && g.body.StandingAgentID != standing) {
			continue
		}
		for _, event := range g.body.Acceptances {
			if principal == "" || event.PrincipalID == principal {
				out = append(out, event)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].AcceptanceID < out[j].AcceptanceID
	})
	return out, nil
}
