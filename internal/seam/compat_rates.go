package seam

// CompatModelRate is one model's rate for an OpenAI-compatible account, as
// decimal USD strings per million tokens.
type CompatModelRate struct {
	Model            string
	InputPerMillion  string
	OutputPerMillion string
}

// CompatRatePublisher receives an account's rates whenever its model listing
// is read. Publishing an empty list means the account states no price.
// PublishCompatSource says instead that the account's models are priced by a
// published source pricing tracks (PricingSourceFireworks): its requests are
// valued from that source's snapshot, every rate it publishes included. A
// later PublishCompatRates for the account replaces this.
type CompatRatePublisher interface {
	PublishCompatRates(accountID, source string, rates []CompatModelRate)
	PublishCompatSource(accountID, vendor string)
}

// CompatEveryModel is the Model of an account's typed price: one rate that
// prices every model of that account, as its settings say, whether or not a
// model listing has been read.
const CompatEveryModel = "*"

// Rate sources: who stated the rate.
const (
	CompatRateSourceListing   = "provider_listing"
	CompatRateSourceOperator  = "operator_typed"
	CompatRateSourcePublished = "published_page"
)

// PricingVendorForCompatAccount is the per-account pricing identity: two
// accounts on different hosts never share a price table even for one model id.
func PricingVendorForCompatAccount(accountID string) string {
	return PricingSourceOpenAICompat + ":" + accountID
}
