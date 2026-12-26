package pricing

import (
	"context"
	"log/slog"
	"net/http"
	"sync"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	openAISourceURL    = "https://developers.openai.com/api/docs/pricing"
	anthropicSourceURL = "https://platform.claude.com/docs/en/about-claude/pricing"
	geminiSourceURL    = "https://ai.google.dev/gemini-api/docs/pricing"
	ollamaSourceURL    = "https://ollama.com/pricing"
	maxSourceBytes     = 5 << 20
	parserVersion      = "published_html_v2"
)

// ParserVersion names the parse that produced a snapshot. v2 reads OpenAI's
// short/long context bands (page islands plus the pricing page's markdown
// rendition); a snapshot from an older parser is refreshed on next check.
const ParserVersion = parserVersion

// Store holds published pricing in memory: snapshots are fetched at startup
// and on the host's schedule, and estimates are computed from them. Nothing
// here is written to disk.
type Store struct {
	mem       *memory
	log       *slog.Logger
	client    *http.Client
	inventory seam.PricingModelInventory
	// unreadable: one warning per vendor from the first page that could not be
	// read until one is; offPeakUnread is the same for Ollama's off-peak hours.
	unreadable, offPeakUnread diag.Transition

	// compatSources maps an OpenAI-compatible account's pricing identity
	// (seam.PricingVendorForCompatAccount) to the published source that
	// prices it (PublishCompatSource).
	compatMu      sync.Mutex
	compatSources map[string]string
}

func NewStore(log *slog.Logger, client *http.Client, inventory seam.PricingModelInventory) *Store {
	if log == nil {
		log = slog.Default()
	}
	if client == nil {
		client = boundedClient()
	}
	return &Store{mem: newMemory(), log: log, client: client, inventory: inventory, compatSources: map[string]string{}}
}

func (s *Store) source(vendor string) (string, bool) {
	switch vendor {
	case "openai":
		return openAISourceURL, true
	case "anthropic":
		return anthropicSourceURL, true
	case "gemini":
		return geminiSourceURL, true
	case "ollama":
		return ollamaSourceURL, true
	case "fireworks":
		return fireworksSourceURL, true
	default:
		return "", false
	}
}

// pricingVendors are the published sources Status reports and the host
// refreshes, in display order.
var pricingVendors = []string{"openai", "anthropic", "gemini", "ollama", "fireworks"}

// sourceMediaType is what each source document is: Fireworks publishes its
// prices as markdown; every other source is an HTML page.
func sourceMediaType(vendor string) string {
	if vendor == "fireworks" {
		return "text/markdown"
	}
	return "text/html"
}

var _ seam.PricingAuthority = (*Store)(nil)

// Refresh records source failures independently; callers can keep using the
// last successful snapshot and ordinary chat never depends on this method.
func (s *Store) Refresh(ctx context.Context, vendor string) (seam.PricingRefreshReply, error) {
	return s.refresh(ctx, vendor)
}
