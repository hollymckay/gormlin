package usage

import (
	"context"

	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func beginAttempt(t *testing.T, s *Store, id string) seam.OpaqueID {
	t.Helper()
	attempt := seam.OpaqueID(id)
	err := s.BeginAttempt(context.Background(), seam.UsageAttribution{AttemptID: attempt, OperationID: "op-" + attempt,
		SelectedBinding: seam.BindingCoordinate{AccountID: "acct", VendorModelID: "gpt-6-luna"},
		Metadata:        seam.UsageBindingMetadata{VendorID: "openai", BillingLaneID: "api", IntendedClass: "metered-api"},
		AdmittedAt:      time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	return attempt
}
