package jobs_test

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func acceptedContext(kind string) context.Context {
	origin := &seam.AcceptedOrigin{Kind: kind, AttachmentCoordinate: seam.AttachmentCoordinate{
		Endpoint:     seam.SurfaceEndpoint{EndpointID: "endpoint", PrincipalID: "principal", HostID: "host"},
		AttachmentID: "attachment", AttachmentRevision: 2, ConversationID: "conversation",
	}}
	ctx := tools.WithOrigin(context.Background(), tools.Origin{Kind: "local-gui", ID: "fallback-must-not-be-used"})
	return tools.WithExecutionContext(ctx, tools.ExecutionContext{OperationID: "operation", StandingAgentID: "standing",
		ConfigRevision: seam.ConfigRevisionString("revision-7"), AcceptedOrigin: origin})
}
