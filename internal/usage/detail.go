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
	Class                                          string
}

func (b *book) settled(st attemptState, pos filestore.LinePosition) {
	v := st.view
	a := v.Attribution
	e := makeEntry(v, pos)
	e.ThreadTotal = st.cumulative != nil && v.Coverage == "complete"
	e.path = usagelog.Path(e.Finished)
	e.local = &localFields{Trace: a.TraceID, Command: a.CommandID, Message: a.MessageID, Head: a.HeadID, MessageGeneration: a.MessageGeneration, Source: a.SourceReceiptID, Receipt: v.ReceiptID, Requested: a.RequestedBinding, Selection: a.SelectedRouteModel, AuthSource: a.EffectiveAuthSource, AuthClass: a.AuthEvidenceClass, Revision: a.ConfigRevision, Session: v.ProviderSession, AdmissionSession: a.ProviderSession, Continuation: v.NativeContinuation, Request: v.PolicyDecision, Time: v.TimePolicyDecision, Money: v.MoneyPolicyDecision, Authorization: v.PolicyAuthorization, First: v.FirstEvidenceID, Latest: v.LatestEvidenceID, Last: v.LastObservationID, Count: v.EvidenceCount, Class: v.UsageEvidenceClass}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.attempts, e.ID)
	b.closed[e.ID] = &e
	b.indexEntry(&e)
}
func (f *localFields) apply(v *seam.UsageAttemptView) {
	a := &v.Attribution
	a.TraceID, a.CommandID, a.MessageID, a.HeadID, a.MessageGeneration = f.Trace, f.Command, f.Message, f.Head, f.MessageGeneration
	a.SourceReceiptID, v.ReceiptID, a.RequestedBinding, a.SelectedRouteModel = f.Source, f.Receipt, f.Requested, f.Selection
	a.EffectiveAuthSource, a.AuthEvidenceClass, a.ConfigRevision = f.AuthSource, f.AuthClass, f.Revision
	v.ProviderSession, a.ProviderSession, v.NativeContinuation = f.Session, f.AdmissionSession, f.Continuation
	v.PolicyDecision, v.TimePolicyDecision, v.MoneyPolicyDecision, v.PolicyAuthorization = f.Request, f.Time, f.Money, f.Authorization
	v.FirstEvidenceID, v.LatestEvidenceID, v.LastObservationID, v.EvidenceCount, v.UsageEvidenceClass = f.First, f.Latest, f.Last, f.Count, f.Class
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
func (b *book) read(ctx context.Context, refs []reference) ([]*attemptState, error) {
	files := map[string]*os.File{}
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	out := make([]*attemptState, 0, len(refs))
	var buf []byte
	for _, r := range refs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if r.live != nil {
			st := cloneAttemptState(*r.live)
			out = append(out, &st)
			continue
		}
		e := r.disk
		f := files[e.path]
		if f == nil {
			path, err := b.files.Path(e.path)
			if err != nil {
				return nil, err
			}
			f, err = os.Open(path)
			if err != nil {
				return nil, err
			}
			files[e.path] = f
		}
		pos := e.Position
		if cap(buf) < pos.Length {
			buf = make([]byte, pos.Length)
		}
		buf = buf[:pos.Length]
		if _, err := f.ReadAt(buf, pos.Offset); err != nil {
			return nil, fmt.Errorf("usage %s at %d: %w", e.path, pos.Offset, err)
		}
		var line usagelog.Line
		if err := json.Unmarshal(buf, &line); err != nil {
			return nil, fmt.Errorf("usage %s at %d: %w", e.path, pos.Offset, err)
		}
		if line.Request == nil || line.Attempt != e.ID {
			return nil, fmt.Errorf("usage %s changed at %d", e.path, pos.Offset)
		}
		st := stateFromLine(line)
		if e.local != nil {
			local := cloneUsageData(*e.local)
			local.apply(&st.view)
			st.view.Attribution.Metadata = e.lane.Metadata
		}
		if e.late != nil {
			late := cloneUsageData(*e.late)
			late.apply(&st.view)
		}
		out = append(out, &st)
	}
	return out, nil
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
	delete(b.allowances, id)
	delete(b.labels, id)
	for _, e := range b.closed {
		if e.lane.Binding.AccountID == id {
			b.indexAllowance(e)
		}
	}
}
