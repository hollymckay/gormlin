package conversation

import "github.com/jeffpierce/gormlin/internal/seam"

// legacyJobSourceBinding is the job's binding for an acceptance that predates
// route models: the accepted binding, with the credential reference and payer
// of the attempt that produced the job.
func legacyJobSourceBinding(accepted seam.Accepted, usage seam.UsageAttribution) (seam.WorkBindingIntent, error) {
	selected := accepted.SelectedBinding
	return seam.WorkBindingIntent{ModelBindingID: selected.ModelBindingID, AccountID: selected.AccountID,
		RouteInstanceID: selected.RouteInstanceID, RouteTypeID: selected.RouteTypeID, VendorModelID: selected.VendorModelID,
		ExecutionMode: selected.ExecutionMode, CredentialReferenceID: usage.CredentialReferenceID,
		BillingLaneID: seam.OpaqueID(usage.Metadata.BillingLaneID)}, nil
}
