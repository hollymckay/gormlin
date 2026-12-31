package goals

import (
	"bytes"
	"context"
	"slices"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The one cross-goal table. A row contains no job, spec, receipt, decision
// or history. Event pointers refer only to the small host-control projection.
type goalRow struct {
	id, principal, agent seam.OpaqueID
	original             seam.ConversationCoordinate
	created              time.Time
	state                seam.GoalState
	owes                 workDue
	commands             bool
	events               []seam.GoalControlEvent
	layout               *historyLayout
	needsLayout          bool
}

type indexRead struct {
	done  chan struct{}
	stale bool
	err   error
}

func (a *attribution) init() {
	a.rows = make(map[seam.OpaqueID]goalRow)
	a.pending = make(map[seam.OpaqueID][]membershipRecord)
	a.loading = make(map[seam.OpaqueID]*indexRead)
	a.operations = make(map[seam.OpaqueID][]*seam.GoalControlEvent)
	a.items = make(map[seam.OpaqueID][]*seam.GoalControlEvent)
	a.attempt = make(map[seam.OpaqueID]attemptOwner)
	a.origin = make(map[seam.OpaqueID]originOwner)
	a.conv = make(map[seam.OpaqueID][]childConversationOwner)
	a.legacyChildren = make(map[seam.OpaqueID]seam.OpaqueID)
	a.valid = make(map[revisionKey]struct{})
}

func (r *indexRead) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.done:
		return r.err
	}
}
func (s *Store) indexOne(ctx context.Context, id seam.OpaqueID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a := &s.attr
	a.mu.Lock()
	if row, ok := a.rows[id]; ok && !row.needsLayout {
		a.mu.Unlock()
		return nil
	}
	if r := a.loading[id]; r != nil {
		a.mu.Unlock()
		return r.wait(ctx)
	}
	r := &indexRead{done: make(chan struct{})}
	a.loading[id] = r
	a.mu.Unlock()
	job, err := s.readJob(id)
	if err == nil {
		var g *goal
		if job.State == jobfiles.StateDone || job.State == jobfiles.StateCancelled {
			g, err = s.hist.selected(ctx, job, "receipts", "budgets", "decisions", "memberships", "children", "cancellations", "unallocated", accountingList)
		} else {
			g, err = s.decode(ctx, job, true)
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			s.publishGoal(g, true)
		}
	} else if isMissingGoal(err) {
		err = nil
	}
	a.mu.Lock()
	delete(a.loading, id)
	if r.stale {
		err = nil
	}
	r.err = err
	close(r.done)
	a.mu.Unlock()
	return err
}

func rowOf(g *goal) goalRow {
	return goalRow{id: g.id(), principal: g.body.PrincipalID, agent: g.body.StandingAgentID, original: g.body.Original, created: g.job.CreatedAt, state: g.body.State}
}

// Publish only after the durable save. If a save beat a boot read it has
// already published the newer row, including ownership of the old records.
func (s *Store) publishGoal(g *goal, initial bool) int {
	row := rowOf(g)
	row.layout = g.layout
	row.needsLayout = goalEnded(g) && g.layout == nil && !bytes.Contains(g.read.Body, []byte(`"specs"`))
	row.events = s.controlEvents(g)
	row.owes = g.pendingWork()
	row.commands = slices.ContainsFunc(g.body.Children, func(c childRecord) bool { return c.Kind == childKindJob })
	a := &s.attr
	a.mu.Lock()
	defer a.mu.Unlock()
	old, exists := a.rows[row.id]
	if flight := a.loading[row.id]; !initial && flight != nil {
		flight.stale = true
	}
	if initial && (exists && (!old.needsLayout || row.layout == nil) || a.loading[row.id].stale) {
		return 0
	}
	for _, c := range g.body.Children {
		if _, dup := a.origin[c.WorkOriginID]; !dup {
			a.origin[c.WorkOriginID] = originOwner{row.id, c.Kind == childKindJob}
		}
		if !exists {
			if c.Kind == "" && len(c.ConversationIDs) == 0 {
				a.legacyChildren[c.WorkOriginID] = row.id
			}
			for _, conv := range c.ConversationIDs {
				a.conv[conv] = append(a.conv[conv], childConversationOwner{row.id, c.WorkOriginID})
			}
		}
	}
	a.linkEvents(old.events, false)
	a.linkEvents(row.events, true)
	// A request can be staged while its goal is being saved. Only the rows
	// this body holds leave the tail; a later one stays for the next save.
	staged := a.pending[row.id]
	var rest []membershipRecord
	if len(staged) != 0 {
		have := membershipSet(g.body.Memberships, ^uint64(0))
		for _, m := range staged {
			if !have[m.membership()] {
				rest = append(rest, m)
			}
		}
	}
	linked := g.body.Memberships
	if exists {
		linked = staged
	}
	a.publishLocked(row.id, row, rest, linked)
	return len(staged) - len(rest)
}

func (a *attribution) linkEvents(events []seam.GoalControlEvent, add bool) {
	for i := range events {
		e := &events[i]
		link := func(index map[seam.OpaqueID][]*seam.GoalControlEvent, key seam.OpaqueID) {
			if add {
				index[key] = append(index[key], e)
				return
			}
			remaining := slices.DeleteFunc(index[key], func(old *seam.GoalControlEvent) bool { return old == e })
			if len(remaining) == 0 {
				delete(index, key)
			} else {
				index[key] = remaining
			}
		}
		if e.Admission != nil {
			link(a.operations, e.Admission.OperationID)
		}
		for _, id := range e.InboxItemIDs {
			link(a.items, id)
		}
	}
}

func (s *Store) stagedAccounting() []goalRow {
	s.attr.mu.Lock()
	var rows []goalRow
	for id := range s.attr.pending {
		if r := s.attr.rows[id]; r.owes&oweAccounting != 0 {
			rows = append(rows, r)
		}
	}
	s.attr.mu.Unlock()
	sort.Slice(rows, func(i, j int) bool {
		return afterGoalCursor(rows[j].created, string(rows[j].id), rows[i].created, string(rows[i].id))
	})
	return rows
}

// Finished parents are located by exact reverse links.
func (s *Store) indexWorking(ctx context.Context) error {
	jobs, err := s.goalJobs()
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if err := s.indexOne(ctx, seam.OpaqueID(job.ID)); err != nil {
			return err
		}
	}
	return nil
}

// Invalidate the row and its reverse links together, even on a restore
// with the same ID and modification time. The caller holds a.mu.
func (a *attribution) dropChanged(id seam.OpaqueID, staged []membershipRecord) {
	gone := func(key seam.OpaqueID) bool { return id == "" || key == id }
	if id == "" {
		// A store-wide invalidation can release all disk links at once.
		clear(a.rows)
		clear(a.operations)
		clear(a.items)
		clear(a.attempt)
		for key, tail := range a.pending {
			a.publishLocked(key, goalRow{}, tail, tail)
		}
	} else {
		a.linkEvents(a.rows[id].events, false)
		a.publishLocked(id, goalRow{}, staged, staged)
	}
	for origin, owner := range a.origin {
		if gone(owner.goal) {
			delete(a.origin, origin)
			delete(a.legacyChildren, origin)
		}
	}
	for key := range a.valid {
		if gone(key.goal) {
			delete(a.valid, key)
		}
	}
	for conv, owners := range a.conv {
		owners = slices.DeleteFunc(owners, func(o childConversationOwner) bool { return gone(o.goal) })
		if len(owners) > 0 {
			a.conv[conv] = owners
		} else {
			delete(a.conv, conv)
		}
	}
}

func (s *Store) childOwner(ctx context.Context, origin seam.OpaqueID) (seam.OpaqueID, error) {
	if id, ok := s.originOwnerOf(origin); ok {
		return id, nil
	}
	if err := s.indexWorking(ctx); err != nil {
		return "", err
	}
	if id, ok := s.originOwnerOf(origin); ok {
		return id, nil
	}
	if err := s.indexLinks(ctx, "origin", origin); err != nil {
		return "", err
	}
	id, _ := s.originOwnerOf(origin)
	return id, nil
}
