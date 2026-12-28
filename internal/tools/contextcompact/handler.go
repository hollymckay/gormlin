package contextcompact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const (
	maxDocumentBytes  = 64 << 10
	maxArgumentsBytes = 2*maxDocumentBytes + 8192
)

type Config struct {
	Store             seam.MessageStore
	Bootstrap         seam.PalaceBootstrapService
	RequestControlled func(context.Context, seam.ContextRolloverStart) (seam.ContextRollover, error)
	// RequestSummarize returns the operation's saved summary checkpoint when it
	// answers the request instead of a new summary; nil means one was requested.
	RequestSummarize func(context.Context, seam.OpaqueID, string) (*seam.ContextCheckpointFact, error)
	// HostRequested reports that the host ordered this operation's handoff (automatic
	// compaction). The host then also decides where it is saved.
	HostRequested func(seam.OpaqueID) bool
}

type params struct {
	Action         string                     `json:"action"`
	SessionSummary string                     `json:"session_summary,omitempty"`
	Handoff        string                     `json:"handoff,omitempty"`
	Profile        string                     `json:"profile,omitempty"`
	Scope          *seam.PalaceBootstrapScope `json:"scope,omitempty"`
}

type predecessor struct {
	ConversationID seam.OpaqueID `json:"conversation_id"`
	HeadID         seam.OpaqueID `json:"head_id"`
	Generation     int           `json:"generation"`
}
type response struct {
	Action      string        `json:"action"`
	Phase       string        `json:"phase"`
	RequestID   seam.OpaqueID `json:"request_id"`
	Predecessor *predecessor  `json:"predecessor,omitempty"`
	Checkpoint  *savedSummary `json:"checkpoint,omitempty"`
	Note        string        `json:"note,omitempty"`
	Error       *compactError `json:"error,omitempty"`
}
type compactError struct {
	Code    seam.Code     `json:"code,omitempty"`
	Message string        `json:"message"`
	Cause   *compactCause `json:"cause,omitempty"`
}
type compactCause struct {
	Source  string `json:"source,omitempty"`
	Type    string `json:"type,omitempty"`
	Message string `json:"message,omitempty"`
}

func Handler(cfg Config) tools.RichHandler {
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		if ctx == nil || ctx.Err() != nil || cfg.Store == nil || cfg.RequestControlled == nil || cfg.RequestSummarize == nil || cfg.HostRequested == nil {
			return failure("context_compact authority is unavailable; retry after the host restores it", nil)
		}
		if call.Name != ToolName || call.ID == "" {
			return invalid("tool call identity is invalid")
		}
		execution, origin, writer, err := acceptedCaller(ctx)
		if err != nil {
			return invalid("context_compact: " + err.Error())
		}
		p, err := decode(call.Arguments, cfg.HostRequested(execution.OperationID))
		if err != nil {
			return invalid("invalid context_compact arguments")
		}
		requestID := commandID(execution.OperationID, call.ID)
		switch p.Action {
		case "summarize":
			if p.SessionSummary != "" || p.Handoff != "" || p.Profile != "" || p.Scope != nil {
				return invalid("summarize accepts only action")
			}
			saved, err := cfg.RequestSummarize(ctx, execution.OperationID, call.ID)
			if err != nil {
				return failure("summary request failed; retry only after checking whether compaction was requested", err)
			}
			if saved != nil {
				return encode(alreadySummarized(p.Action, requestID, *saved))
			}
			return encode(response{Action: p.Action, Phase: "requested", RequestID: requestID})
		case "controlled":
			if err := validateControlled(p); err != nil {
				return invalid(err.Error())
			}
			scope, refusal, err := handoffScope(ctx, cfg, execution, origin.ConversationID, p)
			if err != nil {
				return failure(refusal, err)
			}
			if scope.Sessions == "" || scope.Handoff == "" {
				return invalid("controlled found no database for the session summary and the handoff: this agent has no personal Palace database; provide scope.sessions and scope.handoff")
			}
			p.Profile, p.Scope = "", &scope
			current, err := seam.ReadConversationIdentity(ctx, cfg.Store, origin.ConversationID)
			if err != nil {
				return failure("could not read the current conversation head; retry after the store is available", err)
			}
			// A work invocation has no GUI attachment. Its host-stamped accepted
			// origin and exact operation are the ownership coordinates the store uses.
			sourceDigest, err := digest(digestSource{SessionSummary: p.SessionSummary, Handoff: p.Handoff, Profile: p.Profile, Scope: p.Scope})
			if err != nil {
				return failure("could not fingerprint the rollover request; no request was submitted", err)
			}
			rollover, err := cfg.RequestControlled(ctx, seam.ContextRolloverStart{
				CommandID: requestID, Attachment: origin.AttachmentCoordinate, ExpectedHeadID: current.HeadID,
				ExpectedGeneration: current.Generation, Trigger: "keyframe-prompted", SourceDigest: sourceDigest,
				SourceOperationID: execution.OperationID, PreparedSession: p.SessionSummary, PreparedHandoff: p.Handoff,
				Profile: p.Profile, Scope: cloneScope(p.Scope), Writer: writer,
			})
			pred := predecessor{ConversationID: origin.ConversationID, HeadID: current.HeadID, Generation: current.Generation}
			if err != nil {
				return failureWithPredecessor("failed", requestID, &pred, "rollover request did not return a confirmed result; inspect the conversation before retrying", err)
			}
			if rollover.Predecessor.ConversationID != "" {
				pred = predecessor{ConversationID: rollover.Predecessor.ConversationID, HeadID: rollover.Predecessor.HeadID, Generation: rollover.Predecessor.Generation}
			}
			// The callback records intent and ends this operation. The successor
			// lifecycle has not completed when this tool result reaches the model.
			return encode(response{Action: p.Action, Phase: "requested", RequestID: requestID, Predecessor: &pred})
		default:
			return invalid("unknown context_compact action")
		}
	}
}

func decode(raw []byte, hostRequested bool) (params, error) {
	if len(raw) == 0 || len(raw) > maxArgumentsBytes || !utf8.Valid(raw) {
		return params{}, errors.New("arguments outside bound")
	}
	if hostRequested {
		raw = withoutRoute(raw)
	}
	var p params
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return params{}, err
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return params{}, errors.New("trailing arguments")
	}
	return p, nil
}

func validateControlled(p params) error {
	if strings.TrimSpace(p.SessionSummary) == "" || strings.TrimSpace(p.Handoff) == "" {
		return errors.New("controlled requires non-empty session_summary and handoff text")
	}
	if len(p.SessionSummary) > maxDocumentBytes || len(p.Handoff) > maxDocumentBytes {
		return errors.New("session_summary and handoff must each be at most 65536 UTF-8 bytes")
	}
	if !utf8.ValidString(p.SessionSummary) || !utf8.ValidString(p.Handoff) {
		return errors.New("session_summary and handoff must be valid UTF-8 text")
	}
	if len(p.Profile) > 512 || strings.TrimSpace(p.Profile) != p.Profile {
		return errors.New("profile must be a trimmed profile name no longer than 512 bytes")
	}
	if p.Scope != nil {
		for name, value := range map[string]string{"personal": p.Scope.Personal, "shared": p.Scope.Shared, "about": p.Scope.About, "project": p.Scope.Project, "sessions": p.Scope.Sessions, "handoff": p.Scope.Handoff} {
			if value != "" && (len(value) > 512 || strings.TrimSpace(value) != value) {
				return errors.New("scope role " + name + " must be a trimmed catalog database name no longer than 512 bytes")
			}
		}
	}
	return nil
}
func cloneScope(s *seam.PalaceBootstrapScope) *seam.PalaceBootstrapScope {
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

func acceptedCaller(ctx context.Context) (tools.ExecutionContext, seam.AcceptedOrigin, seam.WriterStamp, error) {
	execution := tools.ExecutionContextFrom(ctx)
	if execution.AcceptedOrigin == nil {
		return tools.ExecutionContext{}, seam.AcceptedOrigin{}, seam.WriterStamp{}, errors.New("no host conversation context")
	}
	origin := *execution.AcceptedOrigin
	if origin.Kind != seam.WriterKindLocalGUI && origin.Kind != seam.WriterKindWork {
		return tools.ExecutionContext{}, seam.AcceptedOrigin{}, seam.WriterStamp{}, errors.New("unsupported accepted origin")
	}
	writer, _ := seam.WriterFrom(ctx)
	if origin.Work != nil {
		work := *origin.Work
		origin.Work = &work
	}
	return execution, origin, writer, nil
}

func encode(value response) (tools.ToolResult, error) { return tools.JSONResult(value) }
func invalid(message string) (tools.ToolResult, error) {
	out, err := tools.JSONResult(struct {
		Error string `json:"error"`
	}{message})
	out.IsError = true
	return out, err
}
func failure(message string, cause error) (tools.ToolResult, error) {
	return failureWithPredecessor("unavailable", "", nil, message, cause)
}
func failureWithPredecessor(phase string, requestID seam.OpaqueID, pred *predecessor, message string, cause error) (tools.ToolResult, error) {
	ce := compactError{Message: message}
	var typed seam.TypedError
	var typedPtr *seam.TypedError
	if errors.As(cause, &typed) {
		ce.Code, ce.Cause = typed.Code, boundedCause(typed.UnderlyingCause)
		if message := boundedText(typed.Message); message != "" {
			ce.Message = message
		}
	} else if errors.As(cause, &typedPtr) && typedPtr != nil {
		ce.Code, ce.Cause = typedPtr.Code, boundedCause(typedPtr.UnderlyingCause)
		if message := boundedText(typedPtr.Message); message != "" {
			ce.Message = message
		}
	} else if cause != nil {
		ce.Cause = &compactCause{Type: boundedText(reflect.TypeOf(cause).String())}
	}
	out, err := tools.JSONResult(response{Action: ToolName, Phase: phase, RequestID: requestID, Predecessor: pred, Error: &ce})
	out.IsError = true
	return out, err
}
func boundedCause(value seam.UnderlyingCause) *compactCause {
	return &compactCause{Source: boundedText(value.Source), Type: boundedText(value.Type), Message: boundedText(value.Message)}
}
func boundedText(value string) string {
	value = strings.TrimSpace(value)
	var out strings.Builder
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if out.Len()+len(string(r)) > 256 {
			break
		}
		out.WriteRune(r)
	}
	return out.String()
}
