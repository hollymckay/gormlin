package seam

import "context"

// PalaceEmbeddersSchema is the Admin read of the embedders the operator can
// pick for Palace: embedding models on the local Ollama and on each enabled
// OpenAI-compatible account. A query with no fields.
const PalaceEmbeddersSchema = "gormlin.palace-embedders.v1"

// PalaceEmbeddersRequest carries no fields.
type PalaceEmbeddersRequest struct{}

// PalaceEmbedderOption is one choice. AccountID "" is the local Ollama.
// ContextTokens is the model's declared context window; 0 means the host did
// not state one. Verified is true when the host itself states the model is an
// embedding model (Ollama capability "embedding"; Fireworks kind
// EMBEDDING_MODEL with serverless support); false means it was listed only
// because its id contains "embed".
type PalaceEmbedderOption struct {
	AccountID     string `json:"account_id"`
	AccountLabel  string `json:"account_label"`
	Model         string `json:"model"`
	ContextTokens int    `json:"context_tokens"`
	Verified      bool   `json:"verified"`
}

// PalaceEmbedderSourceFailure says one source could not be listed and why
// (a typed cause, never a credential or response body).
type PalaceEmbedderSourceFailure struct {
	AccountID    string `json:"account_id"`
	AccountLabel string `json:"account_label"`
	Cause        string `json:"cause"`
}

type PalaceEmbeddersReply struct {
	SchemaVersion string                        `json:"schema_version"`
	Options       []PalaceEmbedderOption        `json:"options"`
	Failures      []PalaceEmbedderSourceFailure `json:"failures"`
}

// PalaceEmbedderLister answers PalaceEmbeddersSchema.
type PalaceEmbedderLister interface {
	ListPalaceEmbedders(ctx context.Context) (PalaceEmbeddersReply, error)
}
