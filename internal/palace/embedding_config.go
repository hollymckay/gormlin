package palace

import "context"

// ConfigureEmbedding records the authority profile used to capture the next
// semantic operation. Existing snapshots, IDs, vectors, and provenance stay
// untouched; each operation captures the current profile independently.
func (s *Store) ConfigureEmbedding(cfg EmbeddingConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.embedding = cfg
	s.log.Info("palace embedding profile loaded", "module", "palace", "model", cfg.Model, "preserves_vectors", true)
}

// SetEmbeddingConfigReader reads the common configuration at operation admission.
// Saving settings never rewrites vectors or starts a provider request.
func (s *Store) SetEmbeddingConfigReader(read func(context.Context) (EmbeddingConfig, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.embeddingReader = read
}

// localEmbeddingRequests bounds requests in flight to a local Ollama embedder
// (unchanged from the source baseline). remoteEmbeddingRequests bounds them to
// a hosted one: an index run's wave (indexRemoteRequests) plus the local bound,
// so recall and automatic embedding still get a slot while one run is going.
// Fixed, not configurable.
const (
	localEmbeddingRequests  = 2
	remoteEmbeddingRequests = indexRemoteRequests + localEmbeddingRequests
)

// embeddingRuntime returns the configuration the operation runs under and the
// gate that bounds its requests: the hosted gate when the configuration names
// an account, the local gate otherwise.
func (s *Store) embeddingRuntime(ctx context.Context) (EmbeddingConfig, chan struct{}, error) {
	s.mu.Lock()
	reader, cfg := s.embeddingReader, s.embedding
	if s.embeddingGate == nil {
		s.embeddingGate = make(chan struct{}, localEmbeddingRequests)
		s.remoteEmbeddingGate = make(chan struct{}, remoteEmbeddingRequests)
	}
	local, remote := s.embeddingGate, s.remoteEmbeddingGate
	s.mu.Unlock()
	gate := func(cfg EmbeddingConfig) chan struct{} {
		if cfg.AccountID != "" {
			return remote
		}
		return local
	}
	if ctx != nil {
		if capture, ok := ctx.Value(capturedEmbeddingKey{}).(capturedEmbedding); ok {
			return capture.config, gate(capture.config), nil
		}
	}
	if reader != nil {
		var err error
		cfg, err = reader(ctx)
		return cfg, gate(cfg), err
	}
	return cfg, gate(cfg), nil
}

func (s *Store) EmbeddingConfig() EmbeddingConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.embedding
}
