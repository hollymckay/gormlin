package usagelog

import (
	"math/big"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Keep exact rational subtotals until both sides of a local day split by
// the UTC file boundary have been added. Round only when serving the graph.
type daySum struct {
	Point seam.UsageHistoryDay
	Sums  map[string]*big.Rat
}
type DaySums struct {
	Zone        string
	Days        map[string]*daySum
	UnknownDate bool
}

func NewDaySums() DaySums     { return DaySums{Zone: time.Local.String(), Days: map[string]*daySum{}} }
func (s DaySums) Local() bool { return s.Days != nil && s.Zone == time.Local.String() }
func (s *DaySums) Add(line Line) {
	if line.At.IsZero() {
		s.UnknownDate = true
		return
	}
	date := line.At.Local().Format(time.DateOnly)
	d := s.Days[date]
	if d == nil {
		d = &daySum{Point: seam.UsageHistoryDay{Date: date, PartialCostByCurrency: map[string]int{}, UnpricedCostByCurrency: map[string]int{}}, Sums: map[string]*big.Rat{}}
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

func (l *Log) IndexDays(path string, s DaySums) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.days == nil {
		l.days = map[string]DaySums{}
	}
	l.days[path] = s
}
func (l *Log) addDays(path string, index map[string]int, points []seam.UsageHistoryDay, sums []map[string]*big.Rat) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.days[path]
	if !ok || s.UnknownDate {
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
