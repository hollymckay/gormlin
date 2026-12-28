package usage

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type tokenRange struct{ start, end int64 }
type counterRanges struct{ counted, late []tokenRange }
type nativeAxis struct {
	Conversation, Account, Route, RouteType, Binding, Model, Mode, CredentialSource, Session, Lane string
}
type tokenScope struct{ kind, group, bucket string }
type nativeTokenCoverage struct {
	scopes map[tokenScope]map[nativeAxis]*[2]counterRanges
	// keys memoizes one identity per distinct raw bucket, so a scope token costs
	// no per-attempt marshal and equal identities still share one scope.
	keys bucketKeys
}

func newNativeTokenCoverage() *nativeTokenCoverage {
	return &nativeTokenCoverage{
		scopes: make(map[tokenScope]map[nativeAxis]*[2]counterRanges),
		keys:   make(bucketKeys),
	}
}

// Accounting remains frozen. Compare the late cumulative tail against ranges
// already included in this exact displayed scope, not just its old attempt.
// A successor subtracting the frozen old baseline may already count that tail.
func (p *nativeTokenCoverage) add(v seam.UsageAttemptView, before, end *seam.UsageCounters) error {
	o := v.LastObservation
	if v.EffectAt == nil || o == nil || o.Scope != "thread_cumulative" ||
		v.ProviderSession == nil || v.ProviderSession.ProviderSessionID == "" || before == nil || end == nil {
		return nil
	}
	a, b := v.Attribution, v.Attribution.SelectedBinding
	axis := nativeAxis{string(a.ConversationID), string(b.AccountID), string(b.RouteInstanceID), string(b.RouteTypeID),
		string(b.ModelBindingID), b.VendorModelID, string(b.ExecutionMode), a.CredentialSource,
		v.ProviderSession.ProviderSessionID, a.Metadata.BillingLaneID}
	inputGap, outputGap := tokenCounterGaps(v)
	baseGaps := [2]bool{inputGap, outputGap}
	starts, ends := [2]*int64{before.InputTokens, before.OutputTokens}, [2]*int64{end.InputTokens, end.OutputTokens}
	counts := [2]*int64{v.Counters.InputTokens, v.Counters.OutputTokens}
	latest := [2]*int64{o.Counters.InputTokens, o.Counters.OutputTokens}
	var record [2]counterRanges
	for i := range record {
		start, stop, count := starts[i], ends[i], counts[i]
		if start == nil || stop == nil || count == nil || *start < 0 || *stop < *start || *stop-*start != *count {
			continue // This counter has no qualified attributed interval.
		}
		record[i].counted = []tokenRange{{*start, *stop}}
		if !baseGaps[i] && v.FinishedAt != nil && o.Complete && latest[i] != nil && *latest[i] > *stop {
			record[i].late = []tokenRange{{*stop, *latest[i]}}
		}
	}
	bucket := p.keys.key(bucketFor(v))
	scopes := []tokenScope{{}, {kind: "bucket", bucket: bucket}}
	for _, group := range []struct{ kind, id string }{
		{"provider", a.Metadata.VendorID}, {"agent", string(a.StandingAgentID)},
		{"session", string(a.ConversationID)}, {"lane", a.Metadata.IntendedClass},
	} {
		scopes = append(scopes, tokenScope{kind: group.kind, group: group.id}, tokenScope{kind: group.kind, group: group.id, bucket: bucket})
	}
	for _, scope := range scopes {
		axes := p.scopes[scope]
		if axes == nil {
			axes = make(map[nativeAxis]*[2]counterRanges)
			p.scopes[scope] = axes
		}
		ranges := axes[axis]
		if ranges == nil {
			ranges = new([2]counterRanges)
			axes[axis] = ranges
		}
		for i := range record {
			ranges[i].counted = append(ranges[i].counted, record[i].counted...)
			ranges[i].late = append(ranges[i].late, record[i].late...)
		}
	}
	return nil
}

func (p *nativeTokenCoverage) apply(reply *seam.UsageSummaryReply) {
	if len(p.scopes) == 0 {
		return // No attempt qualified for coverage, so no scope has counters to apply.
	}
	p.applyScope(tokenScope{}, &reply.Totals)
	for i := range reply.Buckets {
		b := &reply.Buckets[i]
		p.applyScope(tokenScope{kind: "bucket", bucket: p.keys.key(*b)}, &b.Totals)
	}
	for _, groups := range []struct {
		kind string
		list []seam.UsageGroup
	}{{"provider", reply.Providers}, {"agent", reply.Agents}, {"session", reply.Sessions}, {"lane", reply.Lanes}} {
		for i := range groups.list {
			group := &groups.list[i]
			p.applyScope(tokenScope{kind: groups.kind, group: group.ID}, &group.Totals)
			for j := range group.Buckets {
				bucket := &group.Buckets[j]
				p.applyScope(tokenScope{kind: groups.kind, group: group.ID, bucket: p.keys.key(*bucket)}, &bucket.Totals)
			}
		}
	}
}

func (p *nativeTokenCoverage) applyScope(scope tokenScope, totals *seam.UsageTotals) {
	for _, counters := range p.scopes[scope] {
		for i, counter := range counters {
			if len(counter.late) == 0 {
				continue
			}
			covered := mergedTokenRanges(counter.counted)
			for _, late := range counter.late {
				index := sort.Search(len(covered), func(j int) bool { return covered[j].end >= late.start })
				if index < len(covered) && covered[index].start <= late.start && covered[index].end >= late.end {
					continue
				}
				if i == 0 {
					totals.TokenCoverage.InputGapAttempts++
				} else {
					totals.TokenCoverage.OutputGapAttempts++
				}
			}
		}
	}
}

func mergedTokenRanges(ranges []tokenRange) []tokenRange {
	sort.Slice(ranges, func(i, j int) bool {
		return ranges[i].start < ranges[j].start || (ranges[i].start == ranges[j].start && ranges[i].end < ranges[j].end)
	})
	merged := make([]tokenRange, 0, len(ranges))
	for _, next := range ranges {
		last := len(merged) - 1
		if last >= 0 && next.start <= merged[last].end {
			if next.end > merged[last].end {
				merged[last].end = next.end
			}
		} else {
			merged = append(merged, next)
		}
	}
	return merged
}
