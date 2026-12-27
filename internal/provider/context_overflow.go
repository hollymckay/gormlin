package provider

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// maxStatedTokens bounds a parsed provider count. A larger value is not a
// plausible context window and is treated as not stated.
const maxStatedTokens = 100_000_000

// StatedTokens returns the first capture of the first matching pattern as a
// token count, or nil. Only the digits are kept; the provider's message text
// never leaves the adapter.
func StatedTokens(message string, patterns ...*regexp.Regexp) *int64 {
	for _, pattern := range patterns {
		match := pattern.FindStringSubmatch(message)
		if len(match) < 2 {
			continue
		}
		digits := strings.ReplaceAll(match[1], ",", "")
		value, err := strconv.ParseInt(digits, 10, 64)
		if err == nil && value > 0 && value <= maxStatedTokens {
			return &value
		}
	}
	return nil
}

// ContextOverflowError is an adapter's one typed error for a classified
// context-window rejection. label is the provider's display name (OpenAI,
// Anthropic, Gemini, Ollama); model is the selected vendor model id.
func ContextOverflowError(source, label, model string, overflow seam.ContextOverflow) seam.TypedError {
	next := ". Compact the conversation (/compact summarize) or start a new one."
	if overflow.LimitKind == seam.OverflowKindImageSize {
		next = ". Make the pictures smaller than 2000 pixels a side, or start a new conversation with fewer of them."
	}
	message := label + " rejected this request because " + OverflowCause(label, model, overflow) + next
	return seam.NewContextOverflowError(source, overflow, message)
}

// OverflowCause names what the conversation exceeded, in Gormlin's words:
// the context window (with any stated numbers), the request byte limit,
// the per-request image and document-page limit, or the picture size limit.
func OverflowCause(label, model string, overflow seam.ContextOverflow) string {
	switch overflow.LimitKind {
	case seam.OverflowKindRequestBytes:
		return "the request is larger than " + label + "'s request size limit"
	case seam.OverflowKindMediaCount:
		return "the conversation carries more images or document pages than " + label + " accepts in one request"
	case seam.OverflowKindImageSize:
		return "it carries pictures that are too large, not too many: " + label + " accepts only smaller pictures in a request with many of them"
	}
	return "the conversation is longer than " + ModelPossessive(model) + " context window" + OverflowNumbers(overflow)
}

// OverflowNumbers renders the provider-stated numbers as " (limit N tokens;
// this request M tokens)", or "" when the provider stated neither.
func OverflowNumbers(overflow seam.ContextOverflow) string {
	var parts []string
	if overflow.LimitTokens != nil {
		parts = append(parts, "limit "+FormatTokens(*overflow.LimitTokens)+" tokens")
	}
	if overflow.RequestedTokens != nil {
		parts = append(parts, "this request "+FormatTokens(*overflow.RequestedTokens)+" tokens")
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

// ModelPossessive renders "gpt-6-luna's" for a bounded model id, and "the
// selected model's" for an empty or unprintable one.
func ModelPossessive(model string) string {
	if model == "" || len(model) > 128 || strings.IndexFunc(model, unicode.IsControl) >= 0 {
		return "the selected model's"
	}
	return model + "'s"
}

// FormatTokens renders 128000 as "128,000".
func FormatTokens(n int64) string {
	raw := strconv.FormatInt(n, 10)
	if n < 0 || len(raw) <= 3 {
		return raw
	}
	var b strings.Builder
	lead := len(raw) % 3
	if lead > 0 {
		b.WriteString(raw[:lead])
	}
	for i := lead; i < len(raw); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}
