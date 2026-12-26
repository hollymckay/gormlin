package pricing

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"golang.org/x/net/html"
)

// The hours decide when a price applies, so only the two sentences Ollama has
// published are read: the one until December 2026, then the present one, whose
// dash may be any hyphen, dash or minus sign.
var ollamaOffPeakTexts = []*regexp.Regexp{
	regexp.MustCompile(`\bOff-peak pricing apply outside ([0-9]{1,2}):([0-9]{2}) and ([0-9]{1,2}):([0-9]{2}) UTC on weekdays and all day on weekends\.`),
	regexp.MustCompile(`\bOff-peak prices apply outside ([0-9]{1,2}):([0-9]{2}) ?[-\x{2010}-\x{2015}\x{2212}] ?([0-9]{1,2}):([0-9]{2}) UTC on weekdays and all day on weekends\.`),
}

// ollamaUnitText is how the page states the unit of its price table.
const ollamaUnitText = "Prices are per million tokens."

type ollamaParseReport struct {
	Rows          int
	Models        int
	OffPeakRows   int
	OffPeakWindow string
}

func parseOllamaPage(doc *html.Node) (parsedPage, error) {
	text := normalizeSpaces(textContent(doc))
	if !strings.Contains(text, ollamaUnitText) {
		return parsedPage{}, fmt.Errorf("ollama_price_unit_unrecognized")
	}
	// Hours that cannot be read leave only the off-peak models unpriced
	// (ollamaRatePeriod); every other price on the page stands on its own.
	window, label, windowRead := ollamaWindow(text)
	page := parsedPage{currency: "USD", effectiveDate: time.Now().UTC().Format("2006-01-02")}
	modelSet := map[string]bool{}
	rowSet := map[string]bool{}
	recognized, rowsParsed, offPeakRows := 0, 0, 0
	for _, table := range documentTables(doc) {
		rows := tableRows(table.node)
		header, categories := ollamaHeader(rows)
		if header < 0 {
			continue
		}
		recognized++
		for rowIndex, row := range rows[header+1:] {
			if len(row) == 0 || row[0].href == "" {
				continue
			}
			model, offPeak, linkOK := ollamaModelCell(row[0])
			if !linkOK || model == "" {
				return parsedPage{}, fmt.Errorf("ollama_model_row_unrecognized_table_%d_row_%d", table.index, rowIndex)
			}
			if len(row) < 4 {
				return parsedPage{}, fmt.Errorf("ollama_rate_row_shape_unrecognized_table_%d_row_%d", table.index, rowIndex)
			}
			period := "peak"
			if offPeak {
				period = "off_peak"
				offPeakRows++
			}
			rowKey := model + "\x00" + period
			if rowSet[rowKey] {
				return parsedPage{}, fmt.Errorf("ollama_duplicate_model_period_row")
			}
			rowSet[rowKey], modelSet[model] = true, true
			rowsParsed++
			for column, category := range categories {
				if column >= len(row) {
					return parsedPage{}, fmt.Errorf("ollama_rate_row_shape_unrecognized_table_%d_row_%d", table.index, rowIndex)
				}
				price, err := publishedRate(row[column].text)
				if err != nil {
					return parsedPage{}, fmt.Errorf("ollama_price_cell_unrecognized_table_%d_row_%d_column_%d", table.index, rowIndex, column)
				}
				rate := seam.PricingRate{VendorID: "ollama", ModelDisplayName: model, ServiceTier: "standard", RatePeriod: period,
					Category: category, Currency: "USD", PricePerMillion: price.price, Available: price.available,
					SourceLocator: fmt.Sprintf("table:%d/row:%d/column:%s", table.index, rowIndex+header+2, category)}
				if offPeak && windowRead {
					copyWindow := window
					rate.OffPeakWindow = &copyWindow
				}
				page.rates = append(page.rates, parsedRate{rate: rate, identityKey: model})
			}
		}
	}
	if recognized == 0 || rowsParsed == 0 {
		return parsedPage{}, fmt.Errorf("ollama_pricing_table_not_found")
	}
	page.ollama = ollamaParseReport{Rows: rowsParsed, Models: len(modelSet), OffPeakRows: offPeakRows, OffPeakWindow: label}
	return page, nil
}

func ollamaHeader(rows [][]htmlCell) (int, map[int]string) {
	for index, row := range rows {
		columns := map[int]string{}
		for column, cell := range row {
			switch strings.ToLower(normalizeSpaces(cell.text)) {
			case "input":
				columns[column] = "input"
			case "cached input":
				columns[column] = "cache_read"
			case "output":
				columns[column] = "output"
			}
		}
		if len(columns) == 3 && columns[1] == "input" && columns[2] == "cache_read" && columns[3] == "output" {
			return index, columns
		}
	}
	return -1, nil
}

func ollamaModelCell(cell htmlCell) (string, bool, bool) {
	u, err := url.Parse(cell.href)
	if err != nil || !strings.HasPrefix(u.Path, "/library/") || strings.TrimPrefix(u.Path, "/library/") == "" {
		return "", false, false
	}
	model := normalizeSpaces(cell.text)
	lower := strings.ToLower(model)
	offPeak := strings.HasSuffix(lower, " (off-peak)")
	if offPeak {
		model = strings.TrimSpace(model[:len(model)-len(" (Off-Peak)")])
	}
	return model, offPeak, true
}

func ollamaWindow(text string) (seam.PricingOffPeakWindow, string, bool) {
	var match []string
	for _, sentence := range ollamaOffPeakTexts {
		if match = sentence.FindStringSubmatch(text); match != nil {
			break
		}
	}
	if match == nil {
		return seam.PricingOffPeakWindow{}, "", false
	}
	start, okStart := clockMinute(match[1], match[2])
	end, okEnd := clockMinute(match[3], match[4])
	if !okStart || !okEnd || start >= end {
		return seam.PricingOffPeakWindow{}, "", false
	}
	window := seam.PricingOffPeakWindow{WeekdayPeakStartMinuteUTC: start, WeekdayPeakEndMinuteUTC: end, WeekendOffPeakAllDay: true}
	label := fmt.Sprintf("weekdays outside %02d:%02d-%02d:%02d UTC; weekends all day", start/60, start%60, end/60, end%60)
	return window, label, true
}

func clockMinute(hourText, minuteText string) (int, bool) {
	hour, errHour := strconv.Atoi(hourText)
	minute, errMinute := strconv.Atoi(minuteText)
	if errHour != nil || errMinute != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, false
	}
	return hour*60 + minute, true
}
