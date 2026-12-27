package usage

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func unitAttribution(id string) seam.UsageAttribution {
	return seam.UsageAttribution{AttemptID: seam.OpaqueID(id), OperationID: seam.OpaqueID("op-" + id), TraceID: seam.NewOpaqueID(),
		SelectedBinding: seam.BindingCoordinate{AccountID: "acct", VendorModelID: "gpt-6-luna"},
		Metadata:        seam.UsageBindingMetadata{VendorID: "openai", BillingLaneID: "api", IntendedClass: "metered-api"},
		AdmittedAt:      time.Now().UTC()}
}
