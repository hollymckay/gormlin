package seam

import "context"

// PalaceMemoryMaxContentBytes matches the retained Browser answer import bound.
// JSON may encode one content byte as a six-byte escape. The allowance includes
// bounded metadata and envelope fields, not additional content capacity.
const PalaceMemoryMaxContentBytes = 8 << 20
const PalaceMemoryMaxJSONBytes = 6*PalaceMemoryMaxContentBytes + (512 << 10)

// PalaceMemoryService is the shared operator/tool face of the native Palace owner.
type PalaceMemoryService interface {
	QueryMemories(context.Context, PalaceMemoryQuery) (PalaceMemoryPage, error)
	ReadMemory(context.Context, string, int64) (PalaceMemory, error)
	MutateMemory(context.Context, PalaceMemoryMutation) (PalaceMemoryReceipt, error)
}

type PalaceMemoryQuery struct {
	Database string        `json:"database"`
	Text     string        `json:"text"`
	Archive  PalaceArchive `json:"archive"`
	Offset   int           `json:"offset"`
	Limit    int           `json:"limit"`
}

type PalaceMemorySummary struct {
	ID           int64  `json:"id"`
	Subject      string `json:"subject"`
	MemoryType   string `json:"memory_type"`
	UpdatedAt    string `json:"updated_at"`
	Archived     bool   `json:"archived"`
	Foundational bool   `json:"foundational"`
	// WrittenBy is output provenance (the last writer); never part of a request.
	WrittenBy *WrittenBy `json:"written_by,omitempty"`
}

type PalaceMemoryPage struct {
	Database string                `json:"database"`
	Memories []PalaceMemorySummary `json:"memories"`
	Total    int                   `json:"total"`
	Offset   int                   `json:"offset"`
	Limit    int                   `json:"limit"`
}

// PalaceMemoryMutation always lands on the stored entry as it is now; there is
// no version precondition. The receipt names the version it replaced.
type PalaceMemoryMutation struct {
	CommandID string             `json:"command_id"`
	Database  string             `json:"database"`
	Action    PalaceMemoryAction `json:"action"`
	Memory    PalaceMemory       `json:"memory"`
	Edits     []PalaceMemoryEdit `json:"edits,omitempty"`
	// KeepContent (save with Memory.ID > 0 only): Memory.Content was omitted by
	// the caller, so the stored content is kept exactly. Never written as empty.
	KeepContent bool `json:"keep_content,omitempty"`
	// KeepKeywords, KeepTags and KeepFoundational (save with Memory.ID > 0 only):
	// the caller omitted that field, so the stored value is kept. False (the
	// zero value, every other caller) replaces it with Memory.*, as before.
	KeepKeywords     bool `json:"keep_keywords,omitempty"`
	KeepTags         bool `json:"keep_tags,omitempty"`
	KeepFoundational bool `json:"keep_foundational,omitempty"`
}

// PalaceMemoryEdit replaces one exact search span; nil Replace deletes it.
type PalaceMemoryEdit struct {
	Search  string  `json:"search"`
	Replace *string `json:"replace,omitempty"`
}

type PalaceMemoryReceipt struct {
	CommandID string             `json:"command_id"`
	Database  string             `json:"database"`
	Action    PalaceMemoryAction `json:"action"`
	Memory    PalaceMemory       `json:"memory"`
	SavedAt   string             `json:"saved_at"`
	// ReplacedUpdatedAt is the updated_at of the stored version this save or
	// delete overwrote; empty for a new memory.
	ReplacedUpdatedAt string               `json:"replaced_updated_at,omitempty"`
	EmbeddingState    PalaceEmbeddingState `json:"embedding_state"`
	EmbeddingCause    string               `json:"embedding_cause,omitempty"`
	// WrittenBy is who issued this command (the saver or the deleter). A replay
	// carries the ORIGINAL stamp. Output provenance, never part of a request.
	WrittenBy *WrittenBy `json:"written_by,omitempty"`
	// CitationEdges is what this write did to the stored citation edges of
	// the memory it wrote or deleted (palace_citation_edges.go).
	CitationEdges *PalaceCitationEdgeOutcome `json:"citation_edges,omitempty"`
	// Occurrence is the save-time occurrence check's outcome for a NEW memory
	// (a save that carried no memory id); nil on every other mutation. Linked
	// means an occurrence_of edge was written to a named existing memory;
	// suggested means Possible names memories the saver may link by hand;
	// none means nothing matched; unavailable means the check itself could
	// not run, and the save still succeeded.
	Occurrence *PalaceOccurrenceOutcome `json:"occurrence,omitempty"`
}

// PalaceOccurrenceOutcome is what the save-time occurrence check decided about
// a newly saved memory. It is a receipt field only: nothing a caller sends is
// read from it.
type PalaceOccurrenceOutcome struct {
	// Outcome is one of linked, suggested, none or unavailable.
	Outcome string `json:"outcome"`
	// LinkedTo is the existing memory an occurrence_of edge was written to
	// (linked only).
	LinkedTo *PalaceOccurrenceCandidate `json:"linked_to,omitempty"`
	// Possible names up to three memories the saver may link by hand
	// (suggested only).
	Possible []PalaceOccurrenceCandidate `json:"possible,omitempty"`
	// Cause is the short typed reason the check was unavailable; never content
	// (unavailable only).
	Cause string `json:"cause,omitempty"`
}

// PalaceOccurrenceCandidate is one existing memory a new memory may be another
// occurrence of, with the evidence the retrieval arms gave for it. Lexical is
// the keyword arm having matched; DenseCosine is the meaning arm's raw cosine.
type PalaceOccurrenceCandidate struct {
	MemoryID    int64   `json:"memory_id"`
	Subject     string  `json:"subject,omitempty"`
	MemoryType  string  `json:"memory_type,omitempty"`
	Lexical     bool    `json:"lexical,omitempty"`
	DenseCosine float64 `json:"dense_cosine,omitempty"`
}
