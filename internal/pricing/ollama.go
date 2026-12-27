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
// published are read, each with nothing added: the one until December 2026, then
// the present one, whose dash may be any hyphen, dash or minus sign.
var ollamaOffPeakTexts = []*regexp.Regexp{
	regexp.MustCompile(`^Off-peak pricing apply outside ([0-9]{1,2}):([0-9]{2}) and ([0-9]{1,2}):([0-9]{2}) UTC on weekdays and all day on weekends\.$`),
	regexp.MustCompile(`^Off-peak prices apply outside ([0-9]{1,2}):([0-9]{2}) ?[-\x{2010}-\x{2015}\x{2212}] ?([0-9]{1,2}):([0-9]{2}) UTC on weekdays and all day on weekends\.$`),
}

// ollamaFirstText is the only sentence known to stand before the unit. Any
// other one there may limit the off-peak hours, so they are not read.
const ollamaFirstText = "Pay as you go with usage credits."

// ollamaUnitText is the sentence that states the unit of the price table. What
// follows it in the table's introduction is the off-peak sentence.
var ollamaUnitText = regexp.MustCompile(`^(?:(.*[.!?]) )?Prices are per million tokens\.(?: (.*))?$`)

type ollamaParseReport struct {
	Rows          int
	Models        int
	OffPeakRows   int
	OffPeakWindow string
}

func parseOllamaPage(doc *html.Node) (parsedPage, error) {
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
		unit := ollamaUnitText.FindStringSubmatch(tableIntroduction(table.node))
		if unit == nil {
			return parsedPage{}, fmt.Errorf("ollama_price_unit_unrecognized")
		}
		hours := unit[2]
		if unit[1] != "" && unit[1] != ollamaFirstText {
			hours = ""
		}
		// Hours that cannot be read leave only the off-peak models unpriced
		// (ollamaRatePeriod); every other price on the page stands on its own.
		window, label, windowRead := ollamaWindow(hours)
		page.ollama.OffPeakWindow = label
		for rowIndex, row := range rows[header+1:] {
			if again, _ := ollamaHeader([][]htmlCell{row}); len(row) == 0 || again == 0 {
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
	page.ollama.Rows, page.ollama.Models, page.ollama.OffPeakRows = rowsParsed, len(modelSet), offPeakRows
	return page, nil
}

// tableIntroduction is the text of the paragraph right before a table, or ""
// when something else stands there.
func tableIntroduction(table *html.Node) string {
	for node := table; node != nil; node = node.Parent {
		for before := node.PrevSibling; before != nil; before = before.PrevSibling {
			text := normalizeSpaces(textContent(before))
			if text == "" {
				continue
			}
			if before.Data != "p" {
				return ""
			}
			return text
		}
	}
	return ""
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
