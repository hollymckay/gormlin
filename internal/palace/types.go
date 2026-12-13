// Package palace owns the private local memory store. It intentionally does
// not import the operational store or expose its snapshot types elsewhere.
package palace

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// EmbeddingConfig is the runtime profile read from the single config
// authority. The clean-room store records it for future embedding work; it
// never turns a settings save into a network call or a vector rewrite.
type EmbeddingConfig struct {
	Revision                    uint64
	OllamaURL, Model, KeepAlive string
	TimeoutSeconds              int
	// AccountID selects a provider account as the embedder (OpenAI format,
	// seam.PalaceRemoteEmbedder); empty is the local Ollama at OllamaURL.
	AccountID string
	// ContextTokens is the context window; 0 is the model's own maximum.
	ContextTokens int
}

// Memory matches the durable Palace memory record, including fields needed to
// read existing earlier gob snapshots without dropping their metadata.
type Memory struct {
	ID                           int64
	CreatedAt, UpdatedAt         time.Time
	InstanceID                   string
	Project                      []string
	MemoryType, Subject, Content string
	Keywords, Tags               []string
	Foundational, IsArchived     bool
	AccessCount                  int64
	LastAccessed                 time.Time
	Vector                       []float32
	// PieceVectors are the vectors of pieces 2..n of a memory embedded as
	// several pieces (embedding_pieces.go); Vector is piece 1's. nil for a
	// memory that is one piece. Additive gob field: older snapshots decode nil.
	PieceVectors                                    [][]float32
	SourceType, SourceContext, SourceSessionID      string
	ExpiresAt                                       *time.Time
	Private                                         bool
	AllowedInstances                                []string
	EmbedModel, EmbedModelVersion, EmbedModelDigest string
	// CreatedBy and UpdatedBy record who wrote the record.
	// nil is a legacy row,
	// read as "writer not recorded" and never backfilled. Create sets both; an
	// edit sets UpdatedBy and keeps CreatedBy. Embedding and index workers never
	// touch either. Additive gob fields: an older snapshot decodes them as nil.
	CreatedBy, UpdatedBy *seam.WriterStamp
}

// EdgeClass is the storage semantics of one graph row. The constants are
// declared here once and imported by every graph, citation, similarity and
// authority leaf, so no file carries an EdgeClass literal again.
//
// The numbers match the earlier table exactly (semantic 1 through suggestion
// 4), which is what lets an earlier .bin/.gob row be classified on read instead
// of migrated. The zero value is the unclassified legacy row the
// graph query already names: it is never a writable claim and never a new
// class. Only EdgeClassSemantic carries an authored claim; citation and
// similarity rows are rebuildable derived state.
type EdgeClass int

const (
	EdgeClassUnclassified EdgeClass = 0
	EdgeClassSemantic     EdgeClass = 1
	EdgeClassCitation     EdgeClass = 2
	EdgeClassSimilarity   EdgeClass = 3
	EdgeClassSuggestion   EdgeClass = 4
)

// RelationType names one stored relation. Edge.RelationType stays a plain
// string, so the alias documents the vocabulary without changing a single
// durable byte or gob field type.
//
// This is the frozen v1 table's vocabulary and nothing more.
// The policy rows that go with these names (direction, inverse, symmetry,
// classification, active-versus-gated status) are crosslink's read-only frozen
// copy, and a byte-owning registry is a later amendment. The
// first four are the core types indexing and ranking already read; the rest are
// registered so a caller naming one gets a gated answer, not an unknown one.
type RelationType = string

const (
	RelationRelatesTo    RelationType = "relates_to"
	RelationSupersedes   RelationType = "supersedes"
	RelationDerivedFrom  RelationType = "derived_from"
	RelationReferences   RelationType = "references"
	RelationAmends       RelationType = "amends"
	RelationContradicts  RelationType = "contradicts"
	RelationDuplicateOf  RelationType = "duplicate_of"
	RelationOccurrenceOf RelationType = "occurrence_of"
	RelationImplements   RelationType = "implements"
	RelationDependsOn    RelationType = "depends_on"
	RelationResolves     RelationType = "resolves"
	RelationCausedBy     RelationType = "caused_by"
	RelationPartOf       RelationType = "part_of"
)

// EdgeDirection is the traversal direction of one graph row, always relative
// to the node being expanded or queried. Declared here once beside EdgeClass
// and RelationType, by the Store owner, for the same reason as those
// two: it is shared graph vocabulary that the crosslink owner's walk
// and expansion policy and the authority owner's path receipts all read, and a
// second copy in any of them would be a second vocabulary.
//
// PORT NOTE: the earlier implementation declares this type in
// its graph_semantic_read.go, which is not ported in v1
// (graph read and traversal is already owned by graph_query.go). Nothing else
// lands EdgeDirection, while three ported crosslink/authority files require
// it. The two values are byte-identical to the strings graph_query.go already
// validates on the wire ("outgoing", "incoming"; graph_query.go's third wire
// value "both" is a query fan-out option, not a row direction, and stays a
// plain string there), so this is one vocabulary, not two. Placement follows
// the same pattern as EdgeClass and RelationType.
type EdgeDirection string

const (
	EdgeDirectionOutgoing EdgeDirection = "outgoing"
	EdgeDirectionIncoming EdgeDirection = "incoming"
)

type Edge struct {
	SourceID, TargetID int64
	RelationType       string
	Class              EdgeClass
	Strength           float64
	CreatedAt          time.Time
	CreatedBy          string
	Bidirectional      bool
	Metadata           map[string]interface{}
	// AuthoredBy records who wrote this row.
	// CreatedBy above is the legacy classification tag ('auto',
	// 'auto-ref', 'palace.graph.mutate') and is never reused for a writer.
	AuthoredBy *seam.WriterStamp
}

type DatabaseMeta struct {
	Name, Description string
	CreatedAt         time.Time
}

type snapshotData struct {
	Name                 string
	PersistenceLineageID string
	AppliedWALSequence   uint64
	Memories             map[int64]*Memory
	NextID               int64
	GraphRevision        uint64
	OutEdges             map[int64][]*Edge
	InEdges              map[int64][]*Edge
	BrowserImports       map[string]browserAnswerImport
	InstructionSnapshots map[string]instructionSnapshot
	EmbeddingReceipts    map[string]semanticEmbeddingReceipt
	AutoEmbeds           map[int64]autoEmbedJob
	IndexRuns            map[string]indexRun
	// Snapshots saved before 2026-11-25 also carry IndexReceipts and
	// IndexControlReplay (the old index command ledger); gob skips both on
	// decode and the next save drops them.
	GraphReceipts map[string]graphMutationReceipt
}

type graphMutationReceipt struct {
	CommandID, Database, Action, RelationType string
	SourceID, TargetID, Added, Removed        int64
	Bidirectional                             bool
	GraphRevision                             uint64
	SavedAt                                   string
	// Writer is recorded provenance (who wrote the entry) and the receipt's key
	// encoding. Nothing refuses or branches on it.
	Writer *seam.WriterStamp
}

// browserAnswerImport is Palace-private provenance. Its exported fields are
// intentional: encoding/gob ignores unexported fields even in a private type.
type browserAnswerImport struct {
	PrincipalID, ConversationID, OperationID, MessageID string
	SourceKey, PayloadDigest, ObservedURL               string
	MemoryID                                            int64
	ReceiptID, SavedAt, VerifiedAt                      string
}

// instructionSnapshot is Palace-private immutable content selected by an
// operator. The map key and Digest are the same content address; the digest
// itself is excluded from the hash input.
type instructionSnapshot struct {
	Database, SourceUpdatedAt, Subject, Content string
	MemoryID                                    int64
	Digest                                      string
}

// memoryMutationReceipt is Palace-native idempotency state. It intentionally
// stores the resulting private record so a replay remains exact after reopen.
type memoryMutationReceipt struct {
	CommandID, Database, Action, SavedAt string
	Memory                               Memory
	// Writer is the stamp of the command (the saver or the deleter). nil marks
	// a receipt stored before writer tracking.
	Writer *seam.WriterStamp
	// ReplacedUpdatedAt is the stored version the command overwrote ("" for a create).
	ReplacedUpdatedAt string
}

type catalogSnapshot struct {
	Databases       map[string]*DatabaseMeta
	DefaultDatabase string
	// PalaceProfiles is the Palace-native routing registry. These additive gob
	// fields preserve older catalogs; initialization is separate from an empty
	// profile list so startup can migrate an existing config projection once.
	PalaceProfilesInitialized bool
	PalaceProfileRevision     uint64
	PalaceProfiles            []seam.PalaceProfile
	// The four fields below are the crosslink surface's durable bytes, additive
	// on Gormlin's own catalog file `_gormlin-meta.gob` — the one file the backup set
	// already names — rather than a new file. Gob leaves an
	// older file's absent fields at zero and crosslink_store.go normalizes that
	// to empty state at revision 0; nothing is ever backfilled. The crosslink
	// revision lives here and never on a database's Generation, and
	// the earlier `_meta.gob` is never written.
	//
	CrossEdges        []*CrossDBEdge
	NextCrossID       int64
	CrosslinkRevision uint64
	// Historical receipts retain the original gob shape; new results use a
	// separate pair-scoped key and an exact rendered-result snapshot.
	CrossReceipts     map[string]crosslinkMutationReceipt
	CrosslinkReplayV2 map[crosslinkReplayKey]crosslinkReplayRecord
	// CitationPending lists sources whose citation crosslinks have not landed
	// yet, so a restart resumes their retry (citation_edges_retry.go).
	CitationPending []citationPendingRow
	// CitationCleanAt is the citation clean point: every memory write before
	// it has its citation crosslinks landed or listed in CitationPending. Open
	// re-plans the sources written since (citation_edges_sweep.go).
	CitationCleanAt time.Time
}
