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
	ID seam.OpaqueID `json:"completion_receipt_id"`
}
type historyPosition struct {
	start, size int64
	completion  seam.OpaqueID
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
		if head, _, ok := bytes.Cut(rec, []byte(`,"goal_revision":`)); ok && json.Unmarshal(append(bytes.Clone(head), '}'), &key) == nil && key.ID != "" {
			p.completion = key.ID
			return ln, nil
		}
	}
	ln, err := p.read(f)
	if err == nil && ln.List == accountingList {
		var key completionKey
		err = json.Unmarshal(ln.Rec, &key)
		p.completion = key.ID
	}
	return ln, err
}

func (hs *historyStore) directory(g *goal, lists []string) (*historyDirectory, error) {
	path, err := historyPath(hs.files, g.job.ID)
	if err != nil {
		return nil, err
	}
	d := &historyDirectory{rows: make(map[string][]historyPosition), newest: make(map[seam.OpaqueID]int)}
	d.file, err = os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	if err = d.scan(g.body.HistoryBytes, lists); err != nil {
		d.close()
		return nil, fmt.Errorf("goals: history of goal %s: %w", g.id(), err)
	}
	return d, nil
}

func (d *historyDirectory) scan(committed int64, lists []string) error {
	r := bufio.NewReaderSize(d.file, 64<<10)
	var at int64
	for {
		part, err := r.ReadSlice('\n')
		p := historyPosition{start: at}
		first := part
		if err == bufio.ErrBufferFull {
			first = bytes.Clone(part)
		}
		at += int64(len(part))
		for err == bufio.ErrBufferFull {
			part, err = r.ReadSlice('\n')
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
		if (at > committed && !l.fact) || (len(lists) > 0 && !slices.Contains(lists, ln.List)) {
			continue
		}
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
	}
	for i, p := range d.rows[accountingList] {
		d.newest[p.completion] = i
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
	if source.list == accountingList && d.newest[p.completion] > int(pos-1) {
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
	d, err := hs.directory(g, lists)
	if err != nil {
		return nil, err
	}
	defer d.close()
	for _, list := range lists {
		for _, p := range d.rows[list] {
			ln, err := p.read(d.file)
			if err != nil {
				return nil, err
			}
			if err = applyLine(&g.body.goalHistory, ln); err != nil {
				return nil, err
			}
		}
	}
	return g, nil
}
