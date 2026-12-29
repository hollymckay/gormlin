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

// A page owns its directory. A position names the last complete line for
// that list and index, not a decoded record. No directory survives the read.
type completionKey struct {
	ID       seam.OpaqueID `json:"completion_receipt_id"`
	Revision uint64        `json:"goal_revision"`
	State    string        `json:"state"`
}
type historyPosition struct {
	start, size int64
	completion  completionKey
}
type historyDirectory struct {
	file   *os.File
	rows   map[string][]historyPosition
	newest map[seam.OpaqueID]int
}

func (d *historyDirectory) close() {
	if d.file != nil {
		d.file.Close()
	}
}

func (p historyPosition) read(f *os.File) (histLine, error) {
	var ln histLine
	raw := make([]byte, p.size)
	if _, err := f.ReadAt(raw, p.start); err != nil {
		return ln, err
	}
	err := json.Unmarshal(raw, &ln)
	return ln, err
}

// lineOf writes the list and index before r, and an accounting record
// names its completion before its usage. Skip the payload, even when it
// spans many buffers. For other field orders decode just this one line.
func (p *historyPosition) header(f *os.File, first []byte) (histLine, error) {
	var ln histLine
	prefix, rec, ok := bytes.Cut(first, []byte(`,"r":`))
	if ok && bytes.Contains(prefix, []byte(`,"i":`)) && json.Unmarshal(append(bytes.Clone(prefix), '}'), &ln) == nil && ln.List != "" {
		if ln.List != accountingList {
			return ln, nil
		}
		var key completionKey
		if head, _, ok := bytes.Cut(rec, []byte(`,"accounting":`)); ok && json.Unmarshal(append(bytes.Clone(head), '}'), &key) == nil && key.ID != "" {
			p.completion = key
			return ln, nil
		}
	}
	ln, err := p.read(f)
	if err == nil && ln.List == accountingList {
		var key completionKey
		err = json.Unmarshal(ln.Rec, &key)
		p.completion = key
	}
	return ln, err
}

func (hs *historyStore) openDirectory(g *goal) (*historyDirectory, error) {
	path, err := historyPath(hs.files, g.job.ID)
	if err != nil {
		return nil, err
	}
	d := &historyDirectory{rows: make(map[string][]historyPosition), newest: make(map[seam.OpaqueID]int)}
	d.file, err = openHistory(path)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}
func (hs *historyStore) directory(g *goal) (*historyDirectory, error) {
	d, err := hs.openDirectory(g)
	if err != nil || d.file == nil {
		return d, err
	}
	err = d.walk(g.body.HistoryBytes, nil, func(p historyPosition, ln histLine, _ []byte) error {
		rows := d.rows[ln.List]
		if ln.Index < 0 || ln.Index > len(rows) {
			return fmt.Errorf("history %s: record %d follows %d records", ln.List, ln.Index, len(rows))
		}
		if ln.Index == len(rows) {
			rows = append(rows, p)
		} else {
			rows[ln.Index] = p
		}
		d.rows[ln.List] = rows
		return nil
	})
	for i, p := range d.rows[accountingList] {
		d.newest[p.completion.ID] = i
	}
	if err != nil {
		d.close()
		return nil, fmt.Errorf("goals: history of goal %s: %w", g.id(), err)
	}
	return d, nil
}

func (d *historyDirectory) walk(committed int64, need func(string) bool, visit func(historyPosition, histLine, []byte) error) error {
	r := bufio.NewReaderSize(d.file, 64<<10)
	var at int64
	for {
		part, err := r.ReadSlice('\n')
		p := historyPosition{start: at}
		first := part
		var keep bool
		if err == bufio.ErrBufferFull {
			first = bytes.Clone(part)
			if need != nil {
				prefix, _, ok := bytes.Cut(part, []byte(`,"r":`))
				var head histLine
				keep = !ok || json.Unmarshal(append(bytes.Clone(prefix), '}'), &head) != nil || need(head.List)
			}
		}
		at += int64(len(part))
		for err == bufio.ErrBufferFull {
			part, err = r.ReadSlice('\n')
			if keep {
				first = append(first, part...)
			}
			at += int64(len(part))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(first)) == 0 {
			continue
		}
		p.size = at - p.start
		ln, err := p.header(d.file, first)
		if err != nil {
			return err
		}
		l, ok := histListNamed(ln.List)
		if !ok {
			return fmt.Errorf("unknown list %q", ln.List)
		}
		if at <= committed || l.fact {
			if err := visit(p, ln, first); err != nil {
				return err
			}
		}
	}
	return nil
}

// Use the same typed projection as live history, with the original row
// number for the two sections whose identifiers include their position.
func (d *historyDirectory) entry(source goalHistorySource, pos int64) (historyEntry, error) {
	p := d.rows[source.list][pos-1]
	ln, err := p.read(d.file)
	if err != nil {
		return historyEntry{}, err
	}
	var one goal
	ln.Index = 0
	if err = applyLine(&one.body.goalHistory, ln); err != nil {
		return historyEntry{}, err
	}
	if source.list == accountingList && d.newest[p.completion.ID] > int(pos-1) {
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

// Project selected records while streaming the file. Skip request arrays
// unless verifying the actual membership IDs of a child settlement.
func (hs *historyStore) projectHistory(g *goal, lists []string) error {
	d, err := hs.openDirectory(g)
	if err != nil {
		return err
	}
	if d.file == nil {
		if g.body.HistoryBytes > 0 {
			return fmt.Errorf("goals: missing history of goal %s", g.id())
		}
		return nil
	}
	defer d.close()
	var snapshots []historyPosition
	var lastMembership int64
	need := func(list string) bool {
		return slices.Contains(lists, list) && (list != accountingList || len(g.body.Children) > 0)
	}
	err = d.walk(g.body.HistoryBytes, need, func(p historyPosition, ln histLine, first []byte) error {
		if !slices.Contains(lists, ln.List) {
			return nil
		}
		if ln.List == accountingList {
			if ln.Index < 0 || ln.Index > len(snapshots) {
				return fmt.Errorf("accounting record %d follows %d records", ln.Index, len(snapshots))
			}
			if need(ln.List) && p.completion.State == "settled" {
				covered, err := p.covers(first, g.body.Memberships)
				if err != nil {
					return err
				}
				if !covered {
					p.completion.State = ""
				}
			}
			if ln.Index == len(snapshots) {
				snapshots = append(snapshots, p)
			} else {
				snapshots[ln.Index] = p
			}
			return nil
		}
		if ln.List == "memberships" && ln.Index == len(g.body.Memberships) {
			lastMembership = p.start + p.size
		}
		if err := json.Unmarshal(first, &ln); err != nil {
			return err
		}
		return applyLine(&g.body.goalHistory, ln)
	})
	if err != nil {
		return fmt.Errorf("goals: history of goal %s: %w", g.id(), err)
	}
	for i, p := range snapshots {
		d.newest[p.completion.ID] = i
	}
	for id, i := range d.newest {
		p := snapshots[i]
		key := p.completion
		if key.State != "settled" || p.start < lastMembership {
			continue
		}
		g.body.Accounting = append(g.body.Accounting, seam.GoalAccountingSnapshot{CompletionReceiptID: id, GoalRevision: key.Revision, State: key.State})
	}
	return nil
}

func (p historyPosition) covers(raw []byte, ms []membershipRecord) (bool, error) {
	var line struct {
		Rec struct {
			Accounting struct {
				Attempts []accountedMembership `json:"attempts"`
			} `json:"accounting"`
		} `json:"r"`
	}
	if err := json.Unmarshal(raw, &line); err != nil {
		return false, err
	}
	return membershipsCovered(ms, p.completion.Revision, line.Rec.Accounting.Attempts, func(a accountedMembership) seam.GoalUsageMembership { return a.Membership }), nil
}

type accountedMembership struct {
	Membership seam.GoalUsageMembership `json:"membership"`
}
