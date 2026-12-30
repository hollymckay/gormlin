package goals

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Finished sidecars have immutable offsets. A just-completed working goal
// gets its first directory on demand, through the same per-goal flight.
func (s *Store) positions(ctx context.Context, g *goal) ([]membershipRecord, error) {
	if err := s.indexOne(ctx, g.id()); err != nil {
		return nil, err
	}
	s.attr.mu.Lock()
	row := s.attr.rows[g.id()]
	tail := s.attr.pending[g.id()] // append-only; a flush replaces the slice
	s.attr.mu.Unlock()
	if row.layout == nil || row.layout.committed != g.body.HistoryBytes {
		return nil, fmt.Errorf("goals: goal %s changed while reading its history", g.id())
	}
	g.layout = row.layout
	return tail, nil
}
func (s *Store) selected(ctx context.Context, job jobfiles.Job, lists ...string) (*goal, error) {
	if len(lists) == 0 || job.State != jobfiles.StateDone && job.State != jobfiles.StateCancelled || bytes.Contains(job.Body, []byte(`"specs"`)) {
		if slices.Contains(lists, "memberships") {
			return s.decodeWithStaged(ctx, job)
		}
		return s.hist.selected(ctx, job, lists...)
	}
	g, err := decodeGoal(job)
	if err != nil {
		return nil, err
	}
	staged, err := s.positions(ctx, g)
	if err != nil {
		return nil, err
	}
	if err = s.hist.projectHistory(ctx, g, lists); err != nil {
		return nil, err
	}
	if slices.Contains(lists, "memberships") {
		g.overlay(staged)
	}
	return g, nil
}
func (s *Store) current(ctx context.Context, job jobfiles.Job) (*goal, error) {
	if bytes.Contains(job.Body, []byte(`"specs"`)) {
		return s.decode(ctx, job, false)
	}
	g, err := decodeGoal(job)
	if err != nil {
		return nil, err
	}
	if _, err = s.positions(ctx, g); err != nil {
		return nil, err
	}
	d, err := s.hist.openDirectory(g)
	if err != nil {
		return nil, err
	}
	defer d.close()
	g.disk = d
	read := func(name string, i int) error {
		if i < 0 {
			return nil
		}
		return d.apply(g, name, i, d.rows[name][i])
	}
	if err = read("receipts", d.creator); err != nil {
		return nil, err
	}
	if err = read("progress", len(d.rows["progress"])-1); err != nil {
		return nil, err
	}
	for _, i := range d.budgets {
		if err = read("budgets", i); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// Writers need the append position, not the requests of every historical
// snapshot. They see the receipt/revision/state headers only. A caller returning
// an existing snapshot reads that one record via snapshotAt.
func (s *Store) loadForUpdate(id seam.OpaqueID) (*goal, error) {
	job, err := s.readJob(id)
	if err != nil {
		return nil, err
	}
	var g *goal
	if (job.State == jobfiles.StateDone || job.State == jobfiles.StateCancelled) && !bytes.Contains(job.Body, []byte(`"specs"`)) {
		g, err = decodeGoal(job)
		if err != nil {
			return nil, err
		}
		staged, err := s.positions(context.Background(), g)
		if err != nil {
			return nil, err
		}
		if !g.layout.repair {
			lists := make([]string, 0, len(histLists))
			for _, l := range histLists {
				lists = append(lists, l.name)
			}
			if err = s.hist.projectHistory(context.Background(), g, lists); err != nil {
				return nil, err
			}
			g.hist = &cachedHistory{id: job.ID}
			g.hist.install(g.body.goalHistory.share(), g.layout.size, g.layout.committed, false)
			g.overlay(staged)
			return g, nil
		}
	}
	return s.decodeWithStaged(context.Background(), job)
}
func (s *Store) snapshotAt(g *goal, i int) (seam.GoalAccountingSnapshot, error) {
	if g.layout == nil {
		return g.body.Accounting[i], nil
	}
	d, err := s.hist.openDirectory(g)
	if err != nil {
		return seam.GoalAccountingSnapshot{}, err
	}
	defer d.close()
	var one goal
	if err = d.apply(&one, accountingList, i, d.rows[accountingList][i]); err != nil {
		return seam.GoalAccountingSnapshot{}, err
	}
	return one.body.Accounting[0], nil
}

type appendedPosition struct {
	name  string
	index int
	pos   historyPosition
}

// Copy only changed position lists. An open page still owns the old ones.
func (g *goal) advanceLayout(p historyPlan) error {
	old := g.layout
	if old == nil || old.identity == nil {
		g.layout = nil
		return nil
	}
	if len(p.positions) == 0 && old.committed == g.body.HistoryBytes {
		return nil
	}
	d := newLayout(g.body.HistoryBytes)
	d.identity = old.identity
	d.size = old.size + int64(len(p.lines))
	for k, rows := range old.rows {
		d.rows[k] = rows
	}
	d.completions = old.completions
	var previous string
	for _, a := range p.positions {
		if previous != a.name {
			d.rows[a.name] = slices.Clone(d.rows[a.name])
			previous = a.name
		}
		a.pos.start += old.size
		if err := d.put(a.name, a.index, a.pos); err != nil {
			return err
		}
		if a.name == accountingList {
			r := g.body.Accounting[a.index]
			state := r.State
			if state == "settled" && !membershipsCovered(g.body.Memberships, r.GoalRevision, r.Accounting.Attempts) {
				state = ""
			}
			d.completions = append(slices.Clip(d.completions), completionKey{r.CompletionReceiptID, r.GoalRevision, state, len(g.body.Memberships)})
		}
	}
	d.finish(g)
	g.layout = d
	return nil
}
