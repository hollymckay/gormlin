package credentialsource

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/siwc"
)

const OpenAISubscriptionSource = "openai.subscription-siwc.v1"

// SIWCObserver binds a selected protected session to an ordinary HTTP handle.
type SIWCObserver struct {
	Store *credentialauthority.SIWCStore
}

func (*SIWCObserver) Kind() string { return OpenAISubscriptionSource }

func (o *SIWCObserver) Resolve(ctx context.Context, source credentialauthority.SourceRecord) (credentialauthority.ObservedCredential, error) {
	if o == nil || o.Store == nil || !validProviderSource(source, OpenAISubscriptionSource) ||
		source.Locator.Kind != "protected_material" || source.Locator.Path != source.SourceID || source.Locator.EnvName != "" {
		return credentialauthority.ObservedCredential{}, providerHTTPFailure("siwc_source_invalid")
	}
	session, err := o.Store.Load(ctx, source.SourceID)
	if err != nil {
		return credentialauthority.ObservedCredential{}, providerHTTPFailure("siwc_session_unavailable")
	}
	if !session.CanUseDirect() {
		return credentialauthority.ObservedCredential{}, providerHTTPFailure("siwc_direct_grant_missing")
	}
	subject, err := credentialauthority.NewObservedSubject(credentialauthority.NamespaceOpenAIChatGPTAccount, session.Subject)
	if err != nil {
		return credentialauthority.ObservedCredential{}, providerHTTPFailure("siwc_subject_invalid")
	}
	identity := []byte(OpenAISubscriptionSource + "\x00" + source.SourceID + "\x00" + session.ClientID + "\x00" + session.Subject)
	return credentialauthority.ObservedCredential{
		Handle:             &siwcHandle{store: o.Store, sourceID: source.SourceID},
		EffectiveAuthClass: seam.AuthClassSubscriptionOAuth, Outcome: seam.CredentialResolved,
		PrivateFingerprintInput: identity, StableIdentity: true,
		MutationOwner: credentialauthority.OwnershipVendorObserver, Subject: &subject,
	}, nil
}

type siwcHandle struct {
	store    *credentialauthority.SIWCStore
	sourceID string
}

func (*siwcHandle) ReferenceID() seam.CredentialReferenceID { return "" }
func (*siwcHandle) Generation() int64                       { return 0 }
func (*siwcHandle) AuthClass() seam.AuthClass               { return seam.AuthClassSubscriptionOAuth }
func (*siwcHandle) String() string                          { return "[redacted SIWC credential handle]" }
func (*siwcHandle) GoString() string                        { return "[redacted SIWC credential handle]" }
func (*siwcHandle) MarshalJSON() ([]byte, error) {
	return nil, errors.New("SIWC credential handles cannot be serialized")
}

func (h *siwcHandle) Apply(req *http.Request) error {
	if h == nil || h.store == nil || req == nil || req.URL == nil ||
		!validOpenAIRequest(req) ||
		!((req.Method == http.MethodGet && req.URL.Path == "/v1/models") ||
			(req.Method == http.MethodPost && req.URL.Path == "/v1/responses")) ||
		req.URL.RawQuery != "" {
		return providerHTTPFailure("siwc_target_not_qualified")
	}
	ctx := req.Context()
	session, err := h.store.Load(ctx, h.sourceID)
	if err != nil {
		return providerHTTPFailure("siwc_session_unavailable")
	}
	if time.Until(session.ExpiresAt) <= time.Minute {
		session, err = h.store.Refresh(ctx, h.sourceID)
		if errors.Is(err, siwc.ErrReauthorize) {
			return providerHTTPFailure(seam.CauseChatGPTSignInAgain)
		}
		if err != nil {
			return providerHTTPFailure("siwc_refresh_failed")
		}
	}
	if !session.CanUseDirect() {
		return providerHTTPFailure("siwc_direct_grant_missing")
	}
	if session.AccessToken == "" {
		return providerHTTPFailure("siwc_token_unavailable")
	}
	ensureHeader(req)
	req.Header.Del("x-api-key")
	req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	return nil
}

var _ credentialauthority.SourceAdapter = (*SIWCObserver)(nil)
var _ seam.HTTPCredentialHandle = (*siwcHandle)(nil)
