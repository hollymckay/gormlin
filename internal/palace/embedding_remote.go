package palace

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// remoteBytesPerToken is the bytes-per-token figure the client-side context
// check uses for a hosted embedder: 2.94, measured on one vgc record (1,059
// bytes, 360 tokens, Fireworks qwen3-embedding-8b, 2026-12-12). The OpenAI
// format has no context parameter, so this check is the only one Gormlin can
// make before sending; the host's own refusal stays the hard bound. Cost: a
// text near the window can be misjudged by the estimate's error.
const remoteBytesPerToken = 2.94

// SetRemoteEmbedder attaches the provider host's hosted-embedder sender. Until
// it is attached, an account-backed embedder setting fails each request with
// embedding_remote_unavailable rather than falling back to Ollama.
func (s *Store) SetRemoteEmbedder(remote seam.PalaceRemoteEmbedder) {
	s.mu.Lock()
	s.remoteEmbedder = remote
	s.mu.Unlock()
}

// embeddingIsRemote reports whether the current setting sends to a hosted
// embedder, where one request carries a whole index batch.
func (s *Store) embeddingIsRemote(ctx context.Context) bool {
	cfg, _, err := s.embeddingRuntime(ctx)
	return err == nil && cfg.AccountID != ""
}

// embedRemote sends inputs through the configured account. An input whose
// estimated tokens exceed the configured window is refused before sending, as
// Ollama's truncate:false refusal is: no input is ever truncated.
func (s *Store) embedRemote(ctx context.Context, cfg EmbeddingConfig, model string, inputs []string) (embeddingReply, error) {
	s.mu.RLock()
	remote := s.remoteEmbedder
	s.mu.RUnlock()
	if remote == nil {
		return embeddingReply{}, embeddingFailure("The hosted embedder is not available in this process.", "embedding_remote_unavailable")
	}
	if cfg.ContextTokens > 0 {
		for _, input := range inputs {
			if float64(len(input))/remoteBytesPerToken > float64(cfg.ContextTokens) {
				return embeddingReply{}, embeddingFailure("Not indexed by meaning: this text is longer than the embedding model's context. No truncated vector was saved.", embeddingInputTooLongCause)
			}
		}
	}
	reply, err := remote.EmbedRemote(ctx, seam.PalaceRemoteEmbedRequest{AccountID: cfg.AccountID, Model: model, Inputs: append([]string(nil), inputs...)})
	if err != nil {
		if ctx.Err() != nil {
			return embeddingReply{}, embeddingContextError(ctx.Err())
		}
		return embeddingReply{}, err
	}
	return embeddingReply{Model: reply.Model, Embeddings: reply.Embeddings, PromptEvalCount: reply.PromptTokens}, nil
}
