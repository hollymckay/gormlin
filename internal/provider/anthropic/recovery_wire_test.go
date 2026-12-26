package anthropic

import (
	"net/http"
)

type betaCredential struct{ discoveryCredential }

func (betaCredential) Apply(r *http.Request) error {
	r.Header.Set("Authorization", "Bearer test")
	r.Header.Set("anthropic-beta", "oauth-2025-04-20")
	return nil
}
