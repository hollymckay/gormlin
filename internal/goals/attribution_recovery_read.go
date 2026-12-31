package goals

import (
	"context"
	"fmt"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// GoalChildAttributionRecoveryPage lists linked child work origins in origin
// order together with what this process still knows of their parent operation.
func (s *Store) GoalChildAttributionRecoveryPage(ctx context.Context, cursor string, limit int) (seam.GoalChildAttributionPage, error) {
	var out seam.GoalChildAttributionPage
	if limit < 0 || limit > 100 {
		return out, fmt.Errorf("goals: attribution recovery page bounds are invalid")
	}
	if limit == 0 {
		limit = 25
	}
	// A membership proves one request, not that the usage log has no others.
	// Page the origin keys before opening any parent records.
	if err := s.indexWorking(ctx); err != nil {
		return out, err
	}
	var children []childConversationOwner
	s.attr.mu.Lock()
	for origin, owner := range s.attr.origin {
		state := s.attr.rows[owner.goal].state
		if (state == seam.GoalActive || state == seam.GoalBlocked) && !owner.command && string(origin) > cursor {
			children = append(children, childConversationOwner{owner.goal, origin})
		}
	}
	s.attr.mu.Unlock()
	sort.Slice(children, func(i, j int) bool { return children[i].origin < children[j].origin })
	if len(children) > limit {
		children = children[:limit]
		out.NextCursor = string(children[limit-1].origin)
	}
	parents := map[seam.OpaqueID]*goal{}
	for _, item := range children {
		g := parents[item.goal]
		if g == nil {
			job, err := s.readJob(item.goal)
			if isMissingGoal(err) {
				continue
			}
			if err != nil {
				return out, err
			}
			g, err = s.selected(ctx, job, "children", "specs")
			if err != nil {
				return out, err
			}
			parents[item.goal] = g
		}
		i := childIndex(g, item.origin)
		if i < 0 {
			continue
		}
		child := g.body.Children[i]
		c, err := s.attributionCandidate(g, child)
		if err != nil {
			return out, err
		}
		out.Candidates = append(out.Candidates, c)
	}
	if out.Candidates == nil {
		out.Candidates = []seam.GoalChildAttributionCandidate{}
	}
	return out, nil
}

var _ seam.GoalChildAttributionRecovery = (*Store)(nil)

func (s *Store) attributionCandidate(g *goal, child childRecord) (seam.GoalChildAttributionCandidate, error) {
	c := seam.GoalChildAttributionCandidate{GoalID: g.id(), GoalRevision: child.GoalRevision, PrincipalID: g.body.PrincipalID,
		StandingAgentID: g.body.StandingAgentID, WorkOriginID: child.WorkOriginID, ParentOperationID: child.ParentOperationID}
	// The parent operation may have run in an earlier process; its
	// snapshot is then rebuilt from the goal file's link (durable_link.go).
	parent, rebuilt, found, err := s.parentSnapshotOf(g, child)
	if err != nil {
		return c, err
	}

	c.ParentSnapshotFound, c.ParentSnapshotValid = found, found && parent.GoalID == c.GoalID && parent.GoalRevision == c.GoalRevision && parent.PrincipalID == c.PrincipalID && parent.StandingAgentID == c.StandingAgentID
	if found && !rebuilt {
		c.ParentWorkOriginID, c.ParentWorkRole = parent.WorkOriginID, parent.WorkRole
	}
	return c, nil
}

// GoalAttributionInputs opens only the selected goal. A membership proves
// one request, not that this invocation had no later requests.
type GoalAttributionInputs struct {
	Principal  seam.OpaqueID
	Candidates []seam.GoalChildAttributionCandidate
	Known      map[seam.OpaqueID]seam.GoalUsageMembership
	Sources    map[seam.OpaqueID]map[seam.OpaqueID]bool
}

func (s *Store) AttributionInputs(ctx context.Context, principal, id seam.OpaqueID) (GoalAttributionInputs, error) {
	var out GoalAttributionInputs
	job, err := s.readJob(id)
	if err != nil {
		return out, err
	}
	g, err := s.selected(ctx, job, "specs", "children", "memberships")
	if err != nil {
		return out, err
	}
	if principal != "" && principal != g.body.PrincipalID {
		return out, fmt.Errorf("goals: attribution scope changed")
	}
	if g.body.State == seam.GoalPaused {
		return out, nil
	}
	out.Principal = g.body.PrincipalID
	for _, child := range g.body.Children {
		if child.Kind == childKindJob {
			continue
		}
		c, err := s.attributionCandidate(g, child)
		if err != nil {
			return out, err
		}
		out.Candidates = append(out.Candidates, c)
	}
	out.Known = make(map[seam.OpaqueID]seam.GoalUsageMembership, len(g.body.Memberships))
	out.Sources = make(map[seam.OpaqueID]map[seam.OpaqueID]bool)
	for _, m := range g.body.Memberships {
		out.Known[m.AttemptID] = m.membership()
		if m.OriginID != "" && m.SourceOperationID != "" {
			if out.Sources[m.OriginID] == nil {
				out.Sources[m.OriginID] = make(map[seam.OpaqueID]bool)
			}
			out.Sources[m.OriginID][m.SourceOperationID] = true
		}
	}
	return out, nil
}
