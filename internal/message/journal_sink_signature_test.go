package message

import (
	"context"

	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type boundedFrameJournal struct{ payload []byte }

func (*boundedFrameJournal) BeginDispatch(context.Context, seam.SendCommand, seam.Accepted) error {
	return nil
}
func (*boundedFrameJournal) MarkDispatchStarted(context.Context, seam.OpaqueID) error { return nil }
func (j *boundedFrameJournal) AppendFrame(_ context.Context, frame seam.ConversationFrame) (seam.ConversationFrame, error) {
	if len(frame.Payload) > 8<<20 {
		return frame, errors.New("journal frame exceeds 8 MiB")
	}
	j.payload = append([]byte(nil), frame.Payload...)
	frame.FrameID = "frame-1"
	return frame, nil
}
func (*boundedFrameJournal) ReadFrames(context.Context, seam.AttachmentCoordinate, int64, int) (seam.ConversationFramePage, error) {
	return seam.ConversationFramePage{}, nil
}
func (*boundedFrameJournal) AcknowledgeFrames(context.Context, seam.AttachmentCoordinate, int64) error {
	return nil
}
func (*boundedFrameJournal) HydrateConversation(context.Context, seam.ConversationHydrateRequest) (seam.ConversationHydration, error) {
	return seam.ConversationHydration{}, nil
}
