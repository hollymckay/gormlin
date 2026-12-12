package palace

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const embeddingInputScheme = "subject+content-v2"
const embeddingResponseLimit = 2 << 20

func validEmbeddingVector(vector []float32) bool {
	if len(vector) == 0 || len(vector) > 65536 {
		return false
	}
	var norm float64
	for _, value := range vector {
		v := float64(value)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
		norm += v * v
	}
	return norm > 0 && !math.IsInf(norm, 0)
}

func embeddingFailure(message, cause string) error {
	return memoryError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetryExplicitPolicyOnly, message, cause)
}

func (s *Store) generateEmbedding(ctx context.Context, input string) ([]float32, seam.PalaceEmbeddingProfile, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if vector, profile, handled, err := s.reuseWhiffEmbedding(ctx, input); handled {
		return vector, profile, err
	}
	vectors, profile, err := s.generateEmbeddings(ctx, []string{input})
	if err != nil {
		return nil, profile, err
	}
	return vectors[0], profile, nil
}

// generateEmbeddings is the one Store-owned Ollama path for one or many exact
// inputs. Multi-input calls use /api/embed's ordered input array in one POST.
// One embedding is exactly one HTTP request to the embedder: nothing here reads
// /api/tags or /api/show, neither per request nor at index start (jeff
// 2026-11-27 14:58). The cohort identity is the configured model name plus the
// dimensions of the returned vectors. The gate surrounds the POST.
func (s *Store) generateEmbeddings(ctx context.Context, inputs []string) (vectors [][]float32, profile seam.PalaceEmbeddingProfile, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(inputs) == 0 {
		return [][]float32{}, profile, nil
	}
	callerContext := ctx
	start := time.Now()
	var cfg EmbeddingConfig
	var phases embeddingPhaseTimes
	var ollama embeddingRuntimeMetrics
	conn := embeddingConnRecord{}
	stage := "entry"
	inputBytes, inputDigest := embeddingInputsFingerprint(inputs)
	configuredTimeoutMS := int64(0)
	callerDeadlineMS := int64(0)
	if deadline, ok := callerContext.Deadline(); ok {
		callerDeadlineMS = max(int64(0), time.Until(deadline).Milliseconds())
	}
	defer func() {
		outcome := "observed"
		level := slog.LevelInfo
		cause := ""
		providerError := ""
		// A failed request is an INFO receipt with its full cause, never hidden.
		// The outage's one WARN (gormlin:284 (3): one per outage, not per retry;
		// gormlin_bugs:545) belongs to the caller's counter, which knows the
		// streak: the automatic embedding retry (auto_embed_retry.go), recall's
		// query embedding (recall.go embedQuery), and the automatic context
		// (palacecontext degradedOutage). Explicit calls return the error.
		// A previous-turn whiff query's failure is marked failure_level=
		// supplement (embedding_quiet.go); its WARN is the same shared episode's.
		failureLevel := ""
		if err != nil {
			outcome = "failed"
			if supplementEmbedding(callerContext) {
				failureLevel = "supplement"
			}
		}
		var typed seam.TypedError
		if errors.As(err, &typed) {
			cause = typed.UnderlyingCause.Type
			if typed.UnderlyingCause.Message != cause {
				providerError = strings.TrimPrefix(typed.UnderlyingCause.Message, cause+": ")
			}
		}
		timeoutScope := "none"
		if cause == "embedding_timeout" || cause == "embedding_cancelled" {
			timeoutScope = "embedding_timeout"
			if errors.Is(callerContext.Err(), context.Canceled) {
				// Stop or shutdown cancelled the caller; nothing failed.
				timeoutScope, outcome, level = "caller_cancelled", "cancelled", slog.LevelInfo
			} else if errors.Is(callerContext.Err(), context.DeadlineExceeded) {
				timeoutScope = "caller_deadline"
			}
		}
		args := []any{"module", "palace", "config_revision", cfg.Revision, "requested_model", cfg.Model, "model", profile.Model,
			"model_digest", profile.ModelDigest, "dimensions", profile.Dimensions, "input_count", len(inputs), "input_bytes", inputBytes,
			"input_sha256", inputDigest, "keep_alive", cfg.KeepAlive, "stage", stage,
			"configured_timeout_ms", configuredTimeoutMS, "caller_deadline_remaining_ms", callerDeadlineMS, "timeout_scope", timeoutScope,
			"config_read_ms", phases.configRead.Milliseconds(), "gate_wait_ms", phases.gateWait.Milliseconds(),
			"embed_post_ms", phases.embedPost.Milliseconds(),
			"ollama_total_ms", ollama.total.Milliseconds(),
			"ollama_load_ms", ollama.load.Milliseconds(), "ollama_prompt_eval_tokens", ollama.promptEvalTokens,
			"ollama_prompt_eval_ms", ollama.promptEval.Milliseconds(),
			"conn_reused", conn.reused, "conn_attempts", conn.attempts,
			"elapsed_ms", time.Since(start).Milliseconds(), "outcome", outcome, "cause", cause, "provider_error", providerError}
		if failureLevel != "" {
			args = append(args, "failure_level", failureLevel)
		}
		args = append(args, embeddingTraceArgs(ctx)...)
		if writer, ok := seam.WriterFrom(ctx); ok {
			args = append(args, "operation_id", writer.OperationID, "usage_attempt_id", writer.UsageAttemptID,
				"writer_model", writer.Model, "writer_route", writer.Route)
		}
		s.log.Log(context.Background(), level, "palace embedding request", args...)
	}()
	stage = "config_read"
	phaseStarted := time.Now()
	cfg, gate, err := s.embeddingRuntime(ctx)
	phases.configRead = time.Since(phaseStarted)
	if err != nil {
		return nil, profile, embeddingConfigReadFailure(ctx, err, "Palace embedding configuration is unavailable.")
	}
	pinnedConfig, pinnedProfile, pinned := pinWhiffEmbeddingProfile(ctx)
	capturedProfile, captured := capturedProfileFrom(ctx)
	switch {
	case captured:
		profile = capturedProfile
	case pinned:
		profile = pinnedProfile
		if !sameEmbeddingSource(cfg, pinnedConfig) {
			return nil, profile, embeddingFailure("Embedding settings changed during this automatic Palace lookup.", "embedding_profile_changed")
		}
	default:
		profile.ConfigRevision, profile.Model, profile.InputScheme = cfg.Revision, cfg.Model, embeddingInputScheme
	}
	if profile.Model == "" {
		// The configured name is the identity; a profile handed in without one
		// takes it rather than asking the embedder what the tag resolves to.
		profile.Model = cfg.Model
	}
	// No digest is observed, so none is current: a digest carried by an old
	// captured run stays readable there, but a vector written now records no
	// digest rather than a stale one.
	profile.ModelDigest = ""
	stage = "settings_validation"
	base, timeout, validationErr := validateEmbeddingConfig(cfg)
	if validationErr != nil {
		return nil, profile, validationErr
	}
	configuredTimeoutMS = timeout.Milliseconds()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stage = "gate_wait"
	phaseStarted = time.Now()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		phases.gateWait = time.Since(phaseStarted)
		return nil, profile, embeddingContextError(ctx.Err())
	}
	phases.gateWait = time.Since(phaseStarted)
	var reply embeddingReply
	if cfg.AccountID != "" {
		stage = "remote_embed"
		phaseStarted = time.Now()
		reply, err = s.embedRemote(ctx, cfg, profile.Model, inputs)
		phases.embedPost = time.Since(phaseStarted)
		if err != nil {
			return nil, profile, err
		}
		ollama.promptEvalTokens = reply.PromptEvalCount
		return s.finishEmbeddings(ctx, inputs, reply, cfg, profile, captured, capturedProfile, &stage)
	}
	// One shared keep-alive transport per Store and endpoint (embedding_pool.go,
	// gormlin_bugs:577), not a new connection per request.
	client, release := s.embeddingPool.lease(s.log, base, cfg.Revision)
	defer release()
	endpoint := strings.TrimRight(base.String(), "/")
	// The configured model name is what is sent. Nothing asks the embedder to
	// resolve a tag, read a manifest digest or declare a context length.
	request := embeddingRequest{Model: profile.Model, Input: embeddingRequestInput(inputs), KeepAlive: cfg.KeepAlive, Truncate: false}
	if cfg.ContextTokens > 0 {
		request.Options = &embeddingOptions{NumCtx: cfg.ContextTokens}
	}
	body, _ := json.Marshal(request)
	stage = "embed_post"
	phaseStarted = time.Now()
	responseLimit := int64(embeddingResponseLimit)
	if len(inputs) > 1 {
		responseLimit = embeddingBatchResponseLimit
	}
	if err = embeddingHTTPWithLimit(withEmbeddingConnRecord(ctx, &conn), client, "POST", endpoint+"/api/embed", body, responseLimit, &reply); err != nil {
		phases.embedPost = time.Since(phaseStarted)
		return nil, profile, err
	}
	phases.embedPost = time.Since(phaseStarted)
	ollama = embeddingRuntimeMetrics{total: embeddingMetricDuration(reply.TotalDuration), load: embeddingMetricDuration(reply.LoadDuration),
		promptEvalTokens: embeddingMetricCount(reply.PromptEvalCount), promptEval: embeddingMetricDuration(reply.PromptEvalDuration)}
	return s.finishEmbeddings(ctx, inputs, reply, cfg, profile, captured, capturedProfile, &stage)
}

// finishEmbeddings validates one reply from either format and returns its
// vectors under the request's profile. Every vector returned has passed it.
func (s *Store) finishEmbeddings(ctx context.Context, inputs []string, reply embeddingReply, cfg EmbeddingConfig, profile seam.PalaceEmbeddingProfile,
	captured bool, capturedProfile seam.PalaceEmbeddingProfile, stage *string) ([][]float32, seam.PalaceEmbeddingProfile, error) {
	*stage = "response_validation"
	dimensions, validationErr := validateEmbeddingBatch(reply, profile.Model, len(inputs))
	if validationErr != nil {
		return nil, profile, validationErr
	}
	if captured && capturedProfile.Dimensions > 0 && dimensions != capturedProfile.Dimensions {
		// An index run that already learned its model's size does not store a
		// vector of another size as a success (index_repair_dims.go).
		return nil, profile, embeddingDimensionsChanged(capturedProfile.Dimensions, dimensions)
	}
	embeddingResponseChecked(ctx)
	if ctx.Err() != nil {
		// The configured timeout bounds the whole request, decoding and
		// validation included: a vector finished after it is not returned.
		return nil, profile, embeddingContextError(ctx.Err())
	}
	profile.Dimensions = dimensions
	*stage = "complete"
	vectors := cloneEmbeddingVectors(reply.Embeddings)
	rememberWhiffEmbeddings(ctx, inputs, vectors, cfg, profile)
	return vectors, profile, nil
}
