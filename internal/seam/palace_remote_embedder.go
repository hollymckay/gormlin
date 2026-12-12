package seam

import "context"

// PalaceRemoteEmbedRequest is one OpenAI-format embedding request Palace asks
// the provider host to send through a configured account. Inputs are sent as
// one ordered array in one POST {base}/embeddings.
type PalaceRemoteEmbedRequest struct {
	AccountID string
	Model     string
	Inputs    []string
}

// PalaceRemoteEmbedReply is the host's decoded reply. Embeddings are in input
// order (the host sorts the reply's data by index and checks every index is
// present exactly once). PromptTokens is the reply's usage.prompt_tokens, or
// -1 when the host reported none.
type PalaceRemoteEmbedReply struct {
	Model        string
	Embeddings   [][]float32
	PromptTokens int64
}

// PalaceRemoteEmbedder is the provider host's side of a hosted embedder: it
// resolves the account's route and credential, sends the request, records one
// usage attempt in the ledger, and returns the vectors. The credential never
// reaches Palace. Errors are TypedError with a closed cause.
type PalaceRemoteEmbedder interface {
	EmbedRemote(ctx context.Context, request PalaceRemoteEmbedRequest) (PalaceRemoteEmbedReply, error)
}
