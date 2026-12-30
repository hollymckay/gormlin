package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

func (b *book) indexAllowance(e *entry) {
	a := e.attribution()
	if !strings.Contains(a.Metadata.IntendedClass, "subscription") {
		return
	}
	id := a.SelectedBinding.AccountID
	if old := b.labels[id]; old == nil || e.newer(old) {
		b.labels[id] = e
	}
	if at := e.AllowanceAt; at != nil {
		if old := b.allowances[id]; old == nil || at.After(*old.AllowanceAt) || at.Equal(*old.AllowanceAt) && e.newer(old) {
			delete(b.readings, old)
			b.allowances[id] = e
		}
	}
}
func (e *entry) newer(other *entry) bool {
	return newestAdmission(e.Admitted, e.ID, other.Admitted, other.ID)
}

// Pin just the matching addresses and live pointers under the lock. Writers
// replace these pointers and only append to disk; decoding needs no lock.
type reference struct {
	disk      *entry
	live      *attemptState
	want      seam.OpaqueID
	operation bool
}

func (r reference) attribution() seam.UsageAttribution {
	if r.live != nil {
		return r.live.view.Attribution
	}
	return r.disk.attribution()
}
func (b *book) selectRefs(disk func(segment, location) bool, live func(*attemptState) bool) []reference {
	b.rollDay()
	b.mu.RLock()
	defer b.mu.RUnlock()
	var refs []reference
	for k, rows := range b.history {
		for _, r := range rows {
			if disk(k, r) {
				e := k.entry(r)
				refs = append(refs, reference{disk: &e})
			}
		}
	}
	for _, st := range b.attempts {
		if live(st) {
			refs = append(refs, reference{live: st})
		}
	}
	return refs
}
func orderRefs(refs []reference) {
	sort.Slice(refs, func(i, j int) bool {
		a, c := refs[i], refs[j]
		if a.live == nil && c.live == nil {
			if !a.disk.Admitted.Equal(c.disk.Admitted) {
				return a.disk.Admitted.After(c.disk.Admitted)
			}
			if a.disk.path != c.disk.path {
				return a.disk.path > c.disk.path
			}
			return a.disk.Position.Offset > c.disk.Position.Offset
		}
		if a.live == nil {
			return a.disk.Admitted.After(c.live.view.Attribution.AdmittedAt)
		}
		if c.live == nil {
			return !a.live.view.Attribution.AdmittedAt.Before(c.disk.Admitted)
		}
		x, y := a.attribution(), c.attribution()
		return newestAdmission(x.AdmittedAt, x.AttemptID, y.AdmittedAt, y.AttemptID)
	})
}
func (b *book) lookup(id seam.OpaqueID) (attemptState, bool, error) {
	refs := b.find([]seam.OpaqueID{id}, false)
	rows, err := b.read(context.Background(), refs)
	if err != nil || len(rows) == 0 {
		return attemptState{}, false, err
	}
	return *rows[0], true, nil
}

// Singular lookups and exhaustive exports must surface missing evidence.
func (b *book) read(ctx context.Context, refs []reference) ([]*attemptState, error) {
	rows, gaps, err := b.readBatch(ctx, refs)
	// Attempt IDs are unique. An exact hit rules out any unreadable
	// candidates with the same hash. Without a hit, the lookup is uncertain.
	if len(rows) == 1 && len(refs) > 0 && refs[0].want != "" && !refs[0].operation {
		return rows, err
	}
	if err == nil && len(gaps) != 0 {
		err = gaps[0]
	}
	return rows, err
}

type readGap struct {
	entry *entry
	cause error
}

func (g readGap) Error() string                       { return g.cause.Error() }
func (g readGap) Unwrap() error                       { return g.cause }
func (g readGap) UnavailableAttemptID() seam.OpaqueID { return g.entry.ID }

// A damaged row does not cancel other rows. Caller cancellation still cancels
// the whole snapshot. Only the current local admission day is retained.
func (b *book) readBatch(ctx context.Context, refs []reference) ([]*attemptState, []readGap, error) {
	rows, gaps, err := b.frozenRows(ctx, refs)
	for i, st := range rows {
		copy := cloneAttemptState(*st)
		rows[i] = &copy
	}
	return rows, gaps, err
}
func (b *book) frozenRows(ctx context.Context, refs []reference) ([]*attemptState, []readGap, error) {
	files := map[string]*os.File{}
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	failed := map[string]error{}
	var buf []byte
	var gaps []readGap
	out := make([]*attemptState, 0, len(refs))
	for _, r := range refs {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		e, live := r.disk, r.live
		if live != nil {
			out = append(out, live)
			continue
		}
		f, err := files[e.path], failed[e.path]
		if f == nil && err == nil {
			var path string
			path, err = b.files.Path(e.path)
			if err == nil {
				f, err = os.Open(path)
			}
			if err != nil {
				failed[e.path] = err
			} else {
				files[e.path] = f
			}
		}
		var st attemptState
		if err == nil {
			if cap(buf) < e.Position.Length {
				buf = make([]byte, e.Position.Length)
			}
			st, err = e.decode(f, buf[:e.Position.Length])
		}
		if err != nil {
			cause := fmt.Errorf("usage attempt %s at %s:%d: %w", e.ID, e.path, e.Position.Offset, err)
			gaps = append(gaps, readGap{e, cause})
			b.log.Error("usage: request unavailable", "attempt_id", e.ID, "conversation_id", e.Conversation, "account_id", e.lane.Binding.AccountID, "cause", cause)
			continue
		}
		if r.want != "" {
			a := st.view.Attribution
			actual := a.AttemptID
			if r.operation {
				actual = a.OperationID
			}
			if actual != r.want {
				continue
			}
		}
		out = append(out, &st)
	}
	return out, gaps, ctx.Err()
}
func (e *entry) decode(f *os.File, buf []byte) (attemptState, error) {
	if _, err := f.ReadAt(buf, e.Position.Offset); err != nil {
		return attemptState{}, err
	}
	var line usagelog.Line
	if err := json.Unmarshal(buf, &line); err != nil {
		return attemptState{}, err
	}
	if line.Kind != usagelog.KindRequest || line.Request == nil || (e.ID != "" && line.Attempt != e.ID || e.ID == "" && (idHash(line.Attempt) != e.row.attempt || idHash(line.Operation) != e.row.operation)) || line.Finished == nil || !line.Finished.Equal(e.Finished) {
		return attemptState{}, fmt.Errorf("request changed")
	}
	st := stateFromLine(line)
	st.path = e.path
	st.offset = e.Position.Offset
	st.length = e.Position.Length
	return st, nil
}
func sortStates(rows []*attemptState) {
	sort.Slice(rows, func(i, j int) bool {
		a, c := &rows[i].view.Attribution, &rows[j].view.Attribution
		return newestAdmission(a.AdmittedAt, a.AttemptID, c.AdmittedAt, c.AttemptID)
	})
}
func splitRefs(refs []reference) (live, old []reference) {
	for _, r := range refs {
		if r.live != nil {
			live = append(live, r)
		} else {
			old = append(old, r)
		}
	}
	return
}
func (b *book) referenceID(ctx context.Context, r reference) seam.OpaqueID {
	if r.live != nil {
		return r.live.view.Attribution.AttemptID
	}
	if r.disk.ID != "" {
		return r.disk.ID
	}
	rows, _, _ := b.frozenRows(ctx, []reference{r})
	if len(rows) == 0 {
		return ""
	}
	return rows[0].view.Attribution.AttemptID
}
