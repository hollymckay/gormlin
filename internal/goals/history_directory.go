package goals

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Only positions survive a read. A page opens its own file, so an atomic
// replacement never changes the contents beneath its offsets.
type historyPosition struct{ start, size int64 }
type completionKey struct {
	ID       seam.OpaqueID `json:"completion_receipt_id"`
	Revision uint64        `json:"goal_revision"`
	State    string        `json:"state"`
}
type historyLayout struct {
	rows                            map[string][]historyPosition
	completions                     []completionKey
	newest                          map[seam.OpaqueID]int
	budgets                         []int
	creator                         int
	size, committed, lastMembership int64
	repair                          bool
}
type historyDirectory struct {
	*historyLayout
	file   *os.File
	staged []membershipRecord
}

func newLayout(committed int64) *historyLayout {
	return &historyLayout{rows: map[string][]historyPosition{}, newest: map[seam.OpaqueID]int{}, creator: -1, committed: committed}
}
func (d *historyLayout) put(name string, i int, p historyPosition) error {
	rows := d.rows[name]
	if i < 0 || i > len(rows) {
		return fmt.Errorf("history %s: record %d follows %d records", name, i, len(rows))
	}
	if i == len(rows) {
		rows = append(rows, p)
		if name == "memberships" {
			d.lastMembership = p.start + p.size
		}
	} else {
		rows[i] = p
	}
	d.rows[name] = rows
	return nil
}
func (d *historyLayout) finish(g *goal) {
	for i, c := range d.completions {
		d.newest[c.ID] = i
	}
	for i, r := range g.body.Receipts {
		if r.Action == seam.GoalCreate {
			d.creator = i
			break
		}
	}
	latest := map[seam.OpaqueID]int{}
	for i, b := range g.body.Budgets {
		if old, ok := latest[b.BudgetID]; !ok || b.ObservedAt.After(g.body.Budgets[old].ObservedAt) {
			latest[b.BudgetID] = i
		}
	}
	for _, i := range latest {
		d.budgets = append(d.budgets, i)
	}
}
func (d *historyDirectory) close() {
	if d.file != nil {
		d.file.Close()
	}
}

func (p historyPosition) read(f *os.File) (histLine, error) {
	var ln histLine
	if f == nil {
		return ln, fmt.Errorf("goals: history file disappeared")
	}
	raw := make([]byte, p.size)
	if _, err := f.ReadAt(raw, p.start); err != nil {
		return ln, err
	}
	err := json.Unmarshal(raw, &ln)
	return ln, err
}

func (hs *historyStore) openDirectory(g *goal) (*historyDirectory, error) {
	path, err := historyPath(hs.files, g.job.ID)
	if err != nil {
		return nil, err
	}
	d := &historyDirectory{historyLayout: g.layout}
	d.file, err = openHistory(path)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}

// A line reader never lets json.Decoder read ahead into the following
// record. Unneeded fields can be discarded directly from the buffered file.
type historyLine struct {
	r    *bufio.Reader
	part []byte
	err  error
	size int64
}

func (l *historyLine) next() { l.part, l.err = l.r.ReadSlice('\n'); l.size += int64(len(l.part)) }
func (l *historyLine) Read(b []byte) (int, error) {
	if len(l.part) == 0 {
		if l.err != bufio.ErrBufferFull {
			return 0, io.EOF
		}
		l.next()
	}
	n := copy(b, l.part)
	l.part = l.part[n:]
	return n, nil
}

// Decode a single attempt at a time, never a snapshot or the attempts array.
func (l *historyLine) covers(ms []membershipRecord, rev uint64) (bool, error) {
	missing := membershipSet(ms, rev)
	dec := json.NewDecoder(l)
	depth := 0
	for len(missing) > 0 {
		t, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, err
		}
		switch t {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth != 3 || t != "attempts" {
			continue
		}
		t, err = dec.Token()
		if err != nil {
			return false, err
		}
		if t != json.Delim('[') {
			return false, nil
		}
		for dec.More() {
			var a struct {
				Membership seam.GoalUsageMembership `json:"membership"`
			}
			if err := dec.Decode(&a); err != nil {
				return false, err
			}
			delete(missing, a.Membership)
		}
		break
	}
	return len(missing) == 0, nil
}

func (hs *historyStore) projectHistory(g *goal, lists []string) error {
	d, err := hs.openDirectory(g)
	if err != nil {
		return err
	}
	defer d.close()
	if d.file == nil && g.body.HistoryBytes > 0 {
		return fmt.Errorf("goals: missing history of goal %s", g.id())
	}
	if d.historyLayout == nil {
		d.historyLayout = newLayout(g.body.HistoryBytes)
		if d.file != nil {
			if err = d.scan(g, lists); err != nil {
				return fmt.Errorf("goals: history of goal %s: %w", g.id(), err)
			}
		}
		d.finish(g)
		g.layout = d.historyLayout
	} else {
		for _, name := range lists {
			if name == accountingList {
				continue
			}
			for i, p := range d.rows[name] {
				if err = d.apply(g, name, i, p); err != nil {
					return err
				}
			}
		}
	}
	if slices.Contains(lists, accountingList) {
		for _, c := range d.completions {
			g.body.Accounting = append(g.body.Accounting, seam.GoalAccountingSnapshot{CompletionReceiptID: c.ID, GoalRevision: c.Revision, State: c.State})
		}
	}
	return nil
}
func (d *historyDirectory) apply(g *goal, name string, i int, p historyPosition) error {
	ln, err := p.read(d.file)
	if err != nil {
		return err
	}
	if ln.List != name || ln.Index != i {
		return fmt.Errorf("goals: history position changed for %s %d", name, i)
	}
	list, _ := histListNamed(name)
	ln.Index = list.count(&g.body.goalHistory)
	return applyLine(&g.body.goalHistory, ln)
}
func (d *historyDirectory) scan(g *goal, lists []string) error {
	r := bufio.NewReaderSize(d.file, 64<<10)
	for {
		l := historyLine{r: r}
		l.next()
		if l.err == io.EOF {
			d.repair = d.repair || l.size != 0
			break
		}
		if l.err != nil && l.err != bufio.ErrBufferFull {
			return l.err
		}
		var ln histLine
		var key completionKey
		prefix, rec, ok := bytes.Cut(l.part, []byte(`,"r":`))
		if !ok || !bytes.Contains(prefix, []byte(`,"i":`)) || json.Unmarshal(append(bytes.Clone(prefix), '}'), &ln) != nil {
			// Older writers may have ordered fields differently. A short record
			// already fits the input buffer; never materialize a long one here.
			if l.err != nil {
				return fmt.Errorf("history header exceeds %d bytes", r.Size())
			}
			if len(bytes.TrimSpace(l.part)) == 0 {
				d.size += l.size
				continue
			}
			if err := json.Unmarshal(l.part, &ln); err != nil {
				return err
			}
			rec = ln.Rec
		}
		list, ok := histListNamed(ln.List)
		if !ok {
			return fmt.Errorf("unknown list %q", ln.List)
		}
		need := slices.Contains(lists, ln.List)
		var raw []byte
		var parseErr error
		if ln.List == accountingList {
			if head, _, ok := bytes.Cut(rec, []byte(`,"accounting":`)); ok {
				parseErr = json.Unmarshal(append(bytes.Clone(head), '}'), &key)
			} else if l.err == nil {
				parseErr = json.Unmarshal(bytes.TrimSuffix(bytes.TrimSpace(rec), []byte("}")), &key)
			} else {
				parseErr = fmt.Errorf("accounting header exceeds %d bytes", r.Size())
			}
			if need && key.State == "settled" && len(g.body.Children) > 0 && parseErr == nil {
				var covered bool
				covered, parseErr = l.covers(g.body.Memberships, key.Revision)
				if !covered {
					key.State = ""
				}
			}
		} else if need {
			if l.err == nil {
				raw = l.part
			} else {
				raw, parseErr = io.ReadAll(&l)
			}
		}
		for l.err == bufio.ErrBufferFull {
			l.next()
		}
		if l.err == io.EOF {
			d.repair = true
			break
		}
		if l.err != nil {
			return l.err
		}
		p := historyPosition{d.size, l.size}
		d.size += l.size
		if d.size > d.committed && !list.fact {
			d.repair = true
			continue
		}
		if parseErr != nil {
			return parseErr
		}
		if err := d.put(ln.List, ln.Index, p); err != nil {
			return err
		}
		if ln.List == accountingList {
			if ln.Index == len(d.completions) {
				d.completions = append(d.completions, key)
			} else {
				d.completions[ln.Index] = key
			}
		} else if need {
			if err := json.Unmarshal(raw, &ln); err != nil {
				return err
			}
			if err := applyLine(&g.body.goalHistory, ln); err != nil {
				return err
			}
		}
	}
	d.repair = d.repair || d.size < d.committed
	return nil
}

// Use the same typed projection as live history, with the original row
// number for the two sections whose identifiers include their position.
func (d *historyDirectory) entry(source goalHistorySource, pos int64) (historyEntry, error) {
	if n := int64(len(d.rows[source.list])); source.section == seam.GoalHistoryMemberships && pos > n {
		m := d.staged[pos-n-1]
		return historyEntry{string(m.AttemptID), stamp(m.LinkedAt), m.GoalRevision, m}, nil
	}
	p := d.rows[source.list][pos-1]
	ln, err := p.read(d.file)
	if err != nil {
		return historyEntry{}, err
	}
	if ln.List != source.list || ln.Index != int(pos-1) {
		return historyEntry{}, fmt.Errorf("goals: history position changed for %s %d", source.list, pos-1)
	}
	var one goal
	ln.Index = 0
	if err = applyLine(&one.body.goalHistory, ln); err != nil {
		return historyEntry{}, err
	}
	if source.list == accountingList && d.newest[d.completions[pos-1].ID] > int(pos-1) {
		if r := &one.body.Accounting[0]; holdsRequests(r.Accounting) {
			dropRequests(r)
		}
	}
	entry := source.entries(&one)[0]
	switch source.section {
	case seam.GoalHistoryProgress:
		entry.id = fmt.Sprint(pos)
	case seam.GoalHistoryRecovery:
		entry.id = fmt.Sprintf("%s#%d", one.body.Recovery[0].DecisionID, pos)
	}
	return entry, nil
}

// Cross-goal lookups ask only for the lists they use. In particular,
// looking up a child or a receipt never decodes an accounting snapshot.
func (hs *historyStore) selected(job jobfiles.Job, lists ...string) (*goal, error) {
	g, err := decodeGoal(job)
	if err != nil {
		return nil, err
	}
	if !goalEnded(g) || bytes.Contains(job.Body, []byte(`"specs"`)) {
		if err = hs.attach(g, false); err != nil {
			return nil, err
		}
		return g, nil
	}
	if len(lists) == 0 {
		return g, nil
	}
	return g, hs.projectHistory(g, lists)
}
