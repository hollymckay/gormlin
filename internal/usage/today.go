package usage

import (
	"context"
	"slices"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

type dayRequests struct {
	start, end time.Time
	rows       map[seam.OpaqueID]filestore.LinePosition
}

func localDay() dayRequests {
	y, m, d := time.Now().Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	return dayRequests{start.UTC(), start.AddDate(0, 0, 1).UTC(), make(map[seam.OpaqueID]filestore.LinePosition)}
}
func (d dayRequests) contains(t time.Time) bool { return !t.Before(d.start) && t.Before(d.end) }

// Close the previous local admission day as a unit. Rebuild the two live
// maps rather than retaining their peak allocation after removing the rows.
func (b *book) rollDay() {
	b.mu.RLock()
	current := b.today.contains(time.Now())
	b.mu.RUnlock()
	if current {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.today.contains(time.Now()) {
		return
	}
	rows := b.attempts
	old := b.today.rows
	b.today = localDay()
	b.attempts = map[seam.OpaqueID]*attemptState{}
	b.byOperation = map[seam.OpaqueID][]seam.OpaqueID{}
	for id, st := range rows {
		if pos, ok := old[id]; ok {
			b.publish(st, st.path, pos)
			continue
		}
		b.attempts[id] = st
		b.indexOperation(st.view.Attribution.OperationID, id)
	}
	b.compact()
}
func (b *book) settled(st attemptState, pos filestore.LinePosition) {
	b.rollDay()
	b.mu.Lock()
	defer b.mu.Unlock()
	a := st.view.Attribution
	if held := b.attempts[a.AttemptID]; held != nil && held.view.FinishedAt != nil {
		if held.late {
			return
		}
		st = *held
	}
	b.remove(a)
	b.publish(&st, usagelog.Path(*st.view.FinishedAt), pos)
	if !b.today.contains(a.AdmittedAt) {
		b.compact()
	}
}
func (b *book) remove(a seam.UsageAttribution) {
	delete(b.attempts, a.AttemptID)
	ids := b.byOperation[a.OperationID]
	for i, id := range ids {
		if id == a.AttemptID {
			ids = append(ids[:i], ids[i+1:]...)
			break
		}
	}
	if len(ids) == 0 {
		delete(b.byOperation, a.OperationID)
	} else {
		b.byOperation[a.OperationID] = ids
	}
}
func (b *book) publish(st *attemptState, path string, pos filestore.LinePosition) {
	v := st.view
	a := v.Attribution
	if b.today.contains(a.AdmittedAt) {
		st.path = path
		st.offset = pos.Offset
		b.today.rows[a.AttemptID] = pos
		b.attempts[a.AttemptID] = st
		b.indexOperation(a.OperationID, a.AttemptID)
		b.indexRoute(&v)
		return
	}
	e := makeEntry(v, pos)
	e.path = path
	e.ThreadTotal = st.cumulative != nil && v.Coverage == "complete"
	b.archive(e)
	b.indexLimits(&e, a)
	b.indexRoute(&v)
	b.indexAllowance(&e)
}

// Late native evidence has no ledger representation. Move only the affected
// request back into the live set; never count both it and the original row.
func (b *book) replaceHistorical(st attemptState) {
	a := st.view.Attribution
	for k, rs := range b.history {
		if k.path != st.path || k.conversation != a.ConversationID {
			continue
		}
		for i, r := range rs {
			if k.base+int64(r.offset) == st.offset {
				b.history[k] = append(rs[:i], rs[i+1:]...)
				key := rateKey{a.SelectedBinding.AccountID, a.SelectedBinding.RouteInstanceID, requestModel(a)}
				b.samples[key] = slices.DeleteFunc(b.samples[key], func(s sample) bool { return s.id == a.AttemptID })
				account := a.SelectedBinding.AccountID
				if winner := b.allowances[account]; winner != nil && winner.ID == a.AttemptID {
					delete(b.readings, winner)
					delete(b.allowances, account)
					b.restoreAllowance(account)
				}
				return
			}
		}
	}
}

// Only replacing the winning historical observation can expose an older
// one. Re-fold just that account's allowance lines before publishing the
// replacement. The caller holds the book lock, so no reader sees a gap.
func (b *book) restoreAllowance(account seam.OpaqueID) {
	const batch = 128
	refs := make([]reference, 0, batch)
	fold := func() {
		rows, _, _ := b.frozenRows(context.Background(), refs)
		for _, st := range rows {
			e := makeEntry(st.view, filestore.LinePosition{Offset: st.offset, Length: st.length})
			e.path = st.path
			b.indexAllowance(&e)
		}
		refs = refs[:0]
	}
	for k, rs := range b.history {
		if k.lane.Binding.AccountID != account {
			continue
		}
		for _, r := range rs {
			if r.size&allowanceBit == 0 {
				continue
			}
			e := k.entry(r)
			refs = append(refs, reference{disk: &e})
			if len(refs) == batch {
				fold()
			}
		}
	}
	fold()
}
