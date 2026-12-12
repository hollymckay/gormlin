package seam

import "time"

// The operator's memory_embedding_timeout is the only deadline an embedding
// request has, so its one definition lives here: the configuration save door
// (internal/config) and the embedder (internal/palace) both accept exactly the
// values this reports as representable. A timeout is representable when it is
// a positive whole number of seconds that still fits in a time.Duration.
// Beyond that ceiling a Duration overflows and would expire the request
// instantly instead of waiting; the bound is the point where the number stops
// meaning anything, not a cap on the operator's real selection.
const MaxPalaceEmbeddingTimeoutSeconds int64 = (1<<63 - 1) / int64(time.Second)

// PalaceEmbeddingTimeout reads one configured whole-second timeout as the
// duration the embedder applies. The second result is false when an
// embedding request cannot be given that timeout: zero, negative, or past
// MaxPalaceEmbeddingTimeoutSeconds.
func PalaceEmbeddingTimeout(seconds int) (time.Duration, bool) {
	if seconds < 1 || int64(seconds) > MaxPalaceEmbeddingTimeoutSeconds {
		return 0, false
	}
	return time.Duration(seconds) * time.Second, true
}

// The embedder context window setting (MemoryEmbeddingContextTokens): 0 is
// the model's own maximum; otherwise a value in this range, and Admin also
// keeps it at or below the maximum the selected model declares
// (palace.embedders.list). The upper constant only bounds the field; it is
// not a model fact.
const (
	MinPalaceEmbeddingContextTokens = 512
	MaxPalaceEmbeddingContextTokens = 1 << 20
)
