package ollama

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

type ollamaTestSink struct{ events []seam.StreamEvent }

func (s *ollamaTestSink) Emit(event seam.StreamEvent) error {
	s.events = append(s.events, event)
	return nil
}
