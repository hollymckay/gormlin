package anthropic

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

type thinkingSink struct{ events []seam.StreamEvent }

func (s *thinkingSink) Emit(e seam.StreamEvent) error { s.events = append(s.events, e); return nil }
