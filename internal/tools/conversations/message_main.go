package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/tools/notify"
)

type MainMessageSender interface {
	SendMainMessage(ctx, lifetime context.Context, principal, sender, target seam.OpaqueID, text, urgency string) (seam.InboxItem, error)
}

func MessageMainMember(lifetime context.Context, store MainMessageSender, alerts notify.Alerts, log *slog.Logger) tools.Member {
	return tools.Member{Implicit: "message_main", Def: tools.ToolDefinition{
		Name:        "message_main",
		Description: "Send another standing agent a message in its current Main. If they are busy it reaches them at their next tool call; what is still waiting when their turn ends starts one next turn. Supply standing_agent_id and non-empty text (up to 16 KiB). Urgency defaults to normal. Urgent also raises an operator alert and does not interrupt the recipient.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"standing_agent_id":{"type":"string"},"text":{"type":"string"},"urgency":{"type":"string","enum":["normal","urgent"]}},"required":["standing_agent_id","text"],"additionalProperties":false}`),
	}, Handler: messageMainHandler(lifetime, store, alerts, log)}
}

func messageMainHandler(lifetime context.Context, store MainMessageSender, alerts notify.Alerts, log *slog.Logger) tools.RichHandler {
	if log == nil {
		log = slog.Default()
	}
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		exec := tools.ExecutionContextFrom(ctx)
		var request struct {
			Target  seam.OpaqueID   `json:"standing_agent_id"`
			Text    string          `json:"text"`
			Urgency json.RawMessage `json:"urgency"`
		}
		decodeErr := json.Unmarshal(call.Arguments, &request)
		audit := log.With("module", "agents", "receipt", true, "operation_id", exec.OperationID,
			"tool_call_id", call.ID, "sender_id", exec.StandingAgentID, "target_id", request.Target)
		refuse := func(err error) (tools.ToolResult, error) {
			var failure seam.TypedError
			if !errors.As(err, &failure) {
				failure = mainUnavailable("message_main_admission_failed", "The host could not queue the message. Check the host log for the admission cause.")
			}
			audit.WarnContext(ctx, "agents.message_main.refused", "code", failure.Code, "cause", failure.UnderlyingCause.Type)
			result, encodeErr := tools.JSONResult(failure)
			result.IsError = true
			return result, encodeErr
		}
		urgency := "normal"
		if request.Urgency != nil {
			urgency = ""
			if err := json.Unmarshal(request.Urgency, &urgency); err != nil {
				urgency = ""
			}
		}
		switch {
		case len(request.Text) > 16*1024:
			return refuse(mainUnavailable("message_main_text_too_long", "Message text must be at most 16 KiB."))
		case decodeErr != nil || request.Target == "" || strings.TrimSpace(request.Text) == "":
			return refuse(mainUnavailable("message_main_input_required", "Supply standing_agent_id and non-empty text."))
		case urgency != "normal" && urgency != "urgent":
			return refuse(mainUnavailable("message_main_urgency_invalid", "Urgency must be normal or urgent."))
		}
		if exec.AcceptedOrigin == nil || store == nil || lifetime == nil || lifetime.Err() != nil || (urgency == "urgent" && alerts == nil) {
			return refuse(mainUnavailable("message_main_unavailable", "Main messaging is unavailable."))
		}
		item, err := store.SendMainMessage(ctx, lifetime, exec.AcceptedOrigin.Endpoint.PrincipalID, exec.StandingAgentID, request.Target, request.Text, urgency)
		if err != nil {
			return refuse(err)
		}
		audit.InfoContext(ctx, "agents.message_main.accepted", "conversation_id", item.ConversationID, "item_id", item.ItemID,
			"bytes", len(request.Text), "urgency", urgency)
		if urgency == "urgent" {
			eventID := "agent-message:" + string(item.ItemID)
			alerts.Record(seam.AlertEvent{ID: eventID, EventKind: seam.AlertAgentNotify,
				Source: "agent:" + string(exec.StandingAgentID), Title: "Urgent message from " + item.AgentMessage.SenderName,
				Reason: "Sent to " + string(request.Target) + "'s Main.", ConversationID: string(item.ConversationID),
				OperationID: string(exec.OperationID), ObservedAt: item.CreatedAt.UTC().Format(time.RFC3339Nano)})
			audit.InfoContext(ctx, "agents.message_main.alert_recorded", "event_id", eventID, "item_id", item.ItemID)
		}
		return tools.JSONResult(struct {
			ItemID         seam.OpaqueID `json:"item_id"`
			ConversationID seam.OpaqueID `json:"conversation_id"`
			Urgency        string        `json:"urgency"`
		}{item.ItemID, item.ConversationID, urgency})
	}
}
