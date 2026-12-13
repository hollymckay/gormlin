package palace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type semanticCandidate struct {
	memory *Memory
	score  float64
	piece  int
}

// SearchMemories embeds the query once, then scores only the current native
// records in the same model/digest/scheme/dimension cohort.
func (s *Store) SearchMemories(ctx context.Context, in seam.PalaceSemanticQuery) (seam.PalaceSemanticPage, error) {
	if s == nil {
		return seam.PalaceSemanticPage{}, semanticError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetryExplicitPolicyOnly, "The Palace semantic service is unavailable.", "store_unavailable")
	}
	if err := memoryContext(ctx); err != nil {
		return seam.PalaceSemanticPage{}, err
	}
	if err := validSemanticQuery(in); err != nil {
		return seam.PalaceSemanticPage{}, semanticError(seam.CodeProtocolUnqualified, seam.PhaseValidation, seam.RetryNever, "The semantic search request is invalid.", err.Error())
	}
	archive := in.Archive
	if archive == "" {
		archive = "active"
	}
	limit := in.Limit
	if limit == 0 {
		limit = 20
	}
	querySum := sha256.Sum256([]byte(in.Text))
	queryHash := hex.EncodeToString(querySum[:])
	vector, profile, err := s.generateEmbedding(ctx, in.Text)
	if err != nil {
		s.semanticDiagnostic("error", "palace semantic search", "action", "search", "database", in.Database, "input_sha256", queryHash, "input_bytes", len([]byte(in.Text)), "outcome", "failed", "cause", "embedding_request_failed")
		return seam.PalaceSemanticPage{}, err
	}
	if !validEmbeddingVector(vector) || profile.InputScheme != embeddingInputScheme || profile.Model == "" || profile.Dimensions != len(vector) {
		return seam.PalaceSemanticPage{}, semanticError(seam.CodeProviderRejected, seam.PhaseProvider, seam.RetryCauseDependent, "The embedding provider returned an unusable result.", "invalid_embedding_result")
	}
	if err := memoryContext(ctx); err != nil {
		return seam.PalaceSemanticPage{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	engine, err := s.readExistingEngineLocked(in.Database)
	if err != nil {
		return seam.PalaceSemanticPage{}, semanticError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetryExplicitPolicyOnly, "The named Palace database is unavailable.", "snapshot_unavailable")
	}
	eligible, indexed, missing, incompatible := 0, 0, 0, 0
	candidates := make([]semanticCandidate, 0, len(engine.Memories))
	for _, pointer := range engine.Memories {
		if pointer == nil || !archiveMatches(*pointer, string(archive)) {
			continue
		}
		eligible++
		memory := pointer
		if memoryVectorMissing(*memory) {
			missing++
			continue
		}
		if !embeddingCompatible(*memory, profile) {
			incompatible++
			continue
		}
		indexed++
		score, piece := bestPieceCosine(vector, memory)
		if math.IsNaN(score) || math.IsInf(score, 0) {
			incompatible++
			indexed--
			continue
		}
		candidates = append(candidates, semanticCandidate{memory: memory, score: score, piece: piece})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score == candidates[j].score {
			return candidates[i].memory.ID < candidates[j].memory.ID
		}
		return candidates[i].score > candidates[j].score
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	hits := make([]seam.PalaceSemanticHit, 0, len(candidates))
	for _, candidate := range candidates {
		hits = append(hits, seam.PalaceSemanticHit{Memory: s.semanticSummary(*candidate.memory), Score: candidate.score,
			Piece: memoryPieceRange(*candidate.memory, candidate.piece)})
	}
	s.semanticDiagnostic("info", "palace semantic search", "action", "search", "database", in.Database, "input_sha256", queryHash, "input_bytes", len([]byte(in.Text)), "outcome", "completed", "config_revision", profile.ConfigRevision,
		"model", profile.Model, "model_digest", profile.ModelDigest, "dimensions", profile.Dimensions, "eligible", eligible, "indexed", indexed, "missing", missing, "incompatible", incompatible, "hits", len(hits))
	return seam.PalaceSemanticPage{Database: in.Database, Hits: hits, Eligible: eligible, Indexed: indexed,
		Missing: missing, Incompatible: incompatible, Profile: profile, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}, nil
}

func (s *Store) semanticSummary(memory Memory) seam.PalaceMemorySummary {
	return seam.PalaceMemorySummary{ID: memory.ID, Subject: memory.Subject, MemoryType: memory.MemoryType,
		UpdatedAt: memory.UpdatedAt.UTC().Format(time.RFC3339Nano), Archived: memory.IsArchived, Foundational: memory.Foundational,
		WrittenBy: s.writtenBy(memoryWriter(memory))}
}

func archiveMatches(memory Memory, archive string) bool {
	switch archive {
	case "active":
		return !memory.IsArchived
	case "archived":
		return memory.IsArchived
	default:
		return true
	}
}

// embeddingCompatible is the compatibility gate: the stored vector was made by
// the configured model and input scheme, at the dimensions the query vector has.
// A stored digest is readable but never compared: the digest is no longer
// observed, so requiring it would reject every vector written from now on, and
// re-checking it would reject every vector written before (jeff 2026-11-27 14:58).
func embeddingCompatible(memory Memory, profile seam.PalaceEmbeddingProfile) bool {
	return sameEmbeddingModel(memory.EmbedModel, profile.Model) && memory.EmbedModelVersion == embeddingInputScheme &&
		len(memory.Vector) == profile.Dimensions && memoryVectorsComplete(memory)
}

// bestPieceCosine is the highest cosine of query to any of memory's piece
// vectors, and that piece's index; the lowest index wins a tie.
func bestPieceCosine(query []float32, memory *Memory) (float64, int) {
	best, at := cosine(query, memory.Vector), 0
	for i, v := range memory.PieceVectors {
		if score := cosine(query, v); score > best {
			best, at = score, i+1
		}
	}
	return best, at
}

func cosine(left, right []float32) float64 {
	var dot, leftNorm, rightNorm float64
	for i := range left {
		a, b := float64(left[i]), float64(right[i])
		dot += a * b
		leftNorm += a * a
		rightNorm += b * b
	}
	return dot / math.Sqrt(leftNorm*rightNorm)
}
