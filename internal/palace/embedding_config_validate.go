package palace

import (
	"net/url"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// validateEmbeddingConfig is the embedder's door. The timeout rule is
// seam.PalaceEmbeddingTimeout, the same one the configuration save door
// applies (internal/config/validation.go), so a saved setting cannot be one
// this side refuses: without that shared contract Admin accepted a timeout a
// Duration cannot represent and every later embedding failed as invalid
// config (senior re-review of 3707bd181).
func validateEmbeddingConfig(cfg EmbeddingConfig) (*url.URL, time.Duration, error) {
	timeout, timeoutOK := seam.PalaceEmbeddingTimeout(cfg.TimeoutSeconds)
	if n := cfg.ContextTokens; n != 0 && (n < seam.MinPalaceEmbeddingContextTokens || n > seam.MaxPalaceEmbeddingContextTokens) {
		return nil, 0, embeddingFailure("Palace embedding context window is out of range.", "invalid_embedding_config")
	}
	if cfg.AccountID != "" {
		// A hosted embedder: the provider host owns the URL and credential.
		if strings.TrimSpace(cfg.Model) == "" || !timeoutOK {
			return nil, 0, embeddingFailure("Palace embedding settings are invalid. A hosted embedder needs a model and a positive whole-second timeout.", "invalid_embedding_config")
		}
		return nil, timeout, nil
	}
	base, err := url.Parse(cfg.OllamaURL)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		strings.TrimSpace(cfg.Model) == "" || !timeoutOK {
		return nil, 0, embeddingFailure("Palace embedding settings are invalid. Use an HTTP(S) Ollama URL without credentials, query or fragment, a model and a positive whole-second timeout the host can represent.", "invalid_embedding_config")
	}
	// The operator's memory_embedding_timeout is this request's only deadline.
	// Nothing here shortens it (jeff 2026-11-27 14:17, 14:58); the shared
	// contract's ceiling is only the point where a Duration would overflow and
	// expire instantly.
	return base, timeout, nil
}
