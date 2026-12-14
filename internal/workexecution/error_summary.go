package workexecution

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// boundedError preserves independent joined causes without dumping provider
// bodies or paths. Redaction precedes truncation so a cut token is not exposed.
func boundedError(err error) string {
	var parts []string
	var visit func(error, int)
	visit = func(current error, depth int) {
		if current == nil || depth > 12 || len(parts) >= 6 {
			return
		}
		switch e := current.(type) {
		case stageError:
			parts = append(parts, "stage="+e.stage)
			visit(e.err, depth+1)
		case seam.TypedError:
			parts = append(parts, fmt.Sprintf("code=%s cause=%s source=%s", e.Code, e.UnderlyingCause.Type, e.UnderlyingCause.Source))
		case *seam.TypedError:
			if e != nil {
				visit(*e, depth+1)
			}
		case *os.PathError:
			parts = append(parts, "filesystem_operation="+e.Op)
			visit(e.Err, depth+1)
		case *os.LinkError:
			parts = append(parts, "filesystem_operation="+e.Op)
			visit(e.Err, depth+1)
		case *json.SyntaxError:
			parts = append(parts, fmt.Sprintf("json_syntax offset=%d cause=%s", e.Offset, e.Error()))
		case *json.UnmarshalTypeError:
			parts = append(parts, fmt.Sprintf("json_type offset=%d expected=%v", e.Offset, e.Type))
		case interface{ Unwrap() []error }:
			for _, child := range e.Unwrap() {
				visit(child, depth+1)
			}
		case interface{ Unwrap() error }:
			// A wrapper without a cause (jobs.Error made by jobErr) is the leaf: its
			// own text is the cause, or the summary would be empty.
			if inner := e.Unwrap(); inner != nil {
				visit(inner, depth+1)
			} else {
				parts = append(parts, fmt.Sprintf("type=%T cause=%s", current, current.Error()))
			}
		case interface{ Code() int }:
			parts = append(parts, fmt.Sprintf("type=%T code=%d", e, e.Code()))
		default:
			parts = append(parts, fmt.Sprintf("type=%T cause=%s", current, current.Error()))
		}
	}
	visit(err, 0)
	for i, part := range parts {
		safe, _ := diag.RedactOperatorSummary(part)
		parts[i] = trim(strings.Join(strings.Fields(safe), " "), 160)
	}
	return trim(strings.Join(parts, "; "), 768)
}

// causeClass names a hold's cause by its stage and innermost error, without
// the identities it was reached through, so the same failure met in another
// conversation is the same cause.
func causeClass(err error) string {
	root := err
	for next := errors.Unwrap(root); next != nil; next = errors.Unwrap(root) {
		root = next
	}
	return errorStage(err) + ": " + trim(fmt.Sprintf("%T %s", root, root.Error()), 160)
}

// causeDetail is a hold's whole error text, which names the step that failed
// (boundedError keeps only typed leaves), plus the underlying cause a typed
// error keeps out of its message, with the filesystem paths it carries
// replaced and secrets redacted.
func causeDetail(err error) string {
	text := err.Error()
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.UnderlyingCause.Message != "" && !strings.Contains(text, typed.UnderlyingCause.Message) {
		text += " (cause: " + typed.UnderlyingCause.Message + ")"
	}
	hide := func(path string) {
		if path != "" {
			text = strings.ReplaceAll(text, path, "<path>")
		}
	}
	var visit func(error, int)
	visit = func(current error, depth int) {
		if current == nil || depth > 12 {
			return
		}
		switch e := current.(type) {
		case *os.PathError:
			hide(e.Path)
			visit(e.Err, depth+1)
		case *os.LinkError:
			hide(e.Old)
			hide(e.New)
			visit(e.Err, depth+1)
		case interface{ Unwrap() []error }:
			for _, child := range e.Unwrap() {
				visit(child, depth+1)
			}
		case interface{ Unwrap() error }:
			visit(e.Unwrap(), depth+1)
		}
	}
	visit(err, 0)
	safe, _ := diag.RedactOperatorSummary(text)
	return trim(strings.Join(strings.Fields(safe), " "), 512)
}
