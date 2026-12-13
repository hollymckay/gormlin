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
	// QuoteRemote prices, without sending or recording anything, one request
	// of InputTokens to the account's model, and reports the model's measured
	// request rate from the usage ledger.
	QuoteRemote(ctx context.Context, request PalaceRemoteQuoteRequest) (PalaceRemoteQuote, error)
}

// PalaceRemoteQuoteRequest names the account, model and input token count to
// price.
type PalaceRemoteQuoteRequest struct {
	AccountID   string
	Model       string
	InputTokens int64
}

// PalaceRemoteQuote is the price of InputTokens at the account's published
// or typed rate, by the quoter money admission uses. Amount is nil when no
// rate applies, and Cause then says why. SecondsPerToken is the median of
// elapsed seconds per input token over RateSamples recent completed requests
// to the same account, route and model (each with at least
// 1,000 input tokens, usage.rateMinInputTokens); 0 with RateSamples 0 when the ledger
// holds none.
type PalaceRemoteQuote struct {
	Amount          *string
	Currency        *string
	Cause           string
	SecondsPerToken float64
	RateSamples     int
}
