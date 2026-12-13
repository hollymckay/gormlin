package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ValidateDAGReplayEndpoint authenticates the current delivery endpoint
// without consulting the mutable target or original attachment.
func (s *Store) ValidateDAGReplayEndpoint(ctx context.Context, endpoint seam.SurfaceEndpoint) error {
	if s == nil || ctx == nil {
		return admissionProtocol("dag_replay_endpoint", "The current host endpoint is unavailable.")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	live.mu.Lock()
	registered := live.endpoints[endpoint.EndpointID]
	valid := registered != nil && !registered.closed && !registered.closing && registered.endpoint == endpoint && endpoint.PrincipalID != ""
	live.mu.Unlock()
	if !valid {
		return admissionProtocol("dag_replay_endpoint", "The current host endpoint is unavailable or does not match.")
	}
	return nil
}

// ValidateDAGReplayActor says the tool caller names its operation. The host
// hands every tool call its actor; it is not checked against the operation.
func (s *Store) ValidateDAGReplayActor(_ context.Context, actor seam.LiveControlActor, _ seam.SurfaceEndpoint) error {
	if actor.Endpoint != nil || actor.DAG != nil || actor.OperationID == "" || actor.ToolCallID == "" {
		return admissionProtocol("dag_replay_actor", "The accepted DAG tool caller is unavailable.")
	}
	return nil
}
