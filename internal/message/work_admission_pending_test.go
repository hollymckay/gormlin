package message

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type pendingWorkTestStore struct{ *fakeStore }

func (*pendingWorkTestStore) ReadConversationModelChoice(context.Context, seam.SurfaceEndpoint, seam.OpaqueID, *seam.RouteModelIntent) (seam.ConversationModelChoice, error) {
	return seam.ConversationModelChoice{}, nil
}
func (*pendingWorkTestStore) SetConversationModelChoice(context.Context, seam.SetConversationModelChoiceCommand) (seam.ConversationModelChoice, error) {
	return seam.ConversationModelChoice{}, nil
}
func (*pendingWorkTestStore) ReadConversationEffortOverride(context.Context, seam.SurfaceEndpoint, seam.OpaqueID) (string, error) {
	return "", nil
}
func (*pendingWorkTestStore) SetConversationModelEffort(context.Context, seam.SetConversationModelEffortCommand) (seam.ConversationModelChoice, error) {
	return seam.ConversationModelChoice{}, nil
}
