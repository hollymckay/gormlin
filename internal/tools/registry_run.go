package tools

import (
	"context"
	"fmt"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

func (r *Registry) run(ctx context.Context, call ToolCall) (result ToolResult, err error) {
	r.mu.RLock()
	h, ok := r.byName[call.Name]
	r.mu.RUnlock()

	if !ok {
		return refusedResult(call.ID, "", "tool_not_registered", fmt.Sprintf("tool %q is not registered", call.Name)), nil
	}
	family, action, args := admissionPair(call)
	if correction := FSDirectoryRenamed(family, action, args); correction != "" {
		return refusedResult(call.ID, "ERR-TOOL-PATH", "argument_renamed", "ERR-TOOL-PATH: "+correction), nil
	}
	execution := ExecutionContextFrom(ctx)
	execution.ToolCallID = call.ID
	var folderError error
	if execution.CurrentAccess != nil {
		access, err := execution.CurrentAccess()
		if err != nil {
			return errorToolResultFromError(call.ID, err), nil
		}
		execution.PermissionTier, execution.WorkspaceRoot, execution.OperatorGrant = access.Tier, access.WorkspaceRoot, access.Grant
		folderError = access.FolderError
		if access.WorkspaceRoot != "" {
			ctx = workspace.Override(ctx, access.WorkspaceRoot)
		}
	}
	ctx = WithExecutionContext(ctx, execution)
	var workspaceRoots []string
	if execution.WorkspaceRoot != "" {
		workspaceRoots = []string{execution.WorkspaceRoot}
	}
	if !h.jobsWorker {
		if denial := execution.roleToolRefusal(ctx, family, action); denial != "" {
			return refusedResult(call.ID, CodeToolRoleDenied, "role_denied", denial), nil
		}
	}
	if ctx, err = r.capturePalaceDatabase(ctx, family, args); err != nil {
		return errorToolResultFromError(call.ID, err), nil
	}
	resource := admissionResource(family, action, args, workspaceRoots)
	if folderError != nil && needsFolder(execution, family, action, resource) {
		return refusedResult(call.ID, "ERR-TOOL-PATH", "folder_unavailable", "ERR-TOOL-PATH: "+folderUnavailable(execution.WorkspaceRoot, folderError)), nil
	}
	origin := OriginFromContext(ctx)
	origin.PermissionTier = execution.PermissionTier
	origin.OperationID, origin.ToolCallID = string(execution.OperationID), call.ID
	origin.ConversationID = string(execution.ConversationTarget.ConversationID)
	if origin.ConversationID == "" && execution.AcceptedOrigin != nil {
		origin.ConversationID = string(execution.AcceptedOrigin.ConversationID)
	}
	origin.WorkspaceRoots = workspaceRoots
	if tier, ok := args["permission_tier"].(string); ok {
		origin.ChildTier = seam.PermissionTier(tier)
	}
	// The handler re-checks what it really opens against the same boundary:
	// a search walks into links and a list pattern can name its own folder.
	if bounded, isBounded := r.policy.(ReadBoundaryPolicy); isBounded {
		if boundary := bounded.ReadBoundary(ctx, origin, family, action); boundary != nil {
			ctx = WithReadBoundary(ctx, boundary)
		}
	}
	var folder *decidedFolder
	if family == "exec" {
		ctx, folder = decideFolder(ctx, resource.Secondary, workspaceRoots)
	}
	admission, matchesTier := matchingTierAdmission(ctx, call.ID, family, action)
	boundApproval := admission.boundApproval
	if !matchesTier && !h.jobsWorker {
		decisionCtx := boundaryDecides(ctx, family, action, args, resource)
		decision := r.policy.Decide(decisionCtx, origin, family, action, resource)
		if !decision.Allow {
			resolved := origin.PermissionTier
			if !resolved.Tier.Valid() {
				return actionableRefusal(call.ID, CodeToolTierDenied, "tier_missing", CodeToolTierDenied+": "+decision.Reason), nil
			}
			class := ActionClass(family, action)
			return refusedResult(call.ID, CodeToolTierDenied, "tier_denied", CodeToolTierDenied+": "+tierRefusalSentence(origin, resolved, family, action, class, decision.Reason)+refusedWriteTarget(decision.Reason, resource)), nil
		}
		ctx = r.withWalkCall(ctx, execution, origin, call, family, action)
		if refused := r.admitUnresolvedPermission(ctx, call, execution, origin, family, action, args, resource, &boundApproval); refused != nil {
			return *refused, nil
		}
		ctx = withTierAdmission(ctx, call.ID, family, action, boundApproval)
	}
	ctx = r.withLocalReads(ctx, execution, origin, call, family, action, args)
	operatorWait := h.operatorWait || h.waitActions[action]
	if execution.EnterTool == nil && operatorWait {
		return hostFaultResult(call.ID, "operator_wait_unwired", "operator-wait tool authority is unavailable"), nil
	}
	var complete func(context.Context) error
	if execution.EnterTool != nil {
		complete, err = execution.EnterTool(ctx, call.ID, operatorWait)
		if err != nil {
			return errorToolResultFromError(call.ID, err), nil
		}
	}
	return runWithStopResult(ctx, call, func(runCtx context.Context) (ToolResult, error) {
		execution.AuthorizeAction = func(actionCtx context.Context, nestedFamily, nestedAction string, nestedArgs map[string]any) error {
			return r.authorizeNestedAction(actionCtx, call, execution, origin, workspaceRoots, nestedFamily, nestedAction, nestedArgs)
		}
		execution.RunNested = r.runNested
		req := permissionRequest(runCtx, execution, origin, call, family, action, args, resource)
		recheck := r.actionPermissionRecheck(runCtx, execution, req, boundApproval)
		execution.RecheckActionPermission = func(launchCtx context.Context) error {
			if folder != nil {
				if err := folder.check(launchCtx); err != nil {
					return err
				}
			}
			return recheck(launchCtx)
		}
		runCtx = WithExecutionContext(runCtx, execution)
		runCtx = r.withEffectApproval(runCtx, execution, origin)
		return r.invokePermissionHandler(runCtx, h, call, complete, execution, origin, family, args)
	})
}

// invokeHandler runs one admitted handler. Its recover and completion fence
// stay with the handler, which may outlive Run after an operator Stop.
func invokeHandler(ctx context.Context, h registeredHandler, call ToolCall, complete func(context.Context) error) (result ToolResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result = interruptedToolResult(ctx, call.ID, ToolResult{}, fmt.Errorf("tool handler panicked"))
			result.Failure = handlerPanicFailure(ctx, call, recovered)
			err = nil
		}
		if completionErr := safeToolCompletion(complete, ctx); completionErr != nil {
			result = completionFenceResult(ctx, call.ID, result, completionErr)
			err = nil
		}
	}()

	if h.rich != nil {
		result, err = h.rich(ctx, call)
		if err != nil {
			return errorToolResultFromError(call.ID, err), nil
		}
		result.ToolCallID = call.ID
		if len(result.Blocks) == 0 {
			result.Blocks = []Block{{Type: BlockTypeText, Text: result.Content}}
		}
		return result, nil
	}
	if h.legacy == nil {
		return hostFaultResult(call.ID, "handler_missing", fmt.Sprintf("tool %q has no handler", call.Name)), nil
	}
	content, handlerErr := h.legacy(ctx, call)
	if handlerErr != nil {
		return errorToolResultFromError(call.ID, handlerErr), nil
	}
	result = TextResult(content)
	result.ToolCallID = call.ID
	return result, nil
}

func errorToolResult(toolCallID, message string) ToolResult {
	result := TextResult(message)
	result.ToolCallID = toolCallID
	result.IsError = true
	return result
}
