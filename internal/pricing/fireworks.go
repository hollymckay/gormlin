package pricing

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Fireworks publishes serverless prices only on its docs page; its model API
// carries no rates (serverlessModes[].skuInfos is empty on every serverless
// row, observed 2026-12-12). The page's markdown rendition is the source:
//
//	| Model | Standard | Priority | Spot |
//	| [Kimi K3](https://app.fireworks.ai/models/fireworks/kimi-k3) | \$3.00 / \$0.30 / \$15.00 | ... |
//
// Each tier cell is "input / cached input / output" USD per 1M tokens, or "—"
// where the tier is not offered. Rows are read by these rules, and a table
// that fits none fails the parse so a page redesign is loud:
//   - A linked row prices accounts/fireworks/models/<slug>. Its column names
//     the tier (standard, priority, spot). A trailing "(US)", "Fast", "Flex" or
//     "Ultra-fast" on the label is a variant of the same model, priced under
//     the tier "<variant>-<column>", so it never prices a standard request.
//     The Specialized section repeats base rows; its tiers are prefixed
//     "specialized-".
//   - The size table ("Model | $ / 1M tokens") states one price for input and
//     output by parameter band. Bands name no model, so they are kept
//     unattached (no VendorModelID) and price nothing.
//   - The embeddings table ("Base model parameter count | $ / 1M input tokens")
//     has bands, kept unattached, and named rows. A named row "<Family> <Size>"
//     prices accounts/fireworks/models/<family>-embedding-<size> (Fireworks'
//     naming, observed for qwen3-embedding-8b; "." becomes "p"). Its output
//     rate is 0 because the page says embeddings are billed only on input.
const (
	fireworksSourceURL     = "https://docs.fireworks.ai/serverless/pricing.md"
	fireworksModelPrefix   = "accounts/fireworks/models/"
	fireworksRateSource    = "published_page_markdown"
	fireworksUnitsSentence = "per 1 million tokens"
	fireworksCurrency      = "US dollars"
	fireworksEmbedInput    = "Embeddings are billed only on input tokens"
	fireworksSpecialized   = "Specialized Model Inference on Serverless"
)

var fireworksModelLink = regexp.MustCompile(`^\[([^\]]+)\]\(https://app\.fireworks\.ai/models/fireworks/([a-z0-9][a-z0-9._-]*)\)$`)

// fireworksVariants are the label suffixes that name a variant of a model.
var fireworksVariants = map[string]string{"(US)": "us", "Fast": "fast", "Flex": "flex", "Ultra-fast": "ultra-fast"}

var fireworksTierCategories = [3]string{"input", "cache_read", "output"}

type fireworksTable struct {
	heading string
	line    int // 1-based line of the header row
	header  []string
	rows    [][]string
	lines   []int
}

type fireworksAdd func(rate seam.PricingRate, identityKey string) error

func parseFireworksMarkdown(body []byte, now time.Time) (parsedPage, error) {
	text := strings.ReplaceAll(string(body), "\r\n", "\n")
	for _, required := range []string{fireworksUnitsSentence, fireworksCurrency} {
		if !strings.Contains(text, required) {
			return parsedPage{}, fmt.Errorf("fireworks_units_unrecognized")
		}
	}
	page := parsedPage{currency: "USD", effectiveDate: now.UTC().Format("2006-01-02")}
	seen := map[string]bool{}
	add := func(rate seam.PricingRate, key string) error {
		dup := rate.VendorModelID + "\x00" + rate.ModelDisplayName + "\x00" + rate.ServiceTier + "\x00" + rate.Category
		if seen[dup] {
			return fmt.Errorf("fireworks_duplicate_rate_%s", rate.SourceLocator)
		}
		seen[dup] = true
		rate.VendorID, rate.Currency, rate.RateSource = seam.PricingSourceFireworks, "USD", fireworksRateSource
		page.rates = append(page.rates, parsedRate{rate: rate, identityKey: key})
		return nil
	}
	tables := fireworksTables(text)
	if len(tables) == 0 {
		return parsedPage{}, fmt.Errorf("fireworks_pricing_table_not_found")
	}
	for _, table := range tables {
		var err error
		switch {
		case len(table.header) >= 2 && table.header[0] == "Model" && fireworksTierHeader(table.header[1:]):
			err = fireworksTierTable(table, add)
		case len(table.header) == 2 && table.header[0] == "Model" && table.header[1] == "$ / 1M tokens":
			err = fireworksSizeTable(table, add)
		case len(table.header) == 2 && table.header[0] == "Base model parameter count" && table.header[1] == "$ / 1M input tokens":
			if !strings.Contains(text, fireworksEmbedInput) {
				return parsedPage{}, fmt.Errorf("fireworks_embedding_billing_unrecognized")
			}
			err = fireworksEmbeddingTable(table, add)
		default:
			err = fmt.Errorf("fireworks_table_unrecognized_line_%d", table.line)
		}
		if err != nil {
			return parsedPage{}, err
		}
	}
	return page, nil
}

// fireworksTables splits the page into pipe tables, each with the nearest
// heading above it. A header row is followed by a "| - |" separator row.
func fireworksTables(text string) []fireworksTable {
	lines := strings.Split(text, "\n")
	var out []fireworksTable
	heading := ""
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "#") {
			heading = strings.TrimSpace(strings.TrimLeft(line, "#"))
			continue
		}
		if !strings.HasPrefix(line, "|") || i+1 >= len(lines) || !strings.HasPrefix(strings.TrimSpace(lines[i+1]), "| -") {
			continue
		}
		table := fireworksTable{heading: heading, line: i + 1, header: fireworksCells(line)}
		for i += 2; i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|"); i++ {
			table.rows = append(table.rows, fireworksCells(lines[i]))
			table.lines = append(table.lines, i+1)
		}
		i-- // the loop's i++ lands on the first line after the table
		out = append(out, table)
	}
	return out
}

func fireworksCells(line string) []string {
	return markdownCells(strings.ReplaceAll(line, `\$`, "$"))
}

func fireworksTierHeader(columns []string) bool {
	for _, c := range columns {
		if c != "Standard" && c != "Priority" && c != "Spot" {
			return false
		}
	}
	return true
}

func fireworksTierTable(table fireworksTable, add fireworksAdd) error {
	prefix := ""
	if table.heading == fireworksSpecialized {
		prefix = "specialized-"
	}
	for r, row := range table.rows {
		if len(row) != len(table.header) {
			return fmt.Errorf("fireworks_row_shape_unrecognized_line_%d", table.lines[r])
		}
		match := fireworksModelLink.FindStringSubmatch(row[0])
		if match == nil {
			return fmt.Errorf("fireworks_model_cell_unrecognized_line_%d", table.lines[r])
		}
		variant := fireworksVariant(match[1])
		model := fireworksModelPrefix + match[2]
		for c := 1; c < len(row); c++ {
			tier := prefix + strings.ToLower(table.header[c])
			if variant != "" {
				tier = prefix + variant + "-" + strings.ToLower(table.header[c])
			}
			prices, err := fireworksTriple(row[c])
			if err != nil {
				return fmt.Errorf("fireworks_price_cell_unrecognized_line_%d_column_%d", table.lines[r], c)
			}
			for k, category := range fireworksTierCategories {
				rate := seam.PricingRate{VendorModelID: model, ModelDisplayName: strings.TrimSpace(match[1]), ServiceTier: tier,
					Category: category, PricePerMillion: prices[k].price, Available: prices[k].available,
					SourceLocator: fmt.Sprintf("markdown:line:%d/column:%s/%s", table.lines[r], table.header[c], category)}
				if err := add(rate, model); err != nil {
					return err
				}
				if prefix != "" {
					continue
				}
				for _, alias := range fireworksModeIDs(match[2], tier) {
					aliased := rate
					aliased.VendorModelID, aliased.ServiceTier = alias, "standard"
					if err := add(aliased, alias); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// fireworksModeIDs names the model IDs that select a tier without a
// service_tier parameter. Fireworks' Serverless Modes and Spot Serverless pages
// (snapshotted in testdata, observed 2026-12-12) list them, and every listed ID
// follows these suffix rules. A request for such an ID reaches the host
// with no tier, so it is priced as tier "standard" under that ID. The rates are
// copies of the tier's own rates and keep its source cell. Cost: the rule
// also names IDs for tiers that no listed ID uses. Those IDs are never
// requested, so they price nothing. If Fireworks renames a mode,
// TestFireworksModeIDsPriceEveryPublishedID fails against the new page
// snapshot.
func fireworksModeIDs(slug, tier string) []string {
	const routers = "accounts/fireworks/routers/"
	switch tier {
	case "spot":
		return []string{routers + slug + "-spot", fireworksModelPrefix + slug + "-spot"}
	case "us-spot":
		return []string{routers + slug + "-us-spot"}
	case "flex-spot":
		return []string{routers + slug + "-flex-spot"}
	case "fast-standard":
		return []string{routers + slug + "-fast"}
	case "ultra-fast-standard":
		return []string{routers + slug + "-ultrafast"}
	case "flex-standard":
		return []string{routers + slug + "-flex"}
	}
	return nil
}

// fireworksVariant names a row's variant: it drops a trailing "(Preview)",
// then peels variant suffixes off the end of the label.
func fireworksVariant(label string) string {
	base := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(label), "(Preview)"))
	var parts []string
	for {
		i := strings.LastIndex(base, " ")
		if i < 0 {
			break
		}
		v, ok := fireworksVariants[base[i+1:]]
		if !ok {
			break
		}
		parts = append([]string{v}, parts...)
		base = strings.TrimSpace(base[:i])
	}
	return strings.Join(parts, "-")
}

// fireworksTriple reads "in / cached / out", or "—" for a tier not offered.
func fireworksTriple(cell string) ([3]normalizedPrice, error) {
	var out [3]normalizedPrice
	if p, err := publishedRate(cell); err == nil && !p.available {
		return out, nil
	}
	parts := strings.Split(cell, "/")
	if len(parts) != 3 {
		return out, fmt.Errorf("price_cell_unrecognized")
	}
	for i, part := range parts {
		p, err := publishedRate(part)
		if err != nil || !p.available {
			return out, fmt.Errorf("price_cell_unrecognized")
		}
		out[i] = p
	}
	return out, nil
}

func fireworksSizeTable(table fireworksTable, add fireworksAdd) error {
	for r, row := range table.rows {
		if len(row) != 2 || strings.HasPrefix(row[0], "[") {
			return fmt.Errorf("fireworks_size_row_unrecognized_line_%d", table.lines[r])
		}
		price, err := publishedRate(row[1])
		if err != nil || !price.available {
			return fmt.Errorf("fireworks_price_cell_unrecognized_line_%d_column_1", table.lines[r])
		}
		for _, category := range []string{"input", "output"} {
			rate := seam.PricingRate{ModelDisplayName: row[0], ServiceTier: "standard", Category: category, PricePerMillion: price.price,
				Available: true, SourceLocator: fmt.Sprintf("markdown:line:%d/size_band/%s", table.lines[r], category)}
			if err := add(rate, row[0]); err != nil {
				return err
			}
		}
	}
	return nil
}

var (
	fireworksBandLabel      = regexp.MustCompile(`^(up to [0-9.]+[MB]|[0-9.]+[MB] [–-] [0-9.]+[MB])$`)
	fireworksNamedEmbedding = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9.]*) ([0-9.]+[BM])$`)
)

func fireworksEmbeddingTable(table fireworksTable, add fireworksAdd) error {
	zero := "0"
	for r, row := range table.rows {
		if len(row) != 2 {
			return fmt.Errorf("fireworks_embedding_row_unrecognized_line_%d", table.lines[r])
		}
		price, err := publishedRate(row[1])
		if err != nil || !price.available {
			return fmt.Errorf("fireworks_price_cell_unrecognized_line_%d_column_1", table.lines[r])
		}
		model := ""
		switch {
		case fireworksBandLabel.MatchString(row[0]):
		case fireworksNamedEmbedding.MatchString(row[0]):
			m := fireworksNamedEmbedding.FindStringSubmatch(row[0])
			model = fireworksModelPrefix + strings.ToLower(m[1]) + "-embedding-" + strings.ReplaceAll(strings.ToLower(m[2]), ".", "p")
		default:
			return fmt.Errorf("fireworks_embedding_row_unrecognized_line_%d", table.lines[r])
		}
		label := "Embedding " + row[0]
		for _, c := range []struct {
			category string
			price    *string
		}{{"input", price.price}, {"output", &zero}} {
			rate := seam.PricingRate{VendorModelID: model, ModelDisplayName: label, ServiceTier: "standard", Category: c.category,
				PricePerMillion: c.price, Available: true, SourceLocator: fmt.Sprintf("markdown:line:%d/embedding/%s", table.lines[r], c.category)}
			if err := add(rate, label); err != nil {
				return err
			}
		}
	}
	return nil
}
