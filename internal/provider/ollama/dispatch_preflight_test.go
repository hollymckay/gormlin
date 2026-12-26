package ollama

import (
	"net/http"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type localTestCredential struct{}

func (localTestCredential) ReferenceID() seam.CredentialReferenceID { return "credential" }
func (localTestCredential) Generation() int64                       { return 1 }
func (localTestCredential) AuthClass() seam.AuthClass               { return seam.AuthClassLocalPolicy }
func (localTestCredential) Apply(*http.Request) error               { return nil }
