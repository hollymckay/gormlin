package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/tools"
)

// Dispatch decodes one family call after Registry.Run has made the shared tier
// decision, then delegates to the action functions in actions.go.
func (f *Family) Dispatch(ctx context.Context, call tools.ToolCall) (result tools.ToolResult, resultErr error) {
	var params map[string]any
	if err := json.Unmarshal(call.Arguments, &params); err != nil || params == nil {
		if err == nil {
			err = fmt.Errorf("arguments must be a JSON object")
		}
		return tools.ToolResult{}, newError(CodeUnknown, "", "browser arguments are invalid", err)
	}

	action, ok := params["action"].(string)
	if !ok || action == "" {
		return tools.ToolResult{}, newError(CodeUnknown, "", "browser action is required", nil)
	}
	signal, _ := ctx.Value(takeoverKey{}).(RequestTakeover)
	if !knownAction(action) || (action == takeoverAction && signal == nil) {
		return tools.ToolResult{}, newError(CodeUnknown, action, fmt.Sprintf("unknown browser action %q", action), nil)
	}
	if action == "scroll" {
		if _, _, err := scrollArguments(params); err != nil {
			return tools.ToolResult{}, newError(CodeUnknown, action, err.Error(), err)
		}
	}
	if action == "new_tab" {
		if _, err := newTabURL(params); err != nil {
			return tools.ToolResult{}, newError(CodeUnknown, action, err.Error(), err)
		}
	}

	execution := tools.ExecutionContextFrom(ctx)
	execution.ToolCallID = call.ID
	ctx = tools.WithExecutionContext(ctx, execution)
	var check func() error
	if f.BeginAction != nil {
		var err error
		ctx, check, err = f.BeginAction(ctx, action, stringParam(params, "tab_id"))
		if err != nil {
			return tools.ToolResult{}, err
		}
		if check != nil {
			defer func() { result, resultErr = tools.WithholdOnFailedCheck(call, result, resultErr, check()) }()
		}
	}
	if f.GuardTarget != nil && action != "list_tabs" && action != "new_tab" {
		if err := f.GuardTarget(ctx, action, stringParam(params, "tab_id")); err != nil {
			return tools.ToolResult{}, err
		}
	}

	if action == "batch" {
		if _, inside := batchStepFrom(ctx); inside {
			return tools.ToolResult{}, newError(CodeUnknown, action, "a batch cannot be a step of a batch", nil)
		}
		return f.batch(ctx, call) // each step comes back through here with its own checks
	}

	if err := f.takeStoppedFile(ctx, action); err != nil {
		return tools.ToolResult{}, err // an earlier action's page; this one was not done
	}
	defer func() {
		if resultErr == nil && !result.IsError {
			f.reportBlockedResources(ctx, action, &result)
		}
	}()
	if tools.HasLocalReadRules(ctx) && (action == "navigate" || action == "new_tab") {
		if err := admitFileURL(ctx, action, stringParam(params, "url")); err != nil {
			return tools.ToolResult{}, err
		}
	}
	if fileTabRead(action) {
		// Checked before the read and again on what it returns: a page that
		// moved to a file outside the boundary while it was read is withheld.
		before, _, err := f.shownDocument(ctx, action, time.Time{})
		if err != nil {
			return tools.ToolResult{}, err
		}
		defer func() {
			// A read already refused or failed returns nothing to withhold,
			// and its refusal was logged once where it was decided.
			if tools.ReadBoundaryFrom(ctx) == nil || resultErr != nil || result.IsError {
				return
			}
			_, _, checkErr := f.shownDocument(ctx, action, before.ObservedAt)
			result, resultErr = tools.WithholdOnFailedCheck(call, result, resultErr, checkErr)
		}()
	}

	if pageAction(action) {
		if err := f.refuseBlockedPage(ctx, action); err != nil {
			return tools.ToolResult{}, err
		}
	}

	if action == takeoverAction {
		if err := takeoverReason(params); err != nil {
			return tools.ToolResult{}, newError(CodeUnknown, action, err.Error(), err)
		}
		return f.requestTakeover(ctx, params, signal)
	}
	if err := f.operatorTookOver(ctx, action); err != nil {
		return tools.ToolResult{}, err
	}
	if mutatingAction(action) {
		if f.AdmitMutation == nil {
			return tools.ToolResult{}, newError(CodeDenied, action, "browser ownership authority unavailable", nil)
		}
		// A refusal returns no context, and the deferred steps above still use ctx.
		admitted, err := f.AdmitMutation(ctx, action)
		if err != nil {
			return tools.ToolResult{}, newError(CodeDenied, action, err.Error(), err)
		}
		ctx = admitted
		f.guardFileNavigation(ctx, action)
		defer func() {
			if resultErr != nil || result.IsError {
				return
			}
			if err := f.takeStoppedFile(ctx, action); err != nil {
				result, resultErr = tools.ToolResult{}, err
			}
		}()
	}

	if f.SiteBlocks != nil {
		defer func() { result, resultErr = reportSiteBlocks(ctx, result, resultErr, f.SiteBlocks(ctx, action)) }()
	}
	checkPage := func() error {
		if err := f.confirmStepDocument(ctx, action); err != nil {
			return err
		}
		return nil
	}
	if err := checkPage(); err != nil {
		return tools.ToolResult{}, err
	}
	if _, batch := batchStepFrom(ctx); batch && stringParam(params, "selector") != "" {
		if err := f.awaitStepSelector(ctx, action, params); err != nil {
			return tools.ToolResult{}, err
		}
		if err := checkPage(); err != nil {
			return tools.ToolResult{}, err
		}
	}
	f.forgetLastRead(action)
	logActionDispatch(ctx, action, params)

	switch action {
	case "navigate":
		return f.navigate(ctx, params)
	case "new_tab":
		return f.newTab(ctx, params)
	case "read_page":
		return f.readPage(ctx, params)
	case "read_accessibility_tree":
		return f.readAccessibilityTree(ctx, params)
	case "audit_accessibility":
		return f.auditAccessibility(ctx, params)
	case "measure_contrast":
		return f.measureContrast(ctx, params)
	case "click_selector":
		return f.clickSelector(ctx, params)
	case "scroll":
		return f.scroll(ctx, params)
	case "type_into_selector":
		return f.typeIntoSelector(ctx, params)
	case "screenshot":
		if execution.OperationID == "" {
			return tools.ToolResult{}, newError(CodeCapture, action, "host operation identity is unavailable", nil)
		}
		return f.screenshot(ctx, string(execution.OperationID), call.ID, check)
	case "list_tabs":
		return f.listTabs(ctx)
	case "switch_tab", "close_tab":
		return f.changeTab(ctx, action, params)
	case "handle_dialog":
		return f.handleDialog(ctx, params)
	case "select_option":
		return f.selectOption(ctx, params)
	case "evaluate":
		return f.evaluate(ctx, params)
	case "stop", "home":
		return f.navigation(ctx, action, "")
	case "back":
		return f.navigation(ctx, "back", "")
	case "forward":
		return f.navigation(ctx, "forward", "")
	case "reload":
		return f.navigation(ctx, "reload", "")
	default:
		// Unreachable: knownAction already filtered to this exact set.
		return tools.ToolResult{}, newError(CodeUnknown, action, fmt.Sprintf("unhandled browser action %q", action), nil)
	}
}

func knownAction(action string) bool {
	switch action {
	case "navigate", "new_tab", "read_page", "read_accessibility_tree", "audit_accessibility", "measure_contrast", "click_selector", "type_into_selector", "scroll", "screenshot", "back", "forward", "reload", "stop", "home", "list_tabs", "switch_tab", "close_tab", "select_option", "evaluate", "handle_dialog", "batch", takeoverAction:
		return true
	default:
		return false
	}
}

func stringParam(params map[string]any, key string) string {
	value, _ := params[key].(string)
	return value
}

func requireString(params map[string]any, key string) (string, error) {
	value := stringParam(params, key)
	if value == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	return value, nil
}
