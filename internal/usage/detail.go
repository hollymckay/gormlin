package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

// Process-only facts are deliberately absent from usage/<month>.jsonl. In
// particular a live decision can carry an authorization; never persist it in
// either the ledger or its sums. No usage counters or raw reports here.
type localFields struct {
	Trace, Command, Message, Head, Source, Receipt seam.OpaqueID
	MessageGeneration                              int
	Requested                                      seam.BindingCoordinate
	Selection                                      *seam.RouteModelCoordinate
	AuthSource                                     *string
	AuthClass                                      string
	Revision                                       seam.ConfigRevision
	Session, AdmissionSession                      *seam.ProviderSession
	Continuation                                   *seam.ContinuationDecision
	Request                                        *seam.RequestPolicyDecision
	Time                                           *seam.TimePolicyDecision
	Money                                          *seam.MoneyPolicyDecision
	Authorization                                  *seam.PolicyAdmissionAuthorization
	First, Latest, Last                            seam.OpaqueID
	Count                                          int
	Class, ProviderRequestID                       string
}

func (b *book) settled(st attemptState, pos filestore.LinePosition) {
	v := st.view
	a := v.Attribution
	e := makeEntry(v, pos)
	e.Budget = deltaFor(v)
	e.Budget.Money = priceInputs(v)
	e.ThreadTotal = st.cumulative != nil && v.Coverage == "complete"
	e.path = usagelog.Path(e.Finished)
	e.local = &localFields{ProviderRequestID: v.ProviderRequestID, Trace: a.TraceID, Command: a.CommandID, Message: a.MessageID, Head: a.HeadID, MessageGeneration: a.MessageGeneration, Source: a.SourceReceiptID, Receipt: v.ReceiptID, Requested: a.RequestedBinding, Selection: a.SelectedRouteModel, AuthSource: a.EffectiveAuthSource, AuthClass: a.AuthEvidenceClass, Revision: a.ConfigRevision, Session: v.ProviderSession, AdmissionSession: a.ProviderSession, Continuation: v.NativeContinuation, Request: v.PolicyDecision, Time: v.TimePolicyDecision, Money: v.MoneyPolicyDecision, Authorization: v.PolicyAuthorization, First: v.FirstEvidenceID, Latest: v.LatestEvidenceID, Last: v.LastObservationID, Count: v.EvidenceCount, Class: v.UsageEvidenceClass}
	b.mu.Lock()
	defer b.mu.Unlock()
	if held := b.attempts[e.ID]; held != nil && held.view.FinishedAt != nil && held.view.LatestEvidenceID != v.LatestEvidenceID {
		// A late observation may arrive while the log is waiting to retry.
		st = *held
		e.late = lateFieldsFor(st.view)
		e.HasInput = completedInputObservation(st.view.LastObservation)
		e.AllowanceAt = nil
		if o := st.view.LastObservation; o != nil && o.Allowance != nil {
			at := o.ObservedAt
			e.AllowanceAt = &at
		}
	}
	delete(b.attempts, e.ID)
	b.rollDay()
	b.remember(&e, &st)
	b.closed[e.ID] = &e
	b.indexEntry(&e)
	if b.allowances[e.lane.Binding.AccountID] == &e {
		b.readings[&e] = st.view.LastObservation.Allowance
	}
}
func (f *localFields) apply(v *seam.UsageAttemptView) {
	a := &v.Attribution
	a.TraceID, a.CommandID, a.MessageID, a.HeadID, a.MessageGeneration = f.Trace, f.Command, f.Message, f.Head, f.MessageGeneration
	a.SourceReceiptID, v.ReceiptID, a.RequestedBinding, a.SelectedRouteModel = f.Source, f.Receipt, f.Requested, f.Selection
	a.EffectiveAuthSource, a.AuthEvidenceClass, a.ConfigRevision = f.AuthSource, f.AuthClass, f.Revision
	v.ProviderSession, a.ProviderSession, v.NativeContinuation = f.Session, f.AdmissionSession, f.Continuation
	v.PolicyDecision, v.TimePolicyDecision, v.MoneyPolicyDecision, v.PolicyAuthorization = f.Request, f.Time, f.Money, f.Authorization
	v.FirstEvidenceID, v.LatestEvidenceID, v.LastObservationID, v.EvidenceCount, v.UsageEvidenceClass = f.First, f.Latest, f.Last, f.Count, f.Class
	v.ProviderRequestID = f.ProviderRequestID
	v.RecordedCost = nil // as before, recorded cost is used only after restart
}

func (b *book) indexEntry(e *entry) {
	if e.local == nil {
		b.indexOperation(e.Operation, e.ID)
	}
	a := e.attribution()
	b.indexLimits(e, a)
	b.indexRoute(&seam.UsageAttemptView{Attribution: a, DispatchedAt: e.Dispatch, FinishedAt: &e.Finished, Outcome: e.lane.Outcome})
	b.indexAllowance(e)
}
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
	disk *entry
	live *attemptState
}

func (b *book) ref(id seam.OpaqueID) reference { return reference{b.closed[id], b.attempts[id]} }
func (r reference) attribution() seam.UsageAttribution {
	if r.live != nil {
		return r.live.view.Attribution
	}
	return r.disk.attribution()
}
func (b *book) selectRefs(disk func(*entry) bool, live func(*attemptState) bool) []reference {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var refs []reference
	for _, e := range b.closed {
		if disk(e) {
			refs = append(refs, reference{disk: e})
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
			return a.disk.newer(c.disk)
		}
		x, y := a.attribution(), c.attribution()
		return newestAdmission(x.AdmittedAt, x.AttemptID, y.AdmittedAt, y.AttemptID)
	})
}
func (b *book) lookup(id seam.OpaqueID) (attemptState, bool, error) {
	b.mu.RLock()
	r := b.ref(id)
	b.mu.RUnlock()
	if r.live == nil && r.disk == nil {
		return attemptState{}, false, nil
	}
	rows, err := b.read(context.Background(), []reference{r})
	if err != nil {
		return attemptState{}, false, err
	}
	return *rows[0], true, nil
}

// Singular lookups and exhaustive exports must surface missing evidence.
func (b *book) read(ctx context.Context, refs []reference) ([]*attemptState, error) {
	rows, gaps, err := b.readBatch(ctx, refs)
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
	b.mu.Lock()
	b.rollDay()
	b.mu.Unlock()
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
		if live == nil {
			b.mu.RLock()
			live = b.today.rows[e]
			b.mu.RUnlock()
		}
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
		b.mu.Lock()
		if b.closed[e.ID] == e && b.today.contains(e.Admitted) {
			b.today.rows[e] = &st
		}
		b.mu.Unlock()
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
	if line.Kind != usagelog.KindRequest || line.Request == nil || line.Attempt != e.ID || line.Finished == nil || !line.Finished.Equal(e.Finished) {
		return attemptState{}, fmt.Errorf("request changed")
	}
	st := stateFromLine(line)
	if e.local != nil {
		e.local.apply(&st.view)
		st.view.Attribution.Metadata = e.lane.Metadata
	}
	if e.late != nil {
		e.late.apply(&st.view)
	}
	return st, nil
}

type lateFields struct {
	First, Latest, Last             seam.OpaqueID
	Count                           int
	Source, Class, Coverage, Reason string
	At                              *time.Time
	Observation                     *seam.UsageObservation
}

func lateFieldsFor(v seam.UsageAttemptView) *lateFields {
	return &lateFields{v.FirstEvidenceID, v.LatestEvidenceID, v.LastObservationID, v.EvidenceCount, v.LastSource, v.UsageEvidenceClass, v.Coverage, v.Reason, v.LastObservedAt, v.LastObservation}
}
func (f *lateFields) apply(v *seam.UsageAttemptView) {
	v.FirstEvidenceID, v.LatestEvidenceID, v.LastObservationID, v.EvidenceCount = f.First, f.Latest, f.Last, f.Count
	v.LastSource, v.UsageEvidenceClass, v.Coverage, v.Reason, v.LastObservedAt, v.LastObservation = f.Source, f.Class, f.Coverage, f.Reason, f.At, f.Observation
}
func (b *book) refreshAllowance(id seam.OpaqueID) {
	delete(b.readings, b.allowances[id])
	delete(b.allowances, id)
	delete(b.labels, id)
	for _, e := range b.closed {
		if e.lane.Binding.AccountID == id {
			b.indexAllowance(e)
		}
	}
}
