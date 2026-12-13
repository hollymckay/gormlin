package pricing

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type parsedRate struct {
	rate                     seam.PricingRate
	identityKey, documentURL string
}
type parsedPage struct {
	currency, effectiveDate string
	rates                   []parsedRate
	identityMapping         identityMapping
	bands                   openAIBandReport
	ollama                  ollamaParseReport
}

func parseSource(ctx context.Context, vendor string, body []byte, supplement *pageSupplement, inventory seam.PricingModelInventory) (parsedPage, error) {
	if vendor == "fireworks" {
		page, err := parseFireworksMarkdown(body, time.Now())
		if err != nil {
			return parsedPage{}, err
		}
		page.rates, page.identityMapping = mapPricingIdentities(ctx, vendor, page.rates, inventory)
		return page, nil
	}
	doc, err := parseDocument(body)
	if err != nil {
		return parsedPage{}, fmt.Errorf("html_parse_failed")
	}
	var page parsedPage
	switch vendor {
	case "openai":
		page, err = parseOpenAIPage(doc, supplement)
	case "anthropic":
		page, err = parseAnthropicPage(doc)
	case "gemini":
		page, err = parseGeminiPage(doc, time.Now())
	case "ollama":
		page, err = parseOllamaPage(doc)
	default:
		return parsedPage{}, fmt.Errorf("unsupported_vendor")
	}
	if err != nil {
		return parsedPage{}, err
	}
	if page.currency == "" {
		page.currency = "USD"
	}
	page.rates, page.identityMapping = mapPricingIdentities(ctx, vendor, page.rates, inventory)
	return page, nil
}

func exactIdentity(vendor string, rate parsedRate, id seam.PricingModelIdentity) bool {
	if id.VendorID != vendor || id.VendorModelID == "" || id.DisplayName == "" || id.ObservationID == "" {
		return false
	}
	if vendor == "openai" {
		return id.VendorModelID == rate.identityKey
	}
	if vendor == "gemini" {
		// Inventory IDs are Google resource names ("models/gemini-3.8-flash");
		// the pricing page names the bare model code.
		return strings.TrimPrefix(id.VendorModelID, "models/") == rate.identityKey
	}
	if vendor == "anthropic" {
		if id.DisplayName != rate.identityKey {
			return false
		}
		if rate.documentURL != "" && id.DocumentationURL != "" && canonicalDocURL(id.DocumentationURL) != canonicalDocURL(rate.documentURL) {
			return false
		}
		return true
	}
	return false
}

func canonicalDocURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if !u.IsAbs() {
		u = &url.URL{Scheme: "https", Host: "platform.claude.com", Path: raw}
	}
	u.Fragment = ""
	u.RawQuery = ""
	return u.String()
}

func normalizeSpaces(v string) string { return strings.Join(strings.Fields(v), " ") }
