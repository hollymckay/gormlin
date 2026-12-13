package palace

// whiff_hit_budget.go — Gormlin-native. How many hits one whiff may show, and
// which ones, once more databases are searched than the routed roles.
//
// Round 1 kept the flat WhiffMaxHits = 5 for however many databases a turn
// searched, and let cited neighbours compete with direct hits for it. With
// gormlin_bugs added to the prime profile, three relevant gormlin_bugs hits
// outranked prime:363 (a neighbour cited by the top hit prime:412) on Jeff's
// 10:32 'Artifacts looks a little janky' prompt and pushed it out (whiffs
// round 1 review). The rule here, by who brought the hit:
//
//   - the routed roles' direct hits (personal, about, project, shared, and at
//     most WhiffSecondaryMaxHits from sessions/handoff) fill WhiffMaxHits;
//   - the memories those hits cite fill WhiffPullInMaxHits more, ranked after
//     every direct hit, so a pull-in never takes a direct hit's slot;
//   - every database a profile ADDS to its database list brings its own
//     share, filled only by what it brought: WhiffHitsPerExtraDatabase of
//     its direct hits and WhiffPullInMaxHits of the memories they cite.
//
// So adding a database never pushes out anything the routed roles showed
// without it, the cap grows with the databases searched, and
// WhiffMaxHitsCeiling bounds it. Slots one class leaves empty are not lent to
// another: the guarantee above is exactly that no class can take another's.

const (
	// WhiffPullInMaxHits is the routed roles' room for cited neighbours.
	WhiffPullInMaxHits = 2
	// WhiffHitsPerExtraDatabase is what each profile-added database adds to
	// the cap, and the most of the payload that database may fill.
	WhiffHitsPerExtraDatabase = 3
	// WhiffMaxHitsCeiling bounds the cap however many databases are added.
	WhiffMaxHitsCeiling   = 16
	whiffExtraBudgetStage = "extra_database_budget"
	whiffPullBudgetStage  = "pull_in_budget"
	whiffQuotaStage       = "hit_budget"
)

// WhiffBudget is one run's hit budget and what it did, for the turn's receipt.
// It names databases and counts, never memory text.
type WhiffBudget struct {
	MaxHits                int // the cap this run used
	BaseHits               int // the routed roles' direct hits
	PullInHits             int // the routed roles' cited neighbours
	ExtraHitsPerDatabase   int
	SecondaryHits          int
	ExtraDatabases         []string
	DroppedOverQuota       int // routed roles' direct hits ranked past BaseHits
	DroppedPullInBudget    int
	DroppedExtraBudget     int // past an added database's share
	DroppedSecondaryBudget int
	DroppedHabituated      int
	PulledIn               int
	PulledInShown          int
	// OccurrencesPromoted is how many matching occurrences were shown as
	// their ur-memory instead (whiff_occurrence.go).
	OccurrencesPromoted int
}

// whiffHitCap is the run's cap for this many added databases.
func whiffHitCap(extras int) int {
	return min(WhiffMaxHitsCeiling, WhiffMaxHits+WhiffPullInMaxHits+extras*(WhiffHitsPerExtraDatabase+WhiffPullInMaxHits))
}

// selectWhiffBudget keeps, in ranked order (direct hits, then pull-ins), what
// fits each class's share, and counts every drop by its reason. owners maps a
// pulled-in memory to the added database that owns it, or "" for the routed
// roles (whiff_pipeline_finalize.go's pullCited).
func (p *WhiffPipeline) selectWhiffBudget(run *whiffRun, ranked []WhiffCandidate, owners map[whiffCandidateKey]string) []WhiffCandidate {
	budget := &run.budget.hits
	budget.MaxHits, budget.BaseHits, budget.PullInHits = whiffHitCap(len(p.extra)), WhiffMaxHits, WhiffPullInMaxHits
	budget.ExtraHitsPerDatabase, budget.SecondaryHits, budget.ExtraDatabases = WhiffHitsPerExtraDatabase, WhiffSecondaryMaxHits, p.extra
	used := map[string]int{}
	kept := make([]WhiffCandidate, 0, budget.MaxHits)
	drop := func(stage string, counter *int) {
		*counter++
		run.record(WhiffDecision{Stage: stage, Reason: WhiffReasonOverQuota, Applied: WhiffAdmissionThreshold()})
	}
	for _, c := range ranked {
		key := whiffCandidateKey{database: c.Database, memoryID: c.MemoryID}
		owner, pulled := owners[key]
		if !pulled {
			owner = c.Database
		}
		switch {
		case len(kept) >= budget.MaxHits:
			drop(whiffQuotaStage, &budget.DroppedOverQuota)
			continue
		case pulled:
			share := "pulled:" // the routed roles share one pull-in share
			if p.isExtra(owner) {
				share += owner
			}
			if used[share] >= WhiffPullInMaxHits {
				drop(whiffPullBudgetStage, &budget.DroppedPullInBudget)
				continue
			}
			used[share]++
		case p.isExtra(owner):
			if used["extra:"+owner] >= WhiffHitsPerExtraDatabase {
				drop(whiffExtraBudgetStage, &budget.DroppedExtraBudget)
				continue
			}
			used["extra:"+owner]++
		default:
			if p.isSecondary(c.Database) && used["secondary"] >= WhiffSecondaryMaxHits {
				drop(whiffBudgetStage, &budget.DroppedSecondaryBudget)
				continue
			}
			if used["base"] >= WhiffMaxHits {
				drop(whiffQuotaStage, &budget.DroppedOverQuota)
				continue
			}
			if p.isSecondary(c.Database) {
				used["secondary"]++
			}
			used["base"]++
		}
		if pulled {
			budget.PulledInShown++
		}
		kept = append(kept, c)
	}
	return kept
}

func (p *WhiffPipeline) isExtra(database string) bool {
	for _, name := range p.extra {
		if name == database {
			return true
		}
	}
	return false
}

func (p *WhiffPipeline) isSecondary(database string) bool {
	for _, name := range p.secondary {
		if name == database {
			return true
		}
	}
	return false
}
