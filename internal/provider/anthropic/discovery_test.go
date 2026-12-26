package anthropic

import (
	"net/http"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type discoveryCredential struct {
	ref        seam.CredentialReferenceID
	generation int64
	token      string
}

func (c discoveryCredential) ReferenceID() seam.CredentialReferenceID { return c.ref }
func (c discoveryCredential) Generation() int64                       { return c.generation }
func (discoveryCredential) AuthClass() seam.AuthClass                 { return seam.AuthClassSubscriptionOAuth }
func (c discoveryCredential) Apply(request *http.Request) error {
	request.Header.Set("Authorization", "Bearer "+c.token)
	return nil
}
