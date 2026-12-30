package usagelog

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// HistoryDays are the spans the graphs offer; any other value is refused at
// the boundary. 90 days touch at most four month files.
const (
	HistoryShort = 30
	HistoryLong  = 90
)

// ValidHistoryDays reports whether days is an offered span.
func ValidHistoryDays(days int) bool { return days == HistoryShort || days == HistoryLong }

// maxHistoryMonths bounds the month files one history read opens.
const maxHistoryMonths = 5

// History is the daily series for the last days local calendar days ending
// with the day of now, read from only the month files that span the range.
// Days with no requests are present with zero totals so the graph has no gaps.
func (l *Log) History(now time.Time, days int, loc *time.Location) (seam.UsageHistoryReply, error) {
	if !ValidHistoryDays(days) {
		return seam.UsageHistoryReply{}, fmt.Errorf("usage history span %d days is not %d or %d", days, HistoryShort, HistoryLong)
	}
	today := time.Date(now.In(loc).Year(), now.In(loc).Month(), now.In(loc).Day(), 0, 0, 0, 0, loc)
	start := today.AddDate(0, 0, -(days - 1))
	end := today.AddDate(0, 0, 1)
	reply := seam.UsageHistoryReply{AsOf: now.UTC(), Days: days, From: start.Format("2006-01-02"), To: today.Format("2006-01-02"),
		Timezone: loc.String(), Points: make([]seam.UsageHistoryDay, days), Currencies: []string{}}
	index := make(map[string]int, days)
	sums := make([]map[string]*big.Rat, days)
	for i := range reply.Points {
		date := start.AddDate(0, 0, i).Format("2006-01-02")
		reply.Points[i] = seam.UsageHistoryDay{Date: date, Cost: map[string]string{}, CostCoverage: map[string]string{}, PartialCostByCurrency: map[string]int{}, UnpricedCostByCurrency: map[string]int{}, CoverageComplete: true}
		index[date] = i
		sums[i] = map[string]*big.Rat{}
	}
	months := monthPaths(start.UTC(), end.UTC())
	if len(months) > maxHistoryMonths {
		return reply, fmt.Errorf("usage history range needs %d month files, over the bound %d", len(months), maxHistoryMonths)
	}
	currencies := map[string]bool{}
	skipped, unknownDate, torn := 0, 0, 0
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, path := range months {
		if loc == time.Local && l.addDays(path, index, reply.Points, sums) {
			continue
		}
		d := NewDaySums()
		bad := skipped
		wasTorn, err := l.readHistoryLines(path, func(raw []byte) error {
			var line Line
			if err := json.Unmarshal(raw, &line); err != nil {
				skipped++
				return nil
			}
			if line.Kind != KindRequest || line.Request == nil {
				return nil
			}
			if loc == time.Local {
				d.Add(line)
			}
			if line.At.IsZero() {
				unknownDate++
				return nil
			}
			if line.At.Before(start) || !line.At.Before(end) {
				return nil
			}
			i, ok := index[line.At.In(loc).Format("2006-01-02")]
			if !ok {
				return nil
			}
			day := daySum{Point: reply.Points[i], Sums: sums[i]}
			day.add(line)
			reply.Points[i] = day.Point
			return nil
		})
		if loc == time.Local && !wasTorn && err == nil && skipped == bad && len(d.Days) > 0 {

			if info := l.fileInfo(path); info != nil {
				d.info = info
				l.days[path] = d
			}
		}
		if wasTorn {
			torn++
		}
		if err != nil {
			reply.UnreadableFiles++
		}
	}
	for i, p := range reply.Points {
		reply.Requests += p.Requests
		reply.MissingInput += p.MissingInput
		reply.MissingOutput += p.MissingOutput
		reply.CostNotApplicable += p.CostNotApplicable
		reply.Unpriced += p.UnpricedCost
		reply.UnknownCurrencyCost += p.UnknownCurrencyCost
		reply.PartialCost += p.PartialCost
		for currency := range sums[i] {
			currencies[currency] = true
		}
		for currency := range p.UnpricedCostByCurrency {
			currencies[currency] = true
		}
	}
	reply.UnknownDateLines = unknownDate
	reply.UnreadableLines = skipped
	reply.UnreadableLines += torn
	reply.CoverageComplete = skipped == 0 && reply.UnreadableFiles == 0 && unknownDate == 0 && torn == 0
	if !reply.CoverageComplete {
		for i := range reply.Points {
			reply.Points[i].CoverageComplete = false
		}
	}
	for i := range sums {
		for currency := range currencies {
			p := &reply.Points[i]
			switch {
			case p.UnknownCurrencyCost > 0:
				p.CostCoverage[currency] = "unknown"
			case p.UnpricedCostByCurrency[currency] > 0:
				p.CostCoverage[currency] = "unpriced"
			case p.PartialCostByCurrency[currency] > 0:
				p.CostCoverage[currency] = "partial"
			case sums[i][currency] != nil:
				p.CostCoverage[currency] = "complete"
			case p.CostNotApplicable == p.Requests && p.Requests > 0:
				p.CostCoverage[currency] = "not_applicable"
			case p.Requests > 0:
				p.CostCoverage[currency] = "other_currency"
			default:
				p.CostCoverage[currency] = "empty"
			}
		}
		for currency, total := range sums[i] {
			reply.Points[i].Cost[currency] = total.FloatString(6)
		}
	}
	for currency := range currencies {
		reply.Currencies = append(reply.Currencies, currency)
	}
	sort.Strings(reply.Currencies)
	l.log.Debug("usage: history computed", "module", "usage", "days", days, "from", reply.From, "to", reply.To,
		"month_files", len(months), "requests", reply.Requests, "unpriced", reply.Unpriced, "lines_unreadable", skipped,
		"decision", "computed_in_memory")
	return reply, nil
}

// readHistoryLines is intentionally local: it exposes torn final records without changing other JSONL consumers.
func (l *Log) readHistoryLines(rel string, visit func([]byte) error) (bool, error) {
	path, err := l.files.Path(rel)
	if err != nil {
		return false, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	torn := false
	for {
		line, readErr := historyLine(r)
		if len(line) > 0 {
			if line[len(line)-1] != '\n' {
				torn = true
				break
			}
			if err := visit(line[:len(line)-1]); err != nil {
				return torn, err
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return torn, readErr
		}
	}
	return torn, nil
}

func historyLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > filestore.MaxLineBytes+1 {
			return nil, fmt.Errorf("history line exceeds %d-byte bound", filestore.MaxLineBytes)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

func nonApplicableLocalCost(line Line) bool {
	if line.Class != "local" || line.Vendor == "" {
		return false
	}
	vendor := line.Vendor
	if source, ok := seam.PricingSourceVendorID(vendor); ok {
		vendor = source
	}
	return vendor != seam.PricingSourceOllama
}

// monthPaths lists the month files from the month of from through the month of
// the last instant before to.
func monthPaths(from, to time.Time) []string {
	var out []string
	month := time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, time.UTC)
	for month.Before(to) && len(out) <= maxHistoryMonths {
		out = append(out, Path(month))
		month = month.AddDate(0, 1, 0)
	}
	return out
}
