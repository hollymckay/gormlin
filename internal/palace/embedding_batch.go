package palace

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

// maxEmbeddingBatchInputs is the documented most one automatic whiff sends in
// one request: every block of the prompt and every exact anchor lifted out of
// it. It is not a runtime check: every caller is bounded by construction
// (single input, recall_query_batch's chunks, whiffMaxBlocks, whiffMaxAnchors),
// and the request that carries them is the one embedding request.
const (
	maxEmbeddingBatchInputs     = whiffMaxBlocks + whiffMaxAnchors
	embeddingBatchResponseLimit = 64 << 20
)

// embeddingRequest always sends truncate:false. Ollama's own default is to cut an
// input to the model's context and embed the prefix; a vector of a prefix would
// then be stored under a receipt hashing the whole input (semantic_embed.go) and
// counted as indexed. With truncate:false an over-long input is refused instead
// (embeddingInputTooLongCause) and nothing is saved. No omitempty: false is the
// point.
type embeddingRequest struct {
	Model     string `json:"model"`
	Input     any    `json:"input"`
	KeepAlive string `json:"keep_alive"`
	Truncate  bool   `json:"truncate"`
	// Options carries num_ctx when the operator set a context window
	// (MemoryEmbeddingContextTokens); absent, Ollama uses its own default.
	Options *embeddingOptions `json:"options,omitempty"`
}

type embeddingOptions struct {
	NumCtx int `json:"num_ctx"`
}

type embeddingReply struct {
	Model              string      `json:"model"`
	Embeddings         [][]float32 `json:"embeddings"`
	TotalDuration      int64       `json:"total_duration"`
	LoadDuration       int64       `json:"load_duration"`
	PromptEvalCount    int64       `json:"prompt_eval_count"`
	PromptEvalDuration int64       `json:"prompt_eval_duration"`
}

func embeddingRequestInput(inputs []string) any {
	if len(inputs) == 1 {
		return inputs[0]
	}
	return append([]string(nil), inputs...)
}

// embeddingInputsFingerprint preserves the historic digest for a single input.
// Multiple exact texts use a length-framed digest so boundaries are unambiguous.
func embeddingInputsFingerprint(inputs []string) (int, string) {
	h := sha256.New()
	bytes := 0
	if len(inputs) == 1 {
		bytes = len(inputs[0])
		_, _ = h.Write([]byte(inputs[0]))
	} else {
		var frame [8]byte
		binary.BigEndian.PutUint64(frame[:], uint64(len(inputs)))
		_, _ = h.Write(frame[:])
		for _, input := range inputs {
			bytes += len(input)
			binary.BigEndian.PutUint64(frame[:], uint64(len(input)))
			_, _ = h.Write(frame[:])
			_, _ = h.Write([]byte(input))
		}
	}
	return bytes, hex.EncodeToString(h.Sum(nil))
}

func validateEmbeddingBatch(reply embeddingReply, model string, count int) (int, error) {
	if !sameEmbeddingModel(reply.Model, model) || len(reply.Embeddings) != count || count == 0 {
		return 0, embeddingFailure("Ollama returned an invalid embedding batch or a different model.", "invalid_embedding_result")
	}
	dimensions := len(reply.Embeddings[0])
	if !validEmbeddingVector(reply.Embeddings[0]) {
		return 0, embeddingFailure("Ollama returned an invalid embedding vector.", "invalid_embedding_result")
	}
	for _, vector := range reply.Embeddings[1:] {
		if len(vector) != dimensions || !validEmbeddingVector(vector) {
			return 0, embeddingFailure("Ollama returned an invalid or inconsistent embedding vector.", "invalid_embedding_result")
		}
	}
	return dimensions, nil
}

func cloneEmbeddingVectors(vectors [][]float32) [][]float32 {
	copy := make([][]float32, len(vectors))
	for i := range vectors {
		copy[i] = append([]float32(nil), vectors[i]...)
	}
	return copy
}
