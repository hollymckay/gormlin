package usagelog

import (
	"math/big"
	"os"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Keep exact rational subtotals until both sides of a local day split by
// the UTC file boundary have been added. Round only when serving the graph.
type daySum struct {
	Start, End time.Time
	Point      seam.UsageHistoryDay
	Sums       map[string]*big.Rat
}
type DaySums struct {
	info        os.FileInfo
	Days        map[string]*daySum
	UnknownDate bool
}

func NewDaySums() DaySums { return DaySums{Days: map[string]*daySum{}} }

// A zone name (notably "Local" on Windows) identifies neither its offset
// nor its historical transitions. Compare both instants for every used day.
func (s DaySums) Local() bool {
	for date, d := range s.Days {
		start, err := time.ParseInLocation(time.DateOnly, date, time.Local)
		if err != nil || d == nil || !d.Start.Equal(start) || !d.End.Equal(start.AddDate(0, 0, 1)) {
			return false
		}
	}
	return s.Days != nil
}
func (s *DaySums) Add(line Line) {
	if line.At.IsZero() {
		s.UnknownDate = true
		return
	}
	date := line.At.Local().Format(time.DateOnly)
	d := s.Days[date]
	if d == nil {
		y, m, day := line.At.Local().Date()
		start := time.Date(y, m, day, 0, 0, 0, 0, time.Local)
		d = &daySum{Start: start.UTC(), End: start.AddDate(0, 0, 1).UTC(), Point: seam.UsageHistoryDay{Date: date, PartialCostByCurrency: map[string]int{}, UnpricedCostByCurrency: map[string]int{}}, Sums: map[string]*big.Rat{}}
		s.Days[date] = d
	}
	d.add(line)
}
func (d *daySum) add(line Line) {
	p := &d.Point
	p.Requests++
	if line.InputTokens != nil {
		p.InputTokens += *line.InputTokens
	} else {
		p.MissingInput++
	}
	if line.OutputTokens != nil {
		p.OutputTokens += *line.OutputTokens
	} else {
		p.MissingOutput++
	}
	if line.Cost == nil && nonApplicableLocalCost(line) {
		p.CostNotApplicable++
		return
	}
	if line.Cost == nil || line.Cost.Currency == "" {
		p.UnpricedCost++
		p.UnknownCurrencyCost++
		return
	}
	if line.Cost.Coverage == "unavailable" {
		p.UnpricedCost++
		p.UnpricedCostByCurrency[line.Cost.Currency]++
		return
	}
	amount, ok := new(big.Rat).SetString(line.Cost.Amount)
	if !ok {
		p.UnpricedCost++
		p.UnpricedCostByCurrency[line.Cost.Currency]++
		return
	}
	if line.Cost.Coverage != "complete" {
		p.PartialCost++
		p.PartialCostByCurrency[line.Cost.Currency]++
	}
	total := d.Sums[line.Cost.Currency]
	if total == nil {
		total = new(big.Rat)
		d.Sums[line.Cost.Currency] = total
	}
	total.Add(total, amount)
}

func (l *Log) IndexDays(path string, s DaySums, info os.FileInfo) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s.info = info
	l.days[path] = s
}
func (l *Log) addDays(path string, index map[string]int, points []seam.UsageHistoryDay, sums []map[string]*big.Rat) bool {
	s, ok := l.days[path]
	if !ok || s.UnknownDate || !s.Local() {
		return false
	}
	if !l.current(path, s.info) {
		l.log.Warn("usage: indexed month changed or unavailable", "path", path, "decision", "read_history")
		return false
	}
	for date, d := range s.Days {
		i, ok := index[date]
		if !ok {
			continue
		}
		p := &points[i]
		a := &d.Point
		p.Requests += a.Requests
		p.InputTokens += a.InputTokens
		p.OutputTokens += a.OutputTokens
		p.MissingInput += a.MissingInput
		p.MissingOutput += a.MissingOutput
		p.PartialCost += a.PartialCost
		p.UnpricedCost += a.UnpricedCost
		p.UnknownCurrencyCost += a.UnknownCurrencyCost
		p.CostNotApplicable += a.CostNotApplicable
		for k, n := range a.PartialCostByCurrency {
			p.PartialCostByCurrency[k] += n
		}
		for k, n := range a.UnpricedCostByCurrency {
			p.UnpricedCostByCurrency[k] += n
		}
		for k, n := range d.Sums {
			if sums[i][k] == nil {
				sums[i][k] = new(big.Rat)
			}
			sums[i][k].Add(sums[i][k], n)
		}
	}
	return true
}

func (l *Log) fileInfo(path string) os.FileInfo {
	full, err := l.files.Path(path)
	if err == nil {
		var f *os.File
		f, err = os.Open(full)
		if err == nil {
			defer f.Close()
			var info os.FileInfo
			info, err = f.Stat()
			if err == nil {
				return info
			}
		}
	}
	l.log.Warn("usage: cannot verify month", "path", path, "cause", err)
	return nil
}
func (l *Log) current(path string, old os.FileInfo) bool {
	now := l.fileInfo(path)
	return old != nil && now != nil && now.Size() == old.Size() && now.ModTime().Equal(old.ModTime())
}

// The same append tail updates a new month, a normal write or a held retry.
// Never attach an old sum to a different prefix. A successful history scan
// below repopulates an invalidated month, even after an uncertain append.
func (l *Log) appended(path string, line Line, offset int64) {
	d, ok := l.days[path]
	if offset == 0 {
		d = NewDaySums()
	} else if !ok || d.info.Size() != offset {
		delete(l.days, path)
		return
	}
	if line.Kind == KindRequest && line.Request != nil {
		d.Add(line)
	}
	d.info = l.fileInfo(path)
	if d.info == nil {
		delete(l.days, path)
		return
	}
	l.days[path] = d
}
