package goals

import (
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func toolContext() tools.ExecutionContext {
	return tools.ExecutionContext{
		OperationID: "operation-1", StandingAgentID: "agent-1",
		AcceptedOrigin:     &seam.AcceptedOrigin{AttachmentCoordinate: seam.AttachmentCoordinate{Endpoint: seam.SurfaceEndpoint{PrincipalID: "principal-1"}}},
		ConversationTarget: seam.ConversationCoordinate{ConversationID: "conversation-1", StandingAgentID: "agent-1"},
	}
}
