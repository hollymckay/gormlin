package goals

import (
	"context"
	"fmt"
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
	created, updated     time.Time
	state                seam.GoalState
	owes                 workDue
	commands             bool
	events               []seam.GoalControlEvent
}

type indexRead struct {
	done chan struct{}
	err  error
}

func (a *attribution) init() {
	a.rows = make(map[seam.OpaqueID]goalRow)
	a.loading = make(map[seam.OpaqueID]*indexRead)
	a.operations = make(map[seam.OpaqueID][]*seam.GoalControlEvent)
	a.items = make(map[seam.OpaqueID][]*seam.GoalControlEvent)
	a.attempt = make(map[seam.OpaqueID]attemptOwner)
	a.origin = make(map[seam.OpaqueID]seam.OpaqueID)
	a.conv = make(map[seam.OpaqueID][]childConversationOwner)
	a.legacyChildren = make(map[seam.OpaqueID]seam.OpaqueID)
	a.valid = make(map[revisionKey]struct{})
}

func (s *Store) indexed() bool { s.attr.mu.Lock(); defer s.attr.mu.Unlock(); return s.attr.built }

// Boot recovery runs this in the background. A conversation never takes
// buildMu: it can claim its own rows ahead of the walk.
func (s *Store) ensureAttributionIndex() error {
	if s.indexed() {
		return nil
	}
	a := &s.attr
	a.buildMu.Lock()
	defer a.buildMu.Unlock()
	if s.indexed() {
		return nil
	}
	started := time.Now()
	if err := s.indexGoals(context.Background(), nil); err != nil {
		return err
	}
	a.mu.Lock()
	a.built = !a.dirty
	n, attempts, origins, convs, ops, items := len(a.rows), len(a.attempt), len(a.origin), len(a.conv), len(a.operations), len(a.items)
	a.mu.Unlock()
	s.logEvent("goal attribution index built", "goals", n, "attempts", attempts, "origins", origins, "child_conversations", convs, "operations", ops, "inbox_items", items, "elapsed_ms", time.Since(started).Milliseconds())
	return nil
}

// The jobs envelope names the original chat. Include its committed
// predecessors when looking up a turn in a successor chat.
func (s *Store) indexConversation(ctx context.Context, conversation seam.OpaqueID) error {
	if s.indexed() {
		return nil
	}
	if conversation == "" {
		return fmt.Errorf("goals: conversation required for control lookup")
	}
	chain := []seam.OpaqueID{conversation}
	if reader, ok := s.resolver.(interface {
		GoalPredecessors(context.Context, seam.OpaqueID) ([]seam.OpaqueID, error)
	}); ok {
		var err error
		chain, err = reader.GoalPredecessors(ctx, conversation)
		if err != nil {
			return err
		}
	}
	return s.indexGoals(ctx, chain)
}

func (s *Store) indexGoals(ctx context.Context, chain []seam.OpaqueID) error {
	files, err := s.jobs()
	if err != nil {
		return err
	}
	a := &s.attr
	a.mu.Lock()
	var before map[seam.OpaqueID]time.Time
	if a.dirty {
		before = make(map[seam.OpaqueID]time.Time, len(a.rows))
		for id, row := range a.rows {
			before[id] = row.updated
		}
		a.dirty = false
	}
	a.mu.Unlock()
	jobs, err := files.ListEnvelopes(KindGoal)
	if err != nil {
		if before != nil {
			a.mu.Lock()
			a.dirty = true
			a.mu.Unlock()
		}
		return err
	}
	if before != nil {
		for _, j := range jobs {
			delete(before, seam.OpaqueID(j.ID))
		}
		a.dropMissing(before)
	}
	for _, j := range jobs {
		if chain != nil && !slices.Contains(chain, seam.OpaqueID(j.Owner.ConversationID)) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.indexOne(ctx, seam.OpaqueID(j.ID)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) indexOne(ctx context.Context, id seam.OpaqueID) error {
	a := &s.attr
	a.mu.Lock()
	if _, ok := a.rows[id]; ok {
		a.mu.Unlock()
		return nil
	}
	if r := a.loading[id]; r != nil {
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.done:
			return r.err
		}
	}
	r := &indexRead{done: make(chan struct{})}
	a.loading[id] = r
	a.mu.Unlock()
	job, err := s.readJob(id)
	if err == nil {
		var g *goal
		if job.State == jobfiles.StateDone || job.State == jobfiles.StateCancelled {
			g, err = s.hist.selected(job, "receipts", "decisions", "memberships", "children", "cancellations", "unallocated", accountingList)
		} else {
			g, err = s.decode(job, true)
		}
		if err == nil {
			s.publishGoal(g, true)
		}
	} else if isMissingGoal(err) {
		err = nil
	}
	a.mu.Lock()
	delete(a.loading, id)
	r.err = err
	close(r.done)
	a.mu.Unlock()
	return err
}

func rowOf(g *goal) goalRow {
	return goalRow{id: g.id(), principal: g.body.PrincipalID, agent: g.body.StandingAgentID, original: g.body.Original, created: g.job.CreatedAt, updated: g.read.UpdatedAt, state: g.body.State}
}

// Publish only after the durable save. If a save beat a boot read it has
// already published the newer row, including ownership of the old records.
func (s *Store) publishGoal(g *goal, initial bool) {
	row := rowOf(g)
	row.events = s.controlEvents(g)
	row.owes = g.pendingWork()
	row.commands = slices.ContainsFunc(g.body.Children, func(c childRecord) bool { return c.Kind == childKindJob })
	a := &s.attr
	a.mu.Lock()
	defer a.mu.Unlock()
	old, exists := a.rows[row.id]
	if exists && initial {
		return
	}
	if !exists {
		for _, m := range g.body.Memberships {
			if _, dup := a.attempt[m.AttemptID]; !dup {
				a.attempt[m.AttemptID] = attemptOwner{row.id, m.GoalRevision, m.WorkRole}
			}
		}
		for _, c := range g.body.Children {
			if _, dup := a.origin[c.WorkOriginID]; !dup {
				a.origin[c.WorkOriginID] = row.id
			}
			if c.Kind == "" && len(c.ConversationIDs) == 0 {
				a.legacyChildren[c.WorkOriginID] = row.id
			}
			for _, conv := range c.ConversationIDs {
				a.conv[conv] = append(a.conv[conv], childConversationOwner{row.id, c.WorkOriginID})
			}
		}
	}
	a.linkEvents(old.events, false)
	a.rows[row.id] = row
	a.linkEvents(row.events, true)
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

func (s *Store) indexRows(owed bool) []goalRow {
	s.attr.mu.Lock()
	var rows []goalRow
	for _, r := range s.attr.rows {
		if !owed || r.owes != 0 {
			rows = append(rows, r)
		}
	}
	s.attr.mu.Unlock()
	sort.Slice(rows, func(i, j int) bool {
		return afterGoalCursor(rows[j].created, string(rows[j].id), rows[i].created, string(rows[i].id))
	})
	return rows
}

// Before the boot pass reaches the working set a direct turn still needs
// the parents that can own new work. Finished parents of a delegated chat
// are located through its admission's source, not a global history walk.
func (s *Store) indexWorking() error {
	if s.indexed() {
		return nil
	}
	jobs, err := s.goalJobs()
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if err := s.indexOne(context.Background(), seam.OpaqueID(job.ID)); err != nil {
			return err
		}
	}
	return nil
}

// Archive and delete notifications carry the kind, not the job ID. Diff
// only envelope keys. Do not discard a row published after the listing.
func (a *attribution) dropMissing(before map[seam.OpaqueID]time.Time) {
	if len(before) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, stamp := range before {
		r, ok := a.rows[id]
		if !ok || r.updated != stamp {
			delete(before, id)
			continue
		}
		a.linkEvents(r.events, false)
		delete(a.rows, id)
	}
	for attempt, o := range a.attempt {
		if _, gone := before[o.goal]; gone {
			delete(a.attempt, attempt)
		}
	}
	for origin, id := range a.origin {
		if _, gone := before[id]; gone {
			delete(a.origin, origin)
			delete(a.legacyChildren, origin)
		}
	}
	for key := range a.valid {
		if _, gone := before[key.goal]; gone {
			delete(a.valid, key)
		}
	}
	for conv, owners := range a.conv {
		owners = slices.DeleteFunc(owners, func(o childConversationOwner) bool { _, gone := before[o.goal]; return gone })
		if len(owners) > 0 {
			a.conv[conv] = owners
		} else {
			delete(a.conv, conv)
		}
	}
}
