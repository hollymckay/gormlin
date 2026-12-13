package palace

// whiff_pipeline_finalize.go — Gormlin-native. Step 5½ of the whiff order:
// between the candidate gates and the pack. It ranks every survivor on one
// key (whiff_rank.go), lets the strongest hits pull in the memories they cite
// (graph neighbours), drops what the caller already showed on this topic and
// what is over the run's hit budget (whiff_hit_budget.go), and reports all of
// it on the run's unit.
//
// Archived memories never reach this point from recall (recall_pool.go drops
// them from the stage-2 pool every arm ranks over), and a pulled-in neighbour
// is read here and refused when archived, so an archived memory never takes a
// slot or a byte of the budget.

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jeffpierce/gormlin/internal/diag"
)

const (
	// WhiffSecondaryMaxHits is how much of the payload the secondary
	// databases (sessions, handoff) may fill together: long letters and
	// summaries match many prompts on vocabulary alone.
	WhiffSecondaryMaxHits = 1
	// whiffPullSeeds is how many of the best-ranked hits may pull in the
	// memories they cite, whiffPullPerSeed how many each may pull, and
	// whiffPullDecay how far below its seed a neighbour ranks.
	whiffPullSeeds   = 3
	whiffPullPerSeed = 2
	whiffPullDecay   = 0.9
	whiffPullStage   = "graph_pull_in"
	whiffSkipStage   = "session_habituation"
	whiffBudgetStage = "secondary_budget"
)

// whiffCitation matches a written "<database>:<id>" citation, the Palace's
// citation form; only names the run actually searches are followed.
var whiffCitation = regexp.MustCompile(`\b([A-Za-z0-9][A-Za-z0-9_-]{0,63}):([0-9]{1,12})\b`)

// whiffBudgetReport is what the final order kept and dropped, for the unit.
type whiffBudgetReport struct {
	arms map[WhiffArm]int
	hits WhiffBudget
}

func (b *whiffBudgetReport) countArm(arm WhiffArm) {
	if b.arms == nil {
		b.arms = map[WhiffArm]int{}
	}
	name := arm
	if name == "" {
		name = "unknown"
	}
	b.arms[name]++
}

// finalize returns what the pack shows, in rank order: direct hits ranked on
// one key, then the memories they cite (a pull-in never outranks a direct
// hit), less what the session already showed on this topic, cut to the run's
// hit budget (whiff_hit_budget.go).
func (p *WhiffPipeline) finalize(run *whiffRun, survivors []WhiffCandidate) []WhiffCandidate {
	// Occurrences are shown as their ur-memory before anything is ordered: a
	// repeated lesson ranks and packs as one entry (whiff_occurrence.go).
	survivors = run.promoteOccurrences(survivors)
	run.orderWhiffSurvivors(survivors)
	pulled, seeds := run.pullCited(survivors, p.databases, p.extra)
	run.orderWhiffSurvivors(pulled)
	ranked := make([]WhiffCandidate, 0, len(survivors)+len(pulled))
	for _, candidate := range append(survivors, pulled...) {
		if p.Skip != nil && p.Skip(candidate.Database, candidate.MemoryID) {
			run.budget.hits.DroppedHabituated++
			run.record(WhiffDecision{Stage: whiffSkipStage, Reason: WhiffReasonHabituated, Applied: WhiffAdmissionThreshold()})
			continue
		}
		ranked = append(ranked, candidate)
	}
	return p.selectWhiffBudget(run, ranked, seeds)
}

// pullCited follows the citations of the best-ranked survivors: the stored
// graph edges of the memory (View.OutEdges, which the citation-edge work
// populates) and the "<database>:<id>" references written in its body. A
// neighbour must be in a searched database, present, not archived, not already
// a survivor, and pass the authority stage on its own.
//
// Each class seeds on its own (the routed roles first, then each database a
// profile added, by extra): its whiffPullSeeds best survivors. A pull-in
// belongs to the added database it lands in, else to its seed's class, and
// owners maps each pulled memory to that owner ("" for the routed roles), so
// whiff_hit_budget.go charges it to the class that brought it. A routed
// seed's citation into an added database does not use up the seed's own
// whiffPullPerSeed: without that database it would not have been followed.
func (r *whiffRun) pullCited(survivors []WhiffCandidate, databases []string, extra []string) ([]WhiffCandidate, map[whiffCandidateKey]string) {
	owners := map[whiffCandidateKey]string{}
	have := make(map[whiffCandidateKey]bool, len(survivors))
	for _, c := range survivors {
		have[whiffCandidateKey{database: c.Database, memoryID: c.MemoryID}] = true
	}
	classOf := func(database string) string {
		if slices.Contains(extra, database) {
			return database
		}
		return ""
	}
	var pulled []WhiffCandidate
	for _, class := range append([]string{""}, extra...) {
		seeded := 0
		for _, seed := range survivors {
			if seeded >= whiffPullSeeds {
				break
			}
			if classOf(seed.Database) != class {
				continue
			}
			seeded++
			pulled = r.pullFromSeed(seed, class, databases, classOf, have, owners, pulled)
		}
	}
	return pulled, owners
}

// pullFromSeed follows one seed's citations, at most whiffPullPerSeed per
// owning class.
func (r *whiffRun) pullFromSeed(seed WhiffCandidate, class string, databases []string, classOf func(string) string,
	have map[whiffCandidateKey]bool, owners map[whiffCandidateKey]string, pulled []WhiffCandidate) []WhiffCandidate {
	taken := map[string]int{}
	for _, ref := range r.citedBy(seed, databases) {
		owner := classOf(ref.database)
		if owner == "" {
			owner = class
		}
		if taken[owner] >= whiffPullPerSeed {
			continue
		}
		if have[ref] {
			continue
		}
		view := r.viewFor(ref.database)
		if view == nil {
			continue
		}
		memory, ok := view.Memory(ref.memoryID)
		if !ok || memory.IsArchived {
			continue
		}
		neighbour := WhiffCandidate{Database: ref.database, MemoryID: ref.memoryID, Subject: memory.Subject,
			Body: memory.Content, Score: WhiffAdmissionThreshold(), SegmentIndex: seed.SegmentIndex}
		stage := NewAuthorityWhiffStage([]WhiffCandidate{neighbour}, r.claimsFor(ref.database))
		if decision := stage.Evaluate(&neighbour); !decision.Admit {
			r.record(WhiffDecision{Stage: whiffPullStage, Reason: decision.Reason, Applied: decision.Applied})
			continue
		}
		have[ref] = true
		owners[ref] = owner
		taken[owner]++
		rank := r.ranks[whiffCandidateKey{database: seed.Database, memoryID: seed.MemoryID}]
		rank.score *= whiffPullDecay
		r.ranks[ref] = rank
		r.budget.hits.PulledIn++
		r.record(WhiffDecision{Stage: whiffPullStage, Admit: true, Reason: WhiffReasonAdmittedThreshold, Applied: WhiffAdmissionThreshold()})
		pulled = append(pulled, neighbour)
	}
	return pulled
}

// citedBy lists the seed's neighbours in a stable order: stored out-edges
// first, then written citations in body order.
func (r *whiffRun) citedBy(seed WhiffCandidate, databases []string) []whiffCandidateKey {
	var refs []whiffCandidateKey
	if view := r.viewFor(seed.Database); view != nil {
		for _, edge := range view.OutEdges(seed.MemoryID) {
			refs = append(refs, whiffCandidateKey{database: seed.Database, memoryID: edge.TargetID})
		}
	}
	for _, match := range whiffCitation.FindAllStringSubmatch(seed.Subject+"\n"+seed.Body, -1) {
		id, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil || id <= 0 || !slices.Contains(databases, match[1]) {
			continue
		}
		if match[1] == seed.Database && id == seed.MemoryID {
			continue
		}
		refs = append(refs, whiffCandidateKey{database: match[1], memoryID: id})
	}
	return refs
}

// recordWhiffBudget writes the run's scope, per-arm candidate counts and what
// the budget kept and dropped onto the whiff unit (INFO at unit end), and
// hands the same account to the caller's receipt (WhiffObservation.Budget).
func (p *WhiffPipeline) recordWhiffBudget(unit *diag.Unit, run *whiffRun, observation *WhiffObservation) {
	if unit == nil || run == nil {
		return
	}
	observation.Budget = run.budget.hits
	observation.Candidates = map[string]int{}
	for arm, count := range run.budget.arms {
		unit.Count("candidates."+string(arm), int64(count))
		observation.Candidates[string(arm)] = count
	}
	hits := run.budget.hits
	unit.Set("databases", strings.Join(p.databases, ","))
	unit.Set("secondary_databases", strings.Join(p.secondary, ","))
	unit.Set("extra_databases", strings.Join(p.extra, ","))
	unit.Set("budget_max_hits", hits.MaxHits)
	unit.Set("budget_base_hits", hits.BaseHits)
	unit.Set("budget_pull_in_hits", hits.PullInHits)
	unit.Set("budget_extra_hits_per_database", hits.ExtraHitsPerDatabase)
	unit.Set("budget_secondary_hits", hits.SecondaryHits)
	unit.Set("budget_snippet_runes", whiffBodySnippetMaxRunes)
	unit.Set("admitted", len(observation.Payload.Hits))
	unit.Set("hit_bytes", WhiffHitBytes(observation.Payload))
	unit.Set("pulled_in", hits.PulledIn)
	unit.Set("pulled_in_shown", hits.PulledInShown)
	unit.Set("dropped_habituated", hits.DroppedHabituated)
	unit.Set("dropped_secondary_budget", hits.DroppedSecondaryBudget)
	unit.Set("dropped_extra_budget", hits.DroppedExtraBudget)
	unit.Set("dropped_pull_in_budget", hits.DroppedPullInBudget)
	unit.Set("dropped_over_quota", hits.DroppedOverQuota)
	unit.Set("occurrences_promoted", hits.OccurrencesPromoted)
}

// WhiffHitBytes is what the shown hits weigh: subjects plus snippets.
func WhiffHitBytes(payload WhiffPayload) int {
	bytes := 0
	for _, hit := range payload.Hits {
		bytes += len(hit.Subject) + len(hit.Snippet)
	}
	return bytes
}
