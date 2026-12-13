package palace

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// sameEmbeddingSource compares the configuration fields that decide a text's
// vector: the endpoint and the model. The input scheme is not configuration (it
// is embeddingInputScheme, recorded on each profile). The revision, keep-alive
// and the operator's embedding timeout change no vector.
func sameEmbeddingSource(a, b EmbeddingConfig) bool {
	return a.OllamaURL == b.OllamaURL && a.AccountID == b.AccountID && sameEmbeddingModel(a.Model, b.Model)
}

// embeddingConfigReadFailure keeps the caller's own stop visible when the
// configuration read is what it interrupted: a cancelled or timed-out caller
// gets embedding_cancelled or embedding_timeout, not config_unavailable, which
// would read as a broken setting and be retried as one.
func embeddingConfigReadFailure(ctx context.Context, err error, message string) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return embeddingContextError(err)
	}
	if ctx.Err() != nil {
		return embeddingContextError(ctx.Err())
	}
	return embeddingFailure(message, "config_unavailable")
}

// reuseWhiffEmbedding may satisfy only an exact text already embedded in the
// same automatic Run by the same embedder. A hit returns the stored vector with
// no network I/O: the cache's one writer recorded the profile alongside it, and
// the configuration read below is the only live state a hit depends on
// (jeff:146). Only the fields that decide what vector a text gets are compared
// (sameEmbeddingSource): an edit to anything else, including the configuration
// revision it bumps, keeps the cached vectors.
func (s *Store) reuseWhiffEmbedding(caller context.Context, input string) ([]float32, seam.PalaceEmbeddingProfile, bool, error) {
	entry, ok := cachedWhiffEmbeddingFor(caller, input)
	if !ok {
		return nil, seam.PalaceEmbeddingProfile{}, false, nil
	}
	if caller.Err() != nil {
		return nil, entry.profile, true, embeddingContextError(caller.Err())
	}
	start := time.Now()
	cfg, _, err := s.embeddingRuntime(caller)
	if err != nil {
		return nil, entry.profile, true, embeddingConfigReadFailure(caller, err, "Palace embedding configuration is unavailable for cache validation.")
	}
	if !sameEmbeddingSource(cfg, entry.config) || entry.profile.InputScheme != embeddingInputScheme {
		return nil, entry.profile, true, embeddingFailure("Embedding settings changed during this automatic Palace lookup.", "embedding_profile_changed")
	}
	inputBytes, inputDigest := embeddingInputsFingerprint([]string{input})
	args := []any{"module", "palace", "config_revision", cfg.Revision, "requested_model", cfg.Model,
		"model", entry.profile.Model, "model_digest", entry.profile.ModelDigest, "dimensions", entry.profile.Dimensions,
		"input_bytes", inputBytes, "input_sha256", inputDigest, "keep_alive", cfg.KeepAlive,
		"cache_age_ms", time.Since(entry.stored).Milliseconds(),
		"elapsed_ms", time.Since(start).Milliseconds(),
		"outcome", "validated_cache_hit", "stage", "cache_validated"}
	args = append(args, embeddingTraceArgs(caller)...)
	if writer, ok := seam.WriterFrom(caller); ok {
		args = append(args, "operation_id", writer.OperationID, "usage_attempt_id", writer.UsageAttemptID,
			"writer_model", writer.Model, "writer_route", writer.Route)
	}
	s.log.Log(context.Background(), slog.LevelInfo, "palace embedding cache hit", args...)
	return append([]float32(nil), entry.vector...), entry.profile, true, nil
}
