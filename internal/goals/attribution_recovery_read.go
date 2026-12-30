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
	if err := s.ensureAttributionIndex(ctx); err != nil {
		return out, err
	}
	var children []childConversationOwner
	s.attr.mu.Lock()
	for origin, owner := range s.attr.origin {
		if !owner.command && string(origin) > cursor {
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
		c := seam.GoalChildAttributionCandidate{GoalID: g.id(), GoalRevision: child.GoalRevision, PrincipalID: g.body.PrincipalID,
			StandingAgentID: g.body.StandingAgentID, WorkOriginID: child.WorkOriginID, ParentOperationID: child.ParentOperationID}
		// The parent operation may have run in an earlier process; its
		// snapshot is then rebuilt from the goal file's link (durable_link.go).
		parent, rebuilt, found, err := s.parentSnapshotOf(g, child)
		if err != nil {
			return out, err
		}
		// The parent snapshot is the app's own record of the parent's goal: found is enough to attribute.
		c.ParentSnapshotFound, c.ParentSnapshotValid = found, found
		if found && !rebuilt {
			c.ParentWorkOriginID, c.ParentWorkRole = parent.WorkOriginID, parent.WorkRole
		}
		out.Candidates = append(out.Candidates, c)
	}
	if out.Candidates == nil {
		out.Candidates = []seam.GoalChildAttributionCandidate{}
	}
	return out, nil
}

var _ seam.GoalChildAttributionRecovery = (*Store)(nil)
