package usage

import (
	"hash/maphash"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

// A lane groups the fields needed to choose a page, apply a limit or order
// context readings. Inventory observations and provider evidence stay on disk.
type lane struct {
	Binding                                     seam.BindingCoordinate
	Metadata                                    seam.UsageBindingMetadata
	Model                                       *seam.RouteModelCoordinate
	Credential                                  seam.CredentialReferenceID
	CredentialGeneration                        int64
	Purpose, Session, Outcome, CredentialSource string
	Destination                                 seam.ObservedDestination
}

type entry struct {
	ID, Operation, Conversation   seam.OpaqueID
	Generation, Ordinal           int
	Admitted, Finished            time.Time
	Dispatch                      *time.Time
	Effect, HasInput, ThreadTotal bool
	Position                      filestore.LinePosition
	AllowanceAt                   *time.Time
	Rate                          float64
	lane                          *lane
	path                          string
	row                           location
}

func makeEntry(v seam.UsageAttemptView, pos filestore.LinePosition) entry {
	a := &v.Attribution
	l := &lane{Binding: a.SelectedBinding, Metadata: a.Metadata, CredentialSource: a.CredentialSource, Credential: a.CredentialReferenceID, CredentialGeneration: a.CredentialGeneration, Purpose: a.Purpose, Outcome: v.Outcome, Destination: v.ObservedDestination}
	if m := a.SelectedRouteModel; m != nil {
		l.Model = &seam.RouteModelCoordinate{RouteModelIntent: seam.RouteModelIntent{RouteGeneration: m.RouteGeneration, ObservationID: m.ObservationID, AccountID: m.AccountID, VendorModelID: m.VendorModelID, ExecutionMode: m.ExecutionMode, RouteTypeID: m.RouteTypeID, RouteInstanceID: m.RouteInstanceID, BillingLaneID: m.BillingLaneID, ExplicitUnverified: m.ExplicitUnverified}}
	}
	if v.ProviderSession != nil {
		l.Session = v.ProviderSession.ProviderSessionID
	}
	e := entry{ID: a.AttemptID, Operation: a.OperationID, Conversation: a.ConversationID, Generation: a.Generation, Ordinal: a.DispatchOrdinal, Admitted: a.AdmittedAt, Finished: *v.FinishedAt, Dispatch: v.DispatchedAt, Effect: v.EffectAt != nil, HasInput: completedInputObservation(v.LastObservation), Position: pos, lane: l}
	if o := v.LastObservation; o != nil && o.Allowance != nil {
		at := o.ObservedAt
		e.AllowanceAt = &at
	}
	if v.Outcome == "completed" && v.DispatchedAt != nil && v.Counters.InputTokens != nil && *v.Counters.InputTokens >= rateMinInputTokens {
		e.Rate = v.FinishedAt.Sub(*v.DispatchedAt).Seconds() / float64(*v.Counters.InputTokens)
	}
	return e
}

func (e *entry) attribution() seam.UsageAttribution {
	l := e.lane
	return seam.UsageAttribution{AttemptID: e.ID, OperationID: e.Operation, ConversationID: e.Conversation, Generation: e.Generation, DispatchOrdinal: e.Ordinal, AdmittedAt: e.Admitted, SelectedBinding: l.Binding, Metadata: l.Metadata, SelectedRouteModel: l.Model, CredentialReferenceID: l.Credential, CredentialGeneration: l.CredentialGeneration, Purpose: l.Purpose}
}

// A segment shares the coordinates of one conversation on one accounting
// lane. File offsets are relative to a 4 GiB extent, not a file size limit.
// 40 bytes, no pointers. The high length bits are free (MaxLineBytes=16 MiB).
// Both hashes are filters only: lookup checks the ID in the addressed line.
type location struct {
	admitted, finished, dispatch     int64
	offset, size, attempt, operation uint32
}

const (
	effectBit uint32 = 1 << (31 - iota)
	dispatchBit
	inputBit
	threadBit
	emptyOperationBit
	allowanceBit
	lengthMask = 1<<25 - 1
)

type segment struct {
	path         string
	base         int64
	conversation seam.OpaqueID
	lane         *lane
}

var seed = maphash.MakeSeed()

func idHash(id seam.OpaqueID) uint32 { return uint32(maphash.String(seed, string(id))) }
func (k segment) entry(r location) entry {
	e := entry{Conversation: k.conversation, Admitted: time.Unix(0, r.admitted).UTC(), Finished: time.Unix(0, r.finished).UTC(), Effect: r.size&effectBit != 0, HasInput: r.size&inputBit != 0, ThreadTotal: r.size&threadBit != 0, Position: filestore.LinePosition{Offset: k.base + int64(r.offset), Length: int(r.size & lengthMask)}, lane: k.lane, path: k.path, row: r}
	if r.size&dispatchBit != 0 {
		d := time.Unix(0, r.dispatch).UTC()
		e.Dispatch = &d
	}
	return e
}
func (b *book) archive(e entry) {

	l := *e.lane
	// Inventory evidence, route versions and labels are detail, not policy keys.
	l.Binding.RouteGeneration = 0
	l.Metadata.AccountLabel = ""
	l.Credential = ""
	l.CredentialGeneration = 0
	l.Destination = ""
	if !e.ThreadTotal || l.Outcome != "completed" {
		l.Session = ""
		l.CredentialSource = ""
		l.Outcome = ""
	}
	if l.Model != nil {
		m := l.Model.RouteModelIntent
		m.ObservationID = ""
		m.RouteGeneration = 0
		if b.models[m] == nil {
			b.models[m] = &seam.RouteModelCoordinate{RouteModelIntent: m}
		}
		l.Model = b.models[m]
	}
	if b.lanes[l] == nil {
		b.lanes[l] = &l
	}
	k := segment{e.path, e.Position.Offset &^ 0xffffffff, e.Conversation, b.lanes[l]}
	r := location{admitted: e.Admitted.UnixNano(), finished: e.Finished.UnixNano(), offset: uint32(e.Position.Offset), size: uint32(e.Position.Length), attempt: idHash(e.ID), operation: idHash(e.Operation)}
	if e.Dispatch != nil {
		r.size |= dispatchBit
		r.dispatch = e.Dispatch.UnixNano()
	}
	if e.AllowanceAt != nil {
		r.size |= allowanceBit
	}
	if e.Effect {
		r.size |= effectBit
	}
	if e.HasInput {
		r.size |= inputBit
	}
	if e.ThreadTotal {
		r.size |= threadBit
	}
	if e.Operation == "" {
		r.size |= emptyOperationBit
	}
	b.history[k] = append(b.history[k], r)
	b.indexContext(contextPosition{k, r, e.ID, e.Operation, e.Generation, e.Ordinal})
}
func (b *book) compact() {
	for k, rs := range b.history {
		sort.Slice(rs, func(i, j int) bool { return rs[i].attempt < rs[j].attempt })
		b.history[k] = append(make([]location, 0, len(rs)), rs...)
	}
}

// Stream the authoritative JSONL once. Only duplicate IDs need another pass:
// a later record can replace even the winner of a maximum or a rate sample.
func (s *Store) replay(files *filestore.Store) (int, usagelog.ReplayCoverage) {
	var skip = map[int]bool{}
	var keep map[seam.OpaqueID]bool
	type lastRequest struct {
		at time.Time
		id seam.OpaqueID
	}
	for pass := 0; pass < 3; pass++ {
		b := newBook()
		b.log = s.log
		b.files = files
		s.attempts = b
		s.budget = newBudgetTotals()
		seen := map[seam.OpaqueID]int{}
		lines := 0
		newest := map[seam.OpaqueID]lastRequest{}
		repeat := false
		coverage := s.usageLog.Months(func(path string, c *usagelog.ReplayCoverage) {
			f := s.usageLog.OpenMonth(path, c)
			if f == nil {
				return
			}
			defer f.Close()
			info, _ := f.Stat()
			before := *c
			days := usagelog.NewDaySums()
			s.usageLog.ReadOpenMonth(path, f, c, func(line usagelog.Line, pos filestore.LinePosition) {
				if line.Kind != usagelog.KindRequest {
					return
				}
				days.Add(line)
				lines++
				if skip[lines] {
					return
				}
				if old := seen[line.Attempt]; old != 0 {
					skip[old] = true
					repeat = true
				}
				seen[line.Attempt] = lines
				st := stateFromLine(line)
				st.offset = pos.Offset
				b.publish(&st, path, pos)
				a := st.view.Attribution
				if keep != nil && !keep[a.ConversationID] {
					return
				}
				last := newest[a.ConversationID]
				if newestAdmission(a.AdmittedAt, a.AttemptID, last.at, last.id) {
					newest[a.ConversationID] = lastRequest{a.AdmittedAt, a.AttemptID}
				}
				s.budget.addFinalized(st.view)
			})
			if before == *c && info != nil {
				s.usageLog.IndexDays(path, days, info)
			}
		})
		if repeat && pass < 2 {
			continue
		}
		if len(newest) > maxBudgetConversations && pass < 2 {
			ids := make([]seam.OpaqueID, 0, len(newest))
			for id := range newest {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(i, j int) bool {
				a, b := newest[ids[i]], newest[ids[j]]
				return newestAdmission(a.at, a.id, b.at, b.id)
			})
			keep = map[seam.OpaqueID]bool{}
			for _, id := range ids[:maxBudgetConversations] {
				keep[id] = true
			}
			continue
		}
		if keep != nil {
			s.budget.replay.ConversationLimitReached = true
		}
		if repeat {
			coverage.Complete = false
			s.log.Error("usage: ledger changed during replay")
		}
		b.compact()
		return lines, coverage
	}
	panic("usage replay pass bound")
}
