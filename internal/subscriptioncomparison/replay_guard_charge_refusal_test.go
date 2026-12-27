package subscriptioncomparison

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

func TestReplayGuardCommandLookupRefusalHasOneErrorReceiptAndSafeCause(t *testing.T) {
	for _, now := range []time.Time{
		time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC),
		time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	} {
		t.Run(now.Format("2006-01-02T15:04:05Z"), func(t *testing.T) { commandLookupRefusal(t, now) })
	}
}

func commandLookupRefusal(t *testing.T, now time.Time) {
	expectedPath := usagelog.Path(now)
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	periodStart := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	periodEnd := periodStart.AddDate(0, 1, 0)
	prior := seam.SubscriptionChargeEvidence{EvidenceID: "prior", CommandID: "prior-command", AccountID: "acct",
		VendorID: seam.ProviderVendorOpenAI, PeriodStart: periodStart, PeriodEnd: periodEnd, Amount: "10", Currency: "USD",
		EvidenceSource: "statement", RecordedAt: periodStart}
	if err := files.AppendJSONL(usagelog.Path(periodStart), usagelog.Line{Kind: usagelog.KindCharge, At: periodStart, Charge: &prior}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	usage := usagelog.New(files, slog.New(slog.NewTextHandler(&output, nil)))
	store := NewStore(&homes.Homes{Usage: usage}, stubUsage{}, stubValuer{})
	store.now = func() time.Time { return now }
	request := seam.SubscriptionChargeRecordRequest{SubscriptionPeriodScope: seam.SubscriptionPeriodScope{AccountID: "acct",
		VendorID: seam.ProviderVendorOpenAI, PeriodStart: periodStart, PeriodEnd: periodEnd}, CommandID: "retry-command",
		Amount: "20", Currency: "USD", EvidenceSource: "receipt"}
	// Damage after the first load must refuse command lookup rather than the initial history read.
	if _, err := store.ReadChargeHistory(t.Context(), seam.SubscriptionChargeHistoryRequest{SubscriptionPeriodScope: request.SubscriptionPeriodScope, Limit: 10}); err != nil {
		t.Fatal(err)
	}
	if err := files.AppendJSONL(usagelog.Path(periodStart), usagelog.Line{Kind: usagelog.KindCharge, At: periodStart}); err != nil {
		t.Fatal(err)
	}
	_, err = store.RecordCharge(context.Background(), request)
	if err == nil {
		t.Fatal("failed command lookup was reported saved")
	}
	var refusal *UsageLogRefusalError
	if got := Outcome(err); got != OutcomeUncertain {
		t.Fatalf("lookup refusal outcome=%q, want %q", got, OutcomeUncertain)
	}
	if !errors.As(err, &refusal) {
		t.Fatalf("lookup error type=%T, want UsageLogRefusalError", err)
	}
	message := refusal.OperatorMessage()
	if !strings.Contains(message, "I/O error") || strings.Contains(message, "another program") || strings.Contains(message, expectedPath) {
		t.Fatalf("lookup refusal operator message=%q", message)
	}
	receipt := output.String()
	if count := strings.Count(receipt, "level=ERROR"); count != 1 {
		t.Fatalf("ERROR receipt count=%d, log=%s", count, receipt)
	}
	for _, field := range []string{"decision=refused", "receipt=true", "path=" + expectedPath, "command_id=retry-command", "cause="} {
		if !strings.Contains(receipt, field) {
			t.Fatalf("receipt missing %q: %s", field, receipt)
		}
	}
	if !strings.Contains(receipt, "malformed charge history record") {
		t.Fatalf("receipt lost underlying cause: %s", receipt)
	}
	if strings.Contains(receipt, "another program") {
		t.Fatalf("non-contention refusal was reported as contention: %s", receipt)
	}
}
