package usage

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// bucketTestView is one attempt whose attribution fills every field bucketFor
// reads into a bucket identity.
func bucketTestView() seam.UsageAttemptView {
	return seam.UsageAttemptView{
		Attribution: seam.UsageAttribution{
			Metadata:        seam.UsageBindingMetadata{VendorID: "openai", AccountLabel: "jeff", BillingLaneID: "api", IntendedClass: "metered-api"},
			SelectedBinding: seam.BindingCoordinate{ModelBindingID: "mb", AccountID: "acct", RouteInstanceID: "route", RouteTypeID: "rt", RouteGeneration: 3, VendorModelID: "gpt-6-luna"},
		},
	}
}

// bucketTestOldKey is the previous per-append identity: a direct json.Marshal
// of the bucket as bucketFor builds it, so Totals are still zero.
func bucketTestOldKey(t *testing.T, b seam.UsageBucket) string {
	t.Helper()
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatalf("marshal %+v: %v", b, err)
	}
	return string(encoded)
}

func bucketTestInt64(n int64) *int64 { return &n }

// Every bucketFor field must still render the exact old JSON identity, or
// grouping and the wire identity would move.
func TestBucketKeyMatchesDirectMarshalForEveryField(t *testing.T) {
	base := bucketTestView()
	variants := []struct {
		name string
		vary func(*seam.UsageAttemptView)
	}{
		{"vendor", func(v *seam.UsageAttemptView) { v.Attribution.Metadata.VendorID = "anthropic" }},
		{"account", func(v *seam.UsageAttemptView) { v.Attribution.SelectedBinding.AccountID = "acct-2" }},
		{"account label", func(v *seam.UsageAttemptView) { v.Attribution.Metadata.AccountLabel = "Sarah" }},
		{"route instance", func(v *seam.UsageAttemptView) { v.Attribution.SelectedBinding.RouteInstanceID = "route-2" }},
		{"route generation", func(v *seam.UsageAttemptView) { v.Attribution.SelectedBinding.RouteGeneration = 4 }},
		{"route type", func(v *seam.UsageAttemptView) { v.Attribution.SelectedBinding.RouteTypeID = "rt-2" }},
		{"model binding", func(v *seam.UsageAttemptView) { v.Attribution.SelectedBinding.ModelBindingID = "mb-2" }},
		{"vendor model", func(v *seam.UsageAttemptView) { v.Attribution.SelectedBinding.VendorModelID = "claude-sonnet" }},
		{"billing lane", func(v *seam.UsageAttemptView) { v.Attribution.Metadata.BillingLaneID = "subscription" }},
		{"intended class", func(v *seam.UsageAttemptView) { v.Attribution.Metadata.IntendedClass = "free" }},
	}
	keys := make(bucketKeys, len(variants))
	for _, variant := range variants {
		v := base
		variant.vary(&v)
		b := bucketFor(v)
		if got, want := keys.key(b), bucketTestOldKey(t, b); got != want {
			t.Fatalf("%s: key %q, want direct marshal %q", variant.name, got, want)
		}
	}
	if len(keys) != len(variants) {
		t.Fatalf("distinct identities shared a key: %d entries for %d variants", len(keys), len(variants))
	}
}

// The optional money and classification pointers are part of the identity even
// though bucketFor leaves them nil.
func TestBucketKeyMatchesDirectMarshalWithOptionalFields(t *testing.T) {
	empty, amount, currency := "", "0.0042", "USD"
	buckets := make([]seam.UsageBucket, 0, 3)
	for _, shape := range [][3]*string{{nil, nil, nil}, {&empty, nil, nil}, {nil, &amount, &currency}} {
		b := bucketFor(bucketTestView())
		b.ObservedBillingClassification, b.MoneyAmount, b.MoneyCurrency = shape[0], shape[1], shape[2]
		buckets = append(buckets, b)
	}
	keys := make(bucketKeys, len(buckets))
	for i, b := range buckets {
		if got, want := keys.key(b), bucketTestOldKey(t, b); got != want {
			t.Fatalf("optional shape %d: key %q, want direct marshal %q", i, got, want)
		}
	}
	if len(keys) != len(buckets) {
		t.Fatalf("optional shapes shared a key: %d entries", len(keys))
	}
}

// Escaped and invalid UTF-8 bytes must keep the same identity as the direct
// marshal, including encoding/json's replacement of each bad byte.
func TestBucketKeyMatchesDirectMarshalAcrossEscapingAndInvalidUTF8(t *testing.T) {
	samples := []string{"plain", `<script>&"`, "tab\tnew\nline", "é漢🙂", "\xff", "a\xffb", "a\xfeb", "\x00\x01"}
	keys := make(bucketKeys, len(samples))
	for _, sample := range samples {
		b := bucketFor(bucketTestView())
		b.AccountLabel = sample
		if got, want := keys.key(b), bucketTestOldKey(t, b); got != want {
			t.Fatalf("sample %q: key %q, want direct marshal %q", sample, got, want)
		}
	}
	if len(keys) != len(samples) {
		t.Fatalf("memo holds %d entries for %d distinct raw buckets", len(keys), len(samples))
	}
}

// Different malformed labels marshal to identical bytes, so they share one
// grouping key; the memo stays bounded by the distinct raw buckets.
func TestBucketKeyCollisionIsPreservedAndBoundedByRawKeys(t *testing.T) {
	first, second := bucketFor(bucketTestView()), bucketFor(bucketTestView())
	first.AccountLabel, second.AccountLabel = "acct-\xff", "acct-\xfe"
	firstJSON, secondJSON := bucketTestOldKey(t, first), bucketTestOldKey(t, second)
	if firstJSON != secondJSON {
		t.Fatalf("malformed labels no longer collide: %q vs %q", firstJSON, secondJSON)
	}
	keys := make(bucketKeys, 2)
	if got, want := keys.key(first), keys.key(second); got != want || got != firstJSON {
		t.Fatalf("collision keys = %q, %q, want %q", got, want, firstJSON)
	}
	if len(keys) != 2 {
		t.Fatalf("memo holds %d entries for two distinct raw buckets", len(keys))
	}
	// The shared string still files both attempts under one bucket.
	var buckets []seam.UsageBucket
	indexes := map[string]int{}
	for _, b := range []seam.UsageBucket{first, second} {
		if err := addBucket(&buckets, indexes, bucketTestView(), b, keys.key(b)); err != nil {
			t.Fatal(err)
		}
	}
	if len(buckets) != 1 || buckets[0].Totals.Attempts != 2 {
		t.Fatalf("buckets = %+v, want one bucket with two attempts", buckets)
	}
}

// Growing a bucket's totals must not change its key or add a memo entry, and
// key() must not write through the caller's totals.
func TestBucketKeyIgnoresTotalsAndMemoizesOneEntry(t *testing.T) {
	view := bucketTestView()
	view.Counters = seam.UsageCounters{InputTokens: bucketTestInt64(7)}
	b := bucketFor(view)
	want := bucketTestOldKey(t, b)
	keys := make(bucketKeys, 1)
	for update := 0; update < 100; update++ {
		grown := b
		grown.Totals.Attempts = update + 1
		grown.Totals.TokenCoverage.InputGapAttempts = update
		if err := addCounters(&grown.Totals.Counters, view.Counters); err != nil {
			t.Fatal(err)
		}
		if got := keys.key(grown); got != want {
			t.Fatalf("update %d: key %q, want %q", update, got, want)
		}
		if grown.Totals.Attempts != update+1 || grown.Totals.Counters.InputTokens == nil || *grown.Totals.Counters.InputTokens != 7 {
			t.Fatalf("key() disturbed the caller's totals: %+v", grown.Totals)
		}
	}
	if len(keys) != 1 {
		t.Fatalf("memo holds %d entries for one raw bucket", len(keys))
	}
}

func TestAddCountersLeavesUnsetFieldsNil(t *testing.T) {
	var dst seam.UsageCounters
	if err := addCounters(&dst, seam.UsageCounters{}); err != nil {
		t.Fatal(err)
	}
	for i, p := range fields(&dst) {
		if *p != nil {
			t.Fatalf("field %d set from an empty source", i)
		}
	}
}

// A zero source still gives each total its own int64, never an alias of the
// source or of another total.
func TestAddCountersOwnsAZeroTotalAndKeepsTotalsIndependent(t *testing.T) {
	src := seam.UsageCounters{ReasoningTokens: bucketTestInt64(0)}
	var first, second seam.UsageCounters
	for _, dst := range []*seam.UsageCounters{&first, &second} {
		if err := addCounters(dst, src); err != nil {
			t.Fatal(err)
		}
	}
	if first.ReasoningTokens == nil || *first.ReasoningTokens != 0 {
		t.Fatalf("a zero source left the total nil: %v", first.ReasoningTokens)
	}
	if first.ReasoningTokens == src.ReasoningTokens || first.ReasoningTokens == second.ReasoningTokens {
		t.Fatal("totals alias the source or each other")
	}
	*src.ReasoningTokens = 9
	if *first.ReasoningTokens != 0 || *second.ReasoningTokens != 0 {
		t.Fatalf("a later source mutation changed a total: %d / %d", *first.ReasoningTokens, *second.ReasoningTokens)
	}
	*first.ReasoningTokens = 5
	if *second.ReasoningTokens != 0 {
		t.Fatalf("a later total mutation changed its sibling: %d", *second.ReasoningTokens)
	}
}

// Each source field lands in its own total, and an in-place second add sums.
func TestAddCountersSumsEachFieldIndependently(t *testing.T) {
	src := seam.UsageCounters{InputTokens: bucketTestInt64(1), OutputTokens: bucketTestInt64(2), CacheReadTokens: bucketTestInt64(4),
		CacheWriteTokens: bucketTestInt64(8), CacheWrite5mTokens: bucketTestInt64(16), CacheWrite1hTokens: bucketTestInt64(32),
		ReasoningTokens: bucketTestInt64(64), TotalTokens: bucketTestInt64(128)}
	want := []int64{2, 4, 8, 16, 32, 64, 128, 256}
	var dst seam.UsageCounters
	for i := 0; i < 2; i++ {
		if err := addCounters(&dst, src); err != nil {
			t.Fatal(err)
		}
	}
	for i, p := range fields(&dst) {
		if *p == nil {
			t.Fatalf("field %d nil, want %d", i, want[i])
		}
		if **p != want[i] {
			t.Fatalf("field %d = %d, want %d", i, **p, want[i])
		}
	}
}

func TestAddCountersRefusesOverflowBeforeAnyWrite(t *testing.T) {
	var dst seam.UsageCounters
	dst.InputTokens = bucketTestInt64(math.MaxInt64)
	dst.OutputTokens = bucketTestInt64(1)
	err := addCounters(&dst, seam.UsageCounters{InputTokens: bucketTestInt64(1), OutputTokens: bucketTestInt64(1)})
	if err == nil || err.Error() != "usage total overflow" {
		t.Fatalf("overflow = %v", err)
	}
	if *dst.InputTokens != math.MaxInt64 || *dst.OutputTokens != 1 {
		t.Fatalf("an overflow wrote a total: %d / %d", *dst.InputTokens, *dst.OutputTokens)
	}
	if err := addCounters(&dst, seam.UsageCounters{InputTokens: bucketTestInt64(0)}); err != nil {
		t.Fatalf("a zero add at the maximum: %v", err)
	}
	if *dst.InputTokens != math.MaxInt64 {
		t.Fatalf("a zero add moved the maximum: %d", *dst.InputTokens)
	}
}

// A late thread tail must still match a bucket whose totals are already
// nonzero when the summary applies coverage: the key is taken with Totals
// zeroed at both ends.
func TestNativeCoverageAppliesToBucketAfterTotalsSet(t *testing.T) {
	started := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	finished := started.Add(time.Minute)
	before := seam.UsageCounters{InputTokens: bucketTestInt64(10), OutputTokens: bucketTestInt64(5)}
	end := seam.UsageCounters{InputTokens: bucketTestInt64(20), OutputTokens: bucketTestInt64(9)}
	v := bucketTestView()
	v.EffectAt = &started
	v.FinishedAt = &finished
	v.Coverage = "complete"
	v.Counters = seam.UsageCounters{InputTokens: bucketTestInt64(10), OutputTokens: bucketTestInt64(4)}
	v.ProviderSession = &seam.ProviderSession{ProviderSessionID: "sess-1"}
	v.LastObservation = &seam.UsageObservation{Scope: "thread_cumulative", Complete: true,
		Counters: seam.UsageCounters{InputTokens: bucketTestInt64(30), OutputTokens: bucketTestInt64(9)}}
	coverage := newNativeTokenCoverage()
	if err := coverage.add(v, &before, &end); err != nil {
		t.Fatal(err)
	}
	if len(coverage.scopes) == 0 {
		t.Fatal("no scope recorded for a qualified attempt")
	}
	b := bucketFor(v)
	b.Totals.Attempts = 1
	if err := addCounters(&b.Totals.Counters, v.Counters); err != nil {
		t.Fatal(err)
	}
	reply := seam.UsageSummaryReply{Buckets: []seam.UsageBucket{b}}
	coverage.apply(&reply)
	if got := reply.Buckets[0].Totals.TokenCoverage; got.InputGapAttempts != 1 || got.OutputGapAttempts != 0 {
		t.Fatalf("bucket coverage = %+v, want one input gap attempt", got)
	}
	if got := reply.Totals.TokenCoverage; got.InputGapAttempts != 1 || got.OutputGapAttempts != 0 {
		t.Fatalf("summary coverage = %+v, want one input gap attempt", got)
	}
}

// With no qualified attempt the summary's own totals stay exactly as built.
func TestNativeCoverageLeavesBucketsAloneWithoutAttempts(t *testing.T) {
	b := bucketFor(bucketTestView())
	b.Totals.Attempts = 3
	b.Totals.TokenCoverage.InputGapAttempts = 2
	reply := seam.UsageSummaryReply{Buckets: []seam.UsageBucket{b}, Totals: seam.UsageTotals{Attempts: 3}}
	newNativeTokenCoverage().apply(&reply)
	if len(reply.Buckets) != 1 || reply.Buckets[0].Totals.Attempts != 3 ||
		reply.Buckets[0].Totals.TokenCoverage.InputGapAttempts != 2 || reply.Totals.Attempts != 3 {
		t.Fatalf("unqualified coverage changed the summary: %+v", reply)
	}
}
