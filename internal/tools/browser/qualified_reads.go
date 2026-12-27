package browser

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// QualifiedDOM preserves the native execution coordinate and metadata from the
// same evaluation. ReadTargetValue must qualify against target.Context.
type QualifiedDOM interface {
	ReadPage(ctx context.Context, format string, expected *seam.BrowserReadContext) (dom.PageRead, error)
	ReadTargetValue(ctx context.Context, target Target, selector string) (TargetReadback, error)
}

// ReadHostSnapshot is a second host observation taken after the DOM read. It
// cannot be atomically associated with that document or its navigation.
type ReadHostSnapshot struct {
	TargetID             string                  `json:"target_id"`
	ControllerGeneration uint64                  `json:"controller_generation"`
	ObservedAt           time.Time               `json:"observed_at"`
	BrowserObservation   seam.BrowserObservation `json:"browser_observation"`
	Ownership            seam.BrowserOwnership   `json:"ownership"`
	Presentation         *ReadPresentation       `json:"presentation,omitempty"`
	DOMAssociation       string                  `json:"dom_association"`
	Consistency          string                  `json:"consistency"`
}

type TargetReadback struct {
	HasValue      bool                    `json:"-"`
	Context       seam.BrowserReadContext `json:"execution_context"`
	URL           string                  `json:"url"`
	Title         string                  `json:"title"`
	Value         string                  `json:"value"`
	ValueWithheld string                  `json:"value_withheld,omitempty"`
	ObservedAt    string                  `json:"observed_at"`
	Truncated     bool                    `json:"truncated"`
}

func (f *Family) readInputValue(ctx context.Context, target Target, selector string, result *actionResult) bool {
	result.Readback = nil
	result.ReadbackWithheldReason = ""
	result.ReadbackErrorCode = ""
	result.ReadbackTruncated = nil
	qualified, ok := f.DOM.(QualifiedDOM)
	if !ok {
		result.ReadbackStatus, result.ReadbackErrorCode = "unavailable", "unavailable"
		return false
	}
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	readback, err := qualified.ReadTargetValue(readCtx, target, selector)
	readbackMismatch := ""
	if err != nil {
		result.ReadbackStatus, result.ReadbackErrorCode = "failed", readErrorCode(err)
	} else if !readback.Context.Valid() || readback.Context != target.Context {
		// A value read from another frame or page is not this field's value.
		result.ReadbackStatus = "unavailable"
		readbackMismatch = "target_context_mismatch"
	} else {
		if !mayRead(ctx, readback.URL) {
			readback.ValueWithheld = "local_file_rule"
		}
		if readback.ValueWithheld != "" {
			// Treat withholding as a separate observation, even if a malformed
			// adapter also supplied a value. Never let that value reach JSONResult.
			readback.Value = ""
			readback.Truncated = false
			result.ReadbackStatus = "withheld"
			result.ReadbackWithheldReason = dom.NormalizeTargetValueWithheldReason(readback.ValueWithheld)
		} else {
			result.ReadbackStatus = "observed"
			result.Readback = &readback.Value
			result.ReadbackTruncated = &readback.Truncated
		}
	}
	slog.InfoContext(ctx, "browser input readback observed", "module", FamilyModule,
		"receipt", readbackMismatch != "", "operation_id", tools.ExecutionContextFrom(ctx).OperationID,
		"tool_call_id", tools.ExecutionContextFrom(ctx).ToolCallID,
		"readback_status", result.ReadbackStatus, "read_error_code", result.ReadbackErrorCode,
		"cause", readbackMismatch,
		"readback_withheld_reason", result.ReadbackWithheldReason,
		"context_id", target.Context.ContextID, "renderer_id", target.Context.RendererID)
	return result.Readback != nil && readback.HasValue
}

func readErrorCode(err error) string {
	var coded interface{ ReadErrorCode() string }
	if errors.As(err, &coded) {
		return coded.ReadErrorCode()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "read_failed"
}
