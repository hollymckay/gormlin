package palace

// whiff_occurrence.go — Gormlin-native. Occurrence promotion for the whiff
// order, called at the top of finalize (whiff_pipeline_finalize.go) before the
// survivors are ranked and packed.
//
// ONE relation, occurrence_of, and what it means for the whiff: a memory that
// is one more occurrence of the same lesson points at its ur-memory (edge
// source = the occurrence, target = the ur-memory). The occurrence STAYS a
// search matcher — it carries different vocabulary, so more of them means more
// chances to match — but when it qualifies, the whiff shows the ur-memory
// instead, with MatchedVia naming the occurrences that matched. The ur-memory
// ranks higher the more recent occurrences point at it, so a lesson repeated
// seven times stops losing the five-slot race to a one-off memory.
//
// This is deliberately NOT duplicate_of. duplicate_of is exclusionary: a
// duplicate whose canonical is not itself a candidate yields ZERO records
// (whiff_authority_resolve.go), which is the opposite of what a repeated
// lesson needs. occurrence_of is neutral and promotive, and it never removes
// the occurrence from the search pool.
//
// One hop only: a promoted ur-memory's own occurrence_of out-edges are not
// followed. An occurrence that is itself the survivor of another occurrence
// gets the ordinary treatment (it was admitted as itself), but a ur-memory
// reached by promotion is not re-promoted.

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	// whiffOccurrenceStep is what one live occurrence adds to the ur-memory's
	// rank: 1 + step * sum(per-occurrence recency), where each occurrence
	// contributes 1/sqrt(1 + ageDays/whiffOccurrenceDecayDays). The cap keeps
	// a much-repeated lesson from swamping unrelated evidence.
	whiffOccurrenceStep      = 0.25
	whiffOccurrenceCap       = 3.0
	whiffOccurrenceDecayDays = 7.0
)

// whiffOccurrenceSource is one occurrence that matched in its own right and
// was shown as its ur-memory.
type whiffOccurrenceSource struct {
	key  whiffCandidateKey
	rank float64
}

// whiffOccurrenceEntry is one survivor after promotion: the memory the whiff
// shows (the ur-memory when promoted, else the candidate itself), every
// occurrence that matched it, and the best rank evidence any of them carried.
type whiffOccurrenceEntry struct {
	candidate WhiffCandidate
	sources   []whiffOccurrenceSource
	bestRank  float64
}

// promoteOccurrences replaces every survivor that is a stored occurrence with
// the ur-memory it points at. The ur-memory has to pass the authority gate on
// its own; a ur-memory already present as a survivor is merged into one entry;
// several occurrences of one ur-memory collapse into one. Survivor order is
// otherwise unchanged, and the run's rank table is rewritten for every
// promoted entry before finalize sorts them.
func (r *whiffRun) promoteOccurrences(survivors []WhiffCandidate) []WhiffCandidate {
	if r == nil || r.set == nil || len(survivors) == 0 {
		return survivors
	}
	entries := make(map[whiffCandidateKey]*whiffOccurrenceEntry, len(survivors))
	order := make([]whiffCandidateKey, 0, len(survivors))
	for _, candidate := range survivors {
		replacements := r.occurrenceReplacements(candidate)
		if len(replacements) == 0 {
			r.addOccurrenceEntry(entries, &order, candidate, nil, r.rankOf(candidate))
			continue
		}
		source := whiffOccurrenceSource{
			key:  whiffCandidateKey{database: candidate.Database, memoryID: candidate.MemoryID},
			rank: r.rankOf(candidate),
		}
		for _, replacement := range replacements {
			r.addOccurrenceEntry(entries, &order, replacement, []whiffOccurrenceSource{source}, source.rank)
		}
	}
	promoted := make([]WhiffCandidate, 0, len(order))
	for _, key := range order {
		entry := entries[key]
		entry.candidate.MatchedVia = occurrenceMatchedVia(entry.sources)
		promoted = append(promoted, entry.candidate)
		r.rankOccurrenceEntry(entry)
	}
	return promoted
}

// occurrenceReplacements is the ur-memories one survivor is shown as. An
// absent or archived ur-memory, or one the authority gate refuses, leaves the
// survivor exactly as it was and says why at DEBUG.
func (r *whiffRun) occurrenceReplacements(candidate WhiffCandidate) []WhiffCandidate {
	view := r.viewFor(candidate.Database)
	if view == nil {
		return nil
	}
	var replacements []WhiffCandidate
	seen := map[int64]bool{}
	for _, edge := range view.OutEdges(candidate.MemoryID) {
		if edge.RelationType != RelationOccurrenceOf || edge.Class != EdgeClassSemantic || seen[edge.TargetID] {
			continue
		}
		seen[edge.TargetID] = true
		ur, ok := view.Memory(edge.TargetID)
		if !ok {
			r.logOccurrenceKept(candidate, edge.TargetID, "ur_missing")
			continue
		}
		if ur.IsArchived {
			r.logOccurrenceKept(candidate, edge.TargetID, "ur_archived")
			continue
		}
		// The ur-memory is shown as the occurrence would have been: same score,
		// arm and match list, so a hit that already earned its slot keeps it.
		replacement := WhiffCandidate{Database: candidate.Database, MemoryID: ur.ID, Subject: ur.Subject, Body: ur.Content,
			Score: candidate.Score, Arm: candidate.Arm, MatchedFields: candidate.MatchedFields,
			ExactAnchor: candidate.ExactAnchor, SegmentIndex: candidate.SegmentIndex}
		stage := NewAuthorityWhiffStage([]WhiffCandidate{replacement}, r.claimsFor(candidate.Database))
		if decision := stage.Evaluate(&replacement); !decision.Admit {
			r.logOccurrenceKept(candidate, edge.TargetID, "authority:"+string(decision.Reason))
			continue
		}
		replacements = append(replacements, replacement)
	}
	return replacements
}

// addOccurrenceEntry inserts one shown memory, merging evidence when the same
// memory is reached twice. The better-ranked contributor supplies the
// provenance fields the hit is shown with.
func (r *whiffRun) addOccurrenceEntry(entries map[whiffCandidateKey]*whiffOccurrenceEntry, order *[]whiffCandidateKey,
	candidate WhiffCandidate, sources []whiffOccurrenceSource, rank float64) {
	key := whiffCandidateKey{database: candidate.Database, memoryID: candidate.MemoryID}
	entry, seen := entries[key]
	if !seen {
		entry = &whiffOccurrenceEntry{candidate: candidate, bestRank: rank}
		entries[key] = entry
		*order = append(*order, key)
	} else if rank > entry.bestRank {
		entry.bestRank = rank
		entry.candidate.Score = candidate.Score
		entry.candidate.Arm = candidate.Arm
		entry.candidate.MatchedFields = candidate.MatchedFields
		entry.candidate.ExactAnchor = candidate.ExactAnchor
		entry.candidate.SegmentIndex = candidate.SegmentIndex
	}
	for _, source := range sources {
		entry.sources = addOccurrenceSource(entry.sources, source)
	}
}

// addOccurrenceSource records one matching occurrence once, best rank first.
func addOccurrenceSource(sources []whiffOccurrenceSource, source whiffOccurrenceSource) []whiffOccurrenceSource {
	for _, existing := range sources {
		if existing.key == source.key {
			return sources
		}
	}
	sources = append(sources, source)
	sort.SliceStable(sources, func(i, j int) bool { return sources[i].rank > sources[j].rank })
	return sources
}

// occurrenceMatchedVia renders the occurrences that matched, best rank first,
// as the comma-joined "<db>:<id>" evidence the hit is shown with. Empty when
// the memory matched on its own.
func occurrenceMatchedVia(sources []whiffOccurrenceSource) string {
	if len(sources) == 0 {
		return ""
	}
	refs := make([]string, 0, len(sources))
	for _, source := range sources {
		refs = append(refs, source.key.database+":"+strconv.FormatInt(source.key.memoryID, 10))
	}
	return strings.Join(refs, ",")
}

// rankOccurrenceEntry rewrites one shown memory's rank from the best evidence
// any contributor carried, times the weight its incoming occurrences give it.
// A memory with no occurrences keeps its own evidence and weight 1.
func (r *whiffRun) rankOccurrenceEntry(entry *whiffOccurrenceEntry) {
	if r == nil {
		return
	}
	key := whiffCandidateKey{database: entry.candidate.Database, memoryID: entry.candidate.MemoryID}
	best, ok := r.ranks[key]
	for _, source := range entry.sources {
		if evidence, seen := r.ranks[source.key]; seen && (!ok || evidence.score > best.score) {
			best, ok = evidence, true
		}
	}
	if !ok {
		return
	}
	if r.ranks == nil {
		r.ranks = map[whiffCandidateKey]whiffRankEvidence{}
	}
	weight, occurrences := r.occurrenceWeight(key.database, key.memoryID)
	before := best.score
	best.score = before * weight
	r.ranks[key] = best
	if len(entry.sources) == 0 {
		return
	}
	r.budget.hits.OccurrencesPromoted += len(entry.sources)
	for _, source := range entry.sources {
		r.log.Debug("whiff_occurrence_promoted", "module", string(seam.ModulePalaceToolFace),
			"db", key.database, "occurrence_id", source.key.memoryID, "ur_id", key.memoryID,
			"occurrences", occurrences, "weight", weight, "rank_before", before, "rank_after", best.score)
	}
}

// occurrenceWeight is how much a ur-memory's rank is lifted by the occurrences
// that point at it: 1 + whiffOccurrenceStep * sum(recency), capped at
// whiffOccurrenceCap. Each live occurrence contributes 1/sqrt(1 + ageDays/7)
// of the SOURCE memory's own age (the edge's creation when the memory carries
// no time), so a fresh occurrence counts fully and an old one fades. It
// returns the number of occurrences it used, for the receipt.
func (r *whiffRun) occurrenceWeight(database string, urID int64) (float64, int) {
	view := r.viewFor(database)
	if view == nil {
		return 1, 0
	}
	now := r.now()
	sum, used := 0.0, 0
	for _, edge := range view.InEdges(urID) {
		if edge.RelationType != RelationOccurrenceOf || edge.Class != EdgeClassSemantic {
			continue
		}
		source, ok := view.Memory(edge.SourceID)
		if !ok || source.IsArchived {
			continue
		}
		created := source.CreatedAt
		if created.IsZero() {
			created = edge.CreatedAt
		}
		ageDays := now.Sub(created).Hours() / 24
		if ageDays < 0 {
			ageDays = 0
		}
		sum += 1 / math.Sqrt(1+ageDays/whiffOccurrenceDecayDays)
		used++
	}
	return math.Min(whiffOccurrenceCap, 1+whiffOccurrenceStep*sum), used
}

// whiffClock is the run's now. Nil means time.Now. A test pins it so an occurrence's age is not the wall clock's.
type whiffClock func() time.Time

func (r *whiffRun) now() time.Time {
	if r.clock != nil {
		return r.clock()
	}
	return time.Now()
}

func (r *whiffRun) logOccurrenceKept(candidate WhiffCandidate, urID int64, cause string) {
	if r.log == nil {
		return
	}
	r.log.Debug("whiff_occurrence_kept", "module", string(seam.ModulePalaceToolFace),
		"db", candidate.Database, "occurrence_id", candidate.MemoryID, "ur_id", urID, "cause", cause)
}
