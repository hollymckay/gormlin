package usage

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	Model                                       *seam.RouteModelCoordinate `json:",omitempty"`
	Credential                                  seam.CredentialReferenceID
	CredentialGeneration                        int64
	Purpose, Session, Outcome, CredentialSource string
	Destination                                 seam.ObservedDestination
}

type entry struct {
	ID, Operation, Conversation   seam.OpaqueID
	Generation, Ordinal           int
	Admitted, Finished            time.Time
	Dispatch                      *time.Time `json:",omitempty"`
	Effect, HasInput, ThreadTotal bool
	Position                      filestore.LinePosition
	Lane                          int
	AllowanceAt                   *time.Time `json:",omitempty"`
	Rate                          float64    `json:",omitempty"`
	// The index is immutable once published. Only current-process entries have
	// an overlay, for policy and evidence fields not in the ledger format.
	lane   *lane
	path   string
	local  *localFields
	late   *lateFields
	Budget budgetDelta
}

type month struct {
	Size     int64
	Modified time.Time
	Lanes    []*lane
	Days     usagelog.DaySums
	rows     []*entry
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

func (s *Store) replay(files *filestore.Store) (int, usagelog.ReplayCoverage) {
	b := s.attempts
	b.files = files
	b.log = s.log
	lines := 0
	coverage := s.usageLog.Months(func(path string, c *usagelog.ReplayCoverage) {
		m := s.month(path, c)
		for _, row := range m.rows {
			row.path = path
			row.lane = m.Lanes[row.Lane]
			if old := b.closed[row.ID]; old != nil {
				delete(b.today.rows, old)
			}
			b.closed[row.ID] = row
		}
		lines += len(m.rows)
	})
	// Last valid record wins across months too. Never count an overwritten ID.
	for _, e := range b.closed {
		b.indexEntry(e)
	}
	return lines, coverage
}

func (s *Store) month(path string, c *usagelog.ReplayCoverage) *month {
	file := s.usageLog.OpenMonth(path, c)
	if file == nil {
		return &month{}
	}
	defer file.Close()
	full := file.Name()
	info, err := file.Stat()
	cache := strings.TrimSuffix(full, ".jsonl") + ".sums.gz"
	closed := err == nil && path < usagelog.Path(s.attempts.today.start)
	if closed {
		m, err := readMonth(cache, info)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("usage: rebuilding month sums", "path", path, "cause", err)
		}
		if m != nil {
			s.usageLog.IndexDays(path, m.Days)
			return m
		}
	}
	before := *c
	m := &month{Days: usagelog.NewDaySums()}
	models := map[seam.RouteModelIntent]*seam.RouteModelCoordinate{}
	lanes := map[lane]int{}
	s.usageLog.ReadOpenMonth(path, file, c, func(line usagelog.Line, pos filestore.LinePosition) {
		if line.Kind != usagelog.KindRequest {
			return
		}
		m.Days.Add(line)
		st := stateFromLine(line)
		v := st.view
		e := makeEntry(v, pos)
		if r := e.lane.Model; r != nil {
			if old := models[r.RouteModelIntent]; old != nil {
				e.lane.Model = old
			} else {
				models[r.RouteModelIntent] = r
			}
		}
		i, ok := lanes[*e.lane]
		if !ok {
			i = len(m.Lanes)
			lanes[*e.lane] = i
			m.Lanes = append(m.Lanes, e.lane)
		}
		e.Lane = i
		e.lane = nil
		e.ThreadTotal = line.ThreadTotal != nil && line.Coverage == "complete"
		e.Budget = deltaFor(v)
		e.Budget.Money = priceInputs(v)
		s.attempts.remember(&e, &st)
		m.rows = append(m.rows, &e)
	})
	// An incomplete read is never a reusable month. History has its own
	// accounting for damaged records, so it reads those files directly too.
	if before == *c && info != nil {
		m.Size, m.Modified = info.Size(), info.ModTime()
		s.usageLog.IndexDays(path, m.Days)
		if closed {
			if err := writeMonth(cache, m); err != nil {
				s.log.Warn("usage: month sums not saved", "path", path, "cause", err)
			}
		}
	}
	return m
}

// A compressed JSON stream: one header of day sums and lanes, then the
// positions and budget increments needed for arbitrary windows and rebasing.
func readMonth(path string, info os.FileInfo) (*month, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	dec := json.NewDecoder(z)
	var m month
	if err = dec.Decode(&m); err != nil {
		return nil, err
	}
	if m.Size != info.Size() || !m.Modified.Equal(info.ModTime()) || !m.Days.Local() {
		return nil, nil
	}
	for {
		var r entry
		err = dec.Decode(&r)
		if err == io.EOF {
			return &m, nil
		}
		if err != nil {
			return nil, err
		}
		if r.Lane < 0 || r.Lane >= len(m.Lanes) || m.Lanes[r.Lane] == nil || r.Position.Length < 1 || r.Position.Length > filestore.MaxLineBytes {
			return nil, errors.New("invalid month index")
		}
		m.rows = append(m.rows, &r)
	}
}

func writeMonth(path string, m *month) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".sums-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	z, err := gzip.NewWriterLevel(f, gzip.BestSpeed)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(z)
	if err = enc.Encode(m); err != nil {
		return err
	}
	for _, row := range m.rows {
		if err = enc.Encode(row); err != nil {
			return err
		}
	}
	if err = z.Close(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
