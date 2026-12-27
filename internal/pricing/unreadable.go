package pricing

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"regexp"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// sourceName is the vendor's name as a person writes it.
func sourceName(vendor string) string {
	switch vendor {
	case "openai":
		return "OpenAI"
	case "anthropic":
		return "Anthropic"
	case "gemini":
		return "Gemini"
	case "ollama":
		return "Ollama"
	case "fireworks":
		return "Fireworks"
	}
	return vendor
}

// pageMarkup is what is left out when two fetches of a page are compared:
// Anthropic's and Gemini's scripts and tags differ on every fetch.
var pageMarkup = regexp.MustCompile(`(?is)<script\b.*?</script>|<style\b.*?</style>|<[^>]*>`)

// reportUnreadablePage warns when a price page loaded but could not be read.
// The same failure on the same page text then logs at INFO, until the text
// changes or a page is read (refresh recovers it). message and cause are what
// Admin > Diagnostics shows.
func (s *Store) reportUnreadablePage(status seam.PricingStatus, body []byte) {
	name := sourceName(status.VendorID)
	cause := "The page has changed and Gormlin cannot find the prices on it. " + name +
		" models show no price until it can. Gormlin keeps trying by itself."
	if status.SnapshotID != "" {
		cause = "The page has changed and Gormlin cannot find the prices on it. The last prices it read stay in use. Gormlin keeps trying by itself."
	}
	text := normalizeSpaces(pageMarkup.ReplaceAllString(string(body), " "))
	episode := fmt.Sprintf("%s %x", status.FailureCause, sha256.Sum256([]byte(text)))
	s.unreadable.FailRepeat(s.log, slog.LevelWarn, slog.LevelInfo, status.VendorID, episode, name+"'s price page could not be read", "module", "pricing",
		"operation_id", string(status.ObservationID), "vendor_id", status.VendorID, "cause", cause,
		"failure_code", status.FailureCode, "failure_cause", status.FailureCause, "source_url", status.SourceURL,
		"content_sha256", status.ContentSHA256, "last_good_snapshot_id", string(status.SnapshotID))
}

// reportOffPeakHours warns once while Ollama's page lists off-peak prices but
// the hours they apply in could not be read.
func (s *Store) reportOffPeakHours(operationID string, report ollamaParseReport, hash string) {
	if report.OffPeakRows == 0 || report.OffPeakWindow != "" {
		s.offPeakUnread.Recover(s.log, "ollama", "Ollama's off-peak hours can be read again", "module", "pricing",
			"operation_id", operationID, "vendor_id", "ollama", "off_peak_window", report.OffPeakWindow)
		return
	}
	s.offPeakUnread.Fail(s.log, slog.LevelWarn, "ollama", "", "Ollama's off-peak hours could not be read", "module", "pricing",
		"operation_id", operationID, "vendor_id", "ollama",
		"cause", "Models with an off-peak price show no price until Gormlin can read when it applies. All other Ollama prices were read.",
		"failure_cause", "ollama_off_peak_window_unrecognized", "off_peak_rows", report.OffPeakRows, "source_url", ollamaSourceURL,
		"content_sha256", hash)
}
