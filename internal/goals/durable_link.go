package goals

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// linkedParentSnapshot rebuilds from the goal file the snapshot that a child
// link names as its parent operation: the goal, the revision the link was made
// at, that revision's spec, and the owner scope are all in jobs/goal/<goal>.json.
// The in-process snapshot (opmem.go) is only the faster copy of this. The work
// role and parent work origin of the parent operation are not in the goal
// file, so they stay empty here rather than being guessed.
func linkedParentSnapshot(g *goal, c childRecord) (seam.GoalExecutionSnapshot, bool) {
	rev, ok := g.specAt(c.GoalRevision)
	if !ok || c.ParentOperationID == "" {
		return seam.GoalExecutionSnapshot{}, false
	}
	return seam.GoalExecutionSnapshot{OperationID: c.ParentOperationID, GoalID: g.id(), GoalRevision: c.GoalRevision,
		PrincipalID: g.body.PrincipalID, StandingAgentID: g.body.StandingAgentID, Spec: rev.Spec, CapturedAt: c.LinkedAt}, true
}

// parentSnapshotOf returns the live snapshot of a child link's parent
// operation, or the one the goal file's link makes exact. It is for attribution
// recovery, which compares only the snapshot's goal, revision, scope, role, origin and spec; so it takes the
// in-memory snapshot as it is and does not read the goal file again for the activation receipt that
// snapshotFor resolves. That read ran once per child attempt under the goal's write lock and made one recovery
// batch hold the lock for ~1 s at boot.
func (s *Store) parentSnapshotOf(g *goal, c childRecord) (snap seam.GoalExecutionSnapshot, rebuilt, ok bool, err error) {
	if snap, found := s.ops.snapshot(c.ParentOperationID); found {
		return snap, false, true, nil
	}
	snap, ok = linkedParentSnapshot(g, c)
	return snap, true, ok, nil
}

// GoalExecutionForChildOrigin resolves the goal a child work origin is linked
// to from the goal file's durable link, for children whose parent operation
// ended with an earlier process. Only a child still outstanding resolves, so a
// replay never rewrites a settled outcome. parentResource, when set, must be
// the link's parent operation.
func (s *Store) GoalExecutionForChildOrigin(ctx context.Context, parentResource, origin seam.OpaqueID) (seam.GoalExecutionCaptureReply, error) {
	if origin == "" {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: exact child work origin required")
	}
	return s.childOriginExecution(ctx, parentResource, origin)
}

// childOriginExecution reads the goal file's durable link; it takes no lock.
func (s *Store) childOriginExecution(ctx context.Context, parentResource, origin seam.OpaqueID) (seam.GoalExecutionCaptureReply, error) {
	id, err := s.childOwner(ctx, origin)
	if err != nil || id == "" {
		return seam.GoalExecutionCaptureReply{}, err
	}
	job, err := s.readJob(id)
	if err != nil {
		return seam.GoalExecutionCaptureReply{}, err
	}
	g, err := s.selected(ctx, job, "children", "specs")
	if err != nil {
		return seam.GoalExecutionCaptureReply{}, err
	}
	idx := childIndex(g, origin)
	if idx < 0 {
		return seam.GoalExecutionCaptureReply{}, nil
	}
	c := g.body.Children[idx]
	if c.State != "outstanding" || parentResource != "" && c.ParentOperationID != parentResource {
		return seam.GoalExecutionCaptureReply{}, nil
	}
	snap, ok := linkedParentSnapshot(g, c)
	if !ok {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: child work origin %s link has no exact goal revision", origin)
	}
	snap.WorkRole, snap.WorkOriginID = "delegated", origin
	s.logEvent("goal child origin resolved from the goal file link", "goal_id", g.id(), "goal_revision", c.GoalRevision,
		"work_origin_id", origin, "parent_operation_id", c.ParentOperationID)
	return seam.GoalExecutionCaptureReply{Selected: true, Snapshot: snap}, nil
}
