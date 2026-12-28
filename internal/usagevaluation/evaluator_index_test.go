package usagevaluation

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The two fakes are deliberately narrow. The pricing fake answers only the
// retained-estimate bulk read, so any other price decision surfaces as a
// recorded unexpected call instead of a silently invented estimate. The usage
// fake can be armed to fail, proving a captured valuation never re-reads usage.
var (
	errUnexpectedPricingRead = errors.New("unexpected pricing read")
	errUnexpectedUsageRead   = errors.New("unexpected usage read")
)

const (
	testAttemptA = seam.OpaqueID("attempt-a")
	testAttemptB = seam.OpaqueID("attempt-b")
	testMissing  = seam.OpaqueID("attempt-missing")
)

type fakeUsageAttempts struct {
	views  []seam.UsageAttemptView
	gotIDs []seam.OpaqueID
	calls  int
	err    error
}

func (f *fakeUsageAttempts) AttemptsByID(_ context.Context, ids []seam.OpaqueID) ([]seam.UsageAttemptView, error) {
	f.calls++
	f.gotIDs = append([]seam.OpaqueID(nil), ids...)
	if f.err != nil {
		return nil, f.err
	}
	return f.views, nil
}

type fakePricingReader struct {
	records    []seam.PricingEstimate
	gotIDs     []seam.OpaqueID
	bulkCalls  int
	unexpected []string
}

func (f *fakePricingReader) EstimatesByAttemptIDs(_ context.Context, ids []seam.OpaqueID) ([]seam.PricingEstimate, error) {
	f.bulkCalls++
	f.gotIDs = append([]seam.OpaqueID(nil), ids...)
	return f.records, nil
}

func (f *fakePricingReader) Status(context.Context) (seam.PricingStatusReply, error) {
	f.unexpected = append(f.unexpected, "Status")
	return seam.PricingStatusReply{}, errUnexpectedPricingRead
}

func (f *fakePricingReader) Snapshot(context.Context, seam.OpaqueID) (seam.PricingSnapshot, error) {
	f.unexpected = append(f.unexpected, "Snapshot")
	return seam.PricingSnapshot{}, errUnexpectedPricingRead
}

func (f *fakePricingReader) Estimate(context.Context, seam.PricingEstimateRequest) (seam.PricingEstimate, error) {
	f.unexpected = append(f.unexpected, "Estimate")
	return seam.PricingEstimate{}, errUnexpectedPricingRead
}

// testView is one exactly attributed subscription attempt. The selected route
// model repeats the binding, so requestFor sees one exact route and model.
func testView(attemptID seam.OpaqueID, inputTokens int64) seam.UsageAttemptView {
	binding := seam.BindingCoordinate{
		AccountID: "acct-test", RouteInstanceID: "route-test", RouteTypeID: "RT-ANTHROPIC-API-MESSAGES",
		RouteGeneration: 1, VendorModelID: "claude-haiku-5-5", ExecutionMode: seam.ExecutionModeOrdinary,
	}
	input, output := inputTokens, int64(12)
	return seam.UsageAttemptView{
		Attribution: seam.UsageAttribution{
			AttemptID: attemptID, OperationID: "op-" + attemptID,
			SelectedBinding: binding,
			SelectedRouteModel: &seam.RouteModelCoordinate{RouteModelIntent: seam.RouteModelIntent{
				AccountID: binding.AccountID, RouteInstanceID: binding.RouteInstanceID, RouteTypeID: binding.RouteTypeID,
				RouteGeneration: binding.RouteGeneration, BillingLaneID: "lane-test", VendorModelID: binding.VendorModelID,
				ExecutionMode: binding.ExecutionMode, ObservationID: "obs-model-test",
			}},
			Metadata: seam.UsageBindingMetadata{VendorID: seam.ProviderVendorAnthropic, AccountLabel: "test",
				BillingLaneID: "lane-test", IntendedClass: "subscription"},
		},
		Outcome: "completed", Coverage: "complete", UsageEvidenceClass: "provider_reported",
		Counters: seam.UsageCounters{InputTokens: &input, OutputTokens: &output},
	}
}

// fixtureKey is the exact prior-selection key valueOne builds for one view.
func fixtureKey(t *testing.T, e *Evaluator, view seam.UsageAttemptView) (fingerprint, kind string) {
	t.Helper()
	request, state, reason := e.requestFor(view)
	if state != "estimable" {
		t.Fatalf("fixture view %q: state %q reason %q", view.Attribution.AttemptID, state, reason)
	}
	fingerprint, err := measurementFingerprint(view, request)
	if err != nil {
		t.Fatalf("fixture view %q fingerprint: %v", view.Attribution.AttemptID, err)
	}
	return fingerprint, request.Kind
}

func fixtureEstimate(t *testing.T, e *Evaluator, view seam.UsageAttemptView, estimateID, amount string, at time.Time) seam.PricingEstimate {
	t.Helper()
	fingerprint, kind := fixtureKey(t, e, view)
	currency := "USD"
	return seam.PricingEstimate{
		EstimateID: seam.OpaqueID(estimateID), AttemptID: view.Attribution.AttemptID,
		MeasurementFingerprint: fingerprint, Kind: kind, Amount: &amount, Currency: &currency,
		Coverage: "complete", ModelDisplayName: "Claude Haiku 5.5", ModelObservationID: "obs-model-test",
		CalculatedAt: at,
	}
}

type valuationFixture struct {
	views            []seam.UsageAttemptView
	records          []seam.PricingEstimate
	selected         seam.PricingEstimate
	other            seam.PricingEstimate
	newerFingerprint string
}

func newValuationFixture(t *testing.T) *valuationFixture {
	t.Helper()
	// requestFor and measurementFingerprint read no collaborator.
	e := New(nil, nil, DefaultComparisonTier)
	older, newer := testView(testAttemptA, 100), testView(testAttemptA, 250)
	other := testView(testAttemptB, 400)
	olderFingerprint, kind := fixtureKey(t, e, older)
	newerFingerprint, newerKind := fixtureKey(t, e, newer)
	if olderFingerprint == newerFingerprint {
		t.Fatalf("fixture views of %q share a measurement fingerprint", testAttemptA)
	}
	if kind != seam.PricingAPIEquivalent || newerKind != kind {
		t.Fatalf("fixture kinds = %q/%q, want %q", kind, newerKind, seam.PricingAPIEquivalent)
	}
	if otherFingerprint, _ := fixtureKey(t, e, other); otherFingerprint == newerFingerprint {
		t.Fatalf("fixture attempts share a measurement fingerprint")
	}
	first := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	second, third := first.Add(time.Minute), first.Add(2*time.Minute)
	// Oldest first per attempt, as the retained store returns them. Only the
	// (fingerprint, kind, calculated_at, estimate_id) order may select one.
	records := []seam.PricingEstimate{
		fixtureEstimate(t, e, newer, "est-early", "1.50", first),
		fixtureEstimate(t, e, newer, "est-m", "1.50", second),
		fixtureEstimate(t, e, newer, "est-z", "1.50", second),
		fixtureEstimate(t, e, newer, "est-wrong-kind", "9.99", third),
		fixtureEstimate(t, e, newer, "est-wrong-fingerprint", "8.88", third),
		fixtureEstimate(t, e, other, "est-other", "0.25", second),
	}
	// A later estimate of another kind, and one made from another measurement,
	// are both newer than the one that answers this view; either would win if
	// selection ignored kind or fingerprint.
	records[3].Kind = seam.PricingEstimatedAPI
	records[4].MeasurementFingerprint = "another-measurement-of-attempt-a"
	return &valuationFixture{
		views:   []seam.UsageAttemptView{older, other, newer},
		records: records, selected: records[2], other: records[5],
		newerFingerprint: newerFingerprint,
	}
}

// check compares a reply with the fixture. A reply by requested ID carries a
// missing attempt between a and b; a reply for captured views never does.
func (f *valuationFixture) check(t *testing.T, reply seam.UsageValuationReply, withMissing bool) {
	t.Helper()
	if withMissing {
		if len(reply.Attempts) != 3 {
			t.Fatalf("attempts = %d, want 3: %+v", len(reply.Attempts), reply.Attempts)
		}
		missing := reply.Attempts[1]
		if missing.AttemptID != testMissing || missing.State != seam.UsageValuationUnavailable || missing.Reason != "usage_attempt_not_found" || missing.Estimate != nil {
			t.Fatalf("missing attempt = %+v, want unavailable/usage_attempt_not_found", missing)
		}
		reply.Attempts = []seam.UsageAttemptValuation{reply.Attempts[0], reply.Attempts[2]}
	}
	if len(reply.Attempts) != 2 {
		t.Fatalf("attempts = %d, want 2 (a, b): %+v", len(reply.Attempts), reply.Attempts)
	}
	a, b := reply.Attempts[0], reply.Attempts[1]
	if a.AttemptID != testAttemptA || b.AttemptID != testAttemptB {
		t.Fatalf("attempt order = %q, %q", a.AttemptID, b.AttemptID)
	}
	if a.State != seam.UsageValuationEstimated || a.Reason != "" || a.Kind != seam.PricingAPIEquivalent {
		t.Fatalf("attempt a = %+v, want an estimated %q valuation", a, seam.PricingAPIEquivalent)
	}
	if a.MeasurementFingerprint != f.newerFingerprint {
		t.Fatalf("attempt a fingerprint = %q, want the last captured view %q", a.MeasurementFingerprint, f.newerFingerprint)
	}
	if a.Estimate == nil {
		t.Fatalf("attempt a selected no estimate")
	}
	if !reflect.DeepEqual(*a.Estimate, f.selected) {
		t.Fatalf("attempt a estimate = %+v, want %+v", *a.Estimate, f.selected)
	}
	if b.State != seam.UsageValuationEstimated || b.Estimate == nil {
		t.Fatalf("attempt b = %+v, want its own selected estimate", b)
	}
	if !reflect.DeepEqual(*b.Estimate, f.other) {
		t.Fatalf("attempt b estimate = %+v, want %+v", *b.Estimate, f.other)
	}
	if a.Estimate == b.Estimate {
		t.Fatalf("attempts a and b share one estimate pointer")
	}
}

func TestValueAttemptsServesRetainedPriorInRequestedOrder(t *testing.T) {
	fixture := newValuationFixture(t)
	usage := &fakeUsageAttempts{views: fixture.views}
	pricing := &fakePricingReader{records: fixture.records}
	retained := append([]seam.PricingEstimate(nil), pricing.records...)
	e := New(usage, pricing, DefaultComparisonTier)
	ids := []seam.OpaqueID{"", testAttemptA, testMissing, testAttemptB, testAttemptA}
	reply, err := e.ValueAttempts(context.Background(), ids)
	if err != nil {
		t.Fatalf("ValueAttempts: %v", err)
	}
	if !reflect.DeepEqual(usage.gotIDs, ids) {
		t.Fatalf("usage read IDs = %v, want the requested slice unchanged", usage.gotIDs)
	}
	if pricing.bulkCalls != 1 || !reflect.DeepEqual(pricing.gotIDs, ids) {
		t.Fatalf("pricing reads = %d for %v, want one read of the requested slice", pricing.bulkCalls, pricing.gotIDs)
	}
	if len(pricing.unexpected) != 0 {
		t.Fatalf("unexpected price decisions: %v", pricing.unexpected)
	}
	fixture.check(t, reply, true)
	if !reflect.DeepEqual(pricing.records, retained) {
		t.Fatalf("valuation mutated the retained estimates")
	}
	reply.Attempts[0].Estimate.EstimateID = "mutated-after-read"
	if !reflect.DeepEqual(pricing.records, retained) {
		t.Fatalf("the reply estimate aliases a retained record")
	}
}

func TestValueCapturedAttemptsPricesViewsWithoutRereadingUsage(t *testing.T) {
	fixture := newValuationFixture(t)
	usage := &fakeUsageAttempts{err: errUnexpectedUsageRead}
	pricing := &fakePricingReader{records: fixture.records}
	retained := append([]seam.PricingEstimate(nil), pricing.records...)
	e := New(usage, pricing, DefaultComparisonTier)
	reply, err := e.ValueCapturedAttempts(context.Background(), fixture.views)
	if err != nil {
		t.Fatalf("ValueCapturedAttempts: %v", err)
	}
	if usage.calls != 0 {
		t.Fatalf("captured valuation re-read usage %d times: %v", usage.calls, usage.gotIDs)
	}
	wantIDs := []seam.OpaqueID{testAttemptA, testAttemptB, testAttemptA}
	if !reflect.DeepEqual(pricing.gotIDs, wantIDs) {
		t.Fatalf("pricing read IDs = %v, want the captured IDs including repeats %v", pricing.gotIDs, wantIDs)
	}
	if pricing.bulkCalls != 1 || len(pricing.unexpected) != 0 {
		t.Fatalf("pricing reads = %d with %v unexpected, want one retained read", pricing.bulkCalls, pricing.unexpected)
	}
	fixture.check(t, reply, false)
	if !reflect.DeepEqual(pricing.records, retained) {
		t.Fatalf("valuation mutated the retained estimates")
	}
	reply.Attempts[0].Estimate.EstimateID = "mutated-after-read"
	if !reflect.DeepEqual(pricing.records, retained) {
		t.Fatalf("the reply estimate aliases a retained record")
	}
}
