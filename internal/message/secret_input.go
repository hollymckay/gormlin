package message

import (
	"context"
	"errors"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/toolload"
)

func (a *Authority) nativeHostTools(ctx context.Context, job *dispatchJob, attemptID seam.OpaqueID) *seam.HostToolControl {
	host := hostToolsControl(ctx, a.toolRegistry, a.logWith(job.op.operationID, job.op.traceID),
		a.hostToolAdmission(job.op), a.operatorWaitClass(), job.hostDefinitions, attemptID, job.op.traceID)
	if host != nil && job.toolLoad != nil {
		host.Deferral = job.toolLoad.Deferral()
		a.logWith(job.op.operationID, job.op.traceID).Info("message: host tools advertised", "receipt", true,
			"decision_point", "tool_deferral", "decision", "advertise",
			"usage_attempt_id", string(attemptID), "deferred_total", len(host.Deferral.Deferred),
			"loaded", strings.Join(job.toolLoad.Loaded(), ","), "search_tool", toolload.SearchToolName)
	}
	if host != nil {
		host.MoveCommands = func(callID seam.OpaqueID) {
			actor := seam.LiveControlActor{OperationID: job.op.operationID, ToolCallID: string(callID), StandingAgentID: job.op.standingAgentID}
			a.moveCommands(ctx, actor, job.op.operationID, a.waitingCommands(ctx, actor, job.op.operationID))
		}
	}
	a.attachSecretInput(ctx, job.op, host)
	a.attachNativeApproval(ctx, job.op, host)
	return host
}

func (a *Authority) attachSecretInput(dispatchCtx context.Context, op *opState, host *seam.HostToolControl) {
	if host == nil || a.secretInput == nil {
		return
	}
	host.SecretInput = func(adapterCtx context.Context, callID string, question seam.SecretInputQuestion) (answer seam.SecretInputAnswer, err error) {
		if callID == "" {
			return seam.SecretInputAnswer{}, errors.New("secure input requires a native question identity")
		}
		ctx, cancel := hostToolContext(dispatchCtx, adapterCtx)
		defer cancel()
		finish, err := a.enterOperatorWait(ctx, op, callID)
		if err != nil {
			return seam.SecretInputAnswer{}, err
		}
		defer func() {
			if recover() != nil {
				err = errors.New("secure operator input failed")
			}
			err = errors.Join(err, finish(ctx))
			if err != nil {
				answer = seam.SecretInputAnswer{}
			}
		}()
		return a.secretInput(ctx, callID, question)
	}
}
