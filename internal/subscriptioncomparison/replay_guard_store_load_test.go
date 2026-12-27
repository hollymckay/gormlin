package subscriptioncomparison

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

func TestReplayGuardChargeEvidenceLoadsOnFirstUseNotAtConstruction(t *testing.T) {
	ctx := context.Background()
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &homes.Homes{Usage: usagelog.New(files, nil)}
	scope := seam.SubscriptionPeriodScope{AccountID: "acct", VendorID: seam.ProviderVendorOpenAI,
		PeriodStart: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), PeriodEnd: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	first := NewStore(h, stubUsage{}, stubValuer{})
	recorded, err := first.RecordCharge(ctx, seam.SubscriptionChargeRecordRequest{SubscriptionPeriodScope: scope,
		CommandID: "c1", Amount: "20.00", Currency: "USD", EvidenceSource: "receipt"})
	if err != nil {
		t.Fatal(err)
	}

	second := NewStore(h, stubUsage{}, stubValuer{})
	if second.loaded || len(second.evidence) != 0 {
		t.Fatalf("construction replayed the usage log: loaded=%v evidence=%d", second.loaded, len(second.evidence))
	}
	history, err := second.ReadChargeHistory(ctx, seam.SubscriptionChargeHistoryRequest{SubscriptionPeriodScope: scope, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Evidence) != 1 || history.Evidence[0].EvidenceID != recorded.EvidenceID {
		t.Fatalf("history after the first use = %+v, want the one charge written before this store was made", history.Evidence)
	}
	revised, err := second.RecordCharge(ctx, seam.SubscriptionChargeRecordRequest{SubscriptionPeriodScope: scope,
		CommandID: "c2", Amount: "25.00", Currency: "USD", EvidenceSource: "corrected receipt", SupersedesEvidenceID: recorded.EvidenceID})
	if err != nil {
		t.Fatalf("revising the replayed charge: %v", err)
	}
	if latest, ok, err := second.latestCharge(scope); err != nil || !ok || latest.EvidenceID != revised.EvidenceID || len(second.evidence) != 2 {
		t.Fatalf("latest charge = %+v ok=%v evidence=%d, want the revision and exactly two lines", latest, ok, len(second.evidence))
	}
}

func TestReplayGuardRecordChargeBeforeAnyReadStillSeesEarlierRunsCharges(t *testing.T) {
	ctx := context.Background()
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &homes.Homes{Usage: usagelog.New(files, nil)}
	scope := seam.SubscriptionPeriodScope{AccountID: "acct", VendorID: seam.ProviderVendorOpenAI,
		PeriodStart: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), PeriodEnd: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	writer := NewStore(h, stubUsage{}, stubValuer{})
	writer.now = func() time.Time { return scope.PeriodStart }
	earlier, err := writer.RecordCharge(ctx, seam.SubscriptionChargeRecordRequest{SubscriptionPeriodScope: scope,
		CommandID: "c1", Amount: "20.00", Currency: "USD", EvidenceSource: "receipt"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= usagelog.ReplayMonths; i++ {
		at := earlier.RecordedAt.AddDate(0, i, 0)
		if err := files.AppendJSONL(usagelog.Path(at), usagelog.Line{Kind: "other", At: at}); err != nil {
			t.Fatal(err)
		}
	}
	revision := seam.SubscriptionChargeRecordRequest{SubscriptionPeriodScope: scope,
		CommandID: "c2", Amount: "21.00", Currency: "USD", EvidenceSource: "fix", SupersedesEvidenceID: earlier.EvidenceID}
	query := seam.SubscriptionChargeHistoryRequest{SubscriptionPeriodScope: scope, Limit: 10}
	reader := NewStore(h, stubUsage{}, stubValuer{})
	later := NewStore(h, stubUsage{}, stubValuer{})
	t.Run("unreadable", func(t *testing.T) {
		if os.Geteuid() == 0 || os.Geteuid() == -1 {
			t.Skip("chmod cannot deny reads")
		}
		path, err := files.Path(usagelog.Path(earlier.RecordedAt.AddDate(0, 1, 0)))
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(path, info.Mode()); err != nil {
				t.Fatal(err)
			}
		})
		if _, err := reader.ReadChargeHistory(ctx, query); !errors.Is(err, ErrHistoryIncomplete) || !errors.Is(err, os.ErrPermission) {
			t.Error("history accepted an unreadable month")
		}
		if _, err := later.RecordCharge(ctx, revision); !errors.Is(err, ErrHistoryIncomplete) || errors.Is(err, ErrInvalidRevision) || Outcome(err) != OutcomeNotSaved {
			t.Error("revision did not refuse incomplete history before append")
		}
	})
	history, err := reader.ReadChargeHistory(ctx, query)
	if err != nil || len(history.Evidence) != 1 || history.Evidence[0].EvidenceID != earlier.EvidenceID {
		t.Errorf("oldest charge missing or duplicated after recovery: count=%d err=%v", len(history.Evidence), err)
	}
	if _, err := later.RecordCharge(ctx, revision); err != nil {
		t.Fatalf("revision of an earlier run's charge refused: %v", err)
	}
}

type stubUsage struct{ seam.UsageScopeSnapshotReader }

type stubValuer struct{ CapturedValuator }
