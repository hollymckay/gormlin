package anthropic

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

type preflightCodec func(seam.DispatchRequest) ([]byte, error)

func (f preflightCodec) EncodeBody(req seam.DispatchRequest) ([]byte, error) { return f(req) }
