package seam

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// InboxContent is the model input of one delivered batch. A batch carrying
// two or more child results opens with their digest (inbox_digest.go).
func InboxContent(items []InboxItem) Content {
	return InboxPart(items, len(items) > 1, false)
}

// InboxPart is InboxContent for part of a turn. An item from anyone but the
// operator has a line that names its author; the operator's has one when the
// turn is shared, that is, when it holds more than this one message. follows
// says that text stands before the part.
func InboxPart(items []InboxItem, shared, follows bool) Content {
	var content Content
	add := func(text string, host bool) {
		if follows || len(content.Blocks) > 0 {
			text = "\n\n" + text
		}
		content.Blocks = append(content.Blocks, ContentBlock{Type: ContentBlockText, Text: text, HostPromptMetadata: host})
	}
	var imageFailures []string
	imageFailuresAdded := false
	addImageFailures := func() {
		if imageFailuresAdded || len(imageFailures) == 0 {
			return
		}
		imageFailuresAdded = true
		var note strings.Builder
		note.WriteString("Host: the operator did not see these images:\n")
		for i, line := range imageFailures {
			if i == 10 {
				fmt.Fprintf(&note, "and %d more image failures\n", len(imageFailures)-10)
				break
			}
			note.WriteString(line)
			note.WriteByte('\n')
		}
		add(note.String(), true)
	}
	if digest, ok := ChildResultDigest(items); ok {
		content.Blocks = append(content.Blocks, digest)
	}
	for _, item := range items {
		if item.IsHostImageNote() {
			imageFailures = append(imageFailures, strings.TrimPrefix(item.Content.Blocks[0].Text, "Host: "))
			continue
		}
		addImageFailures()
		if message := item.AgentMessage; message != nil {
			label := fmt.Sprintf("Message from %s (%s), another standing agent. Urgency: %s. Sent: %s. Inbox item: %s.",
				message.SenderName, message.SenderID, message.Urgency, item.CreatedAt.UTC().Format(time.RFC3339Nano), item.ItemID)
			if item.EditedBy != "" {
				label += " Edited by the operator."
			}
			add(label+"\n", false)
		} else if item.Origin != InboxOriginOperator || item.SourceRef != "" {
			source := item.SourceRef
			if item.Origin == InboxOriginGoal {
				source = "goal " + source
			}
			label := fmt.Sprintf("Message from %s (inbox item %s)", source, item.ItemID)
			if item.EditedBy != "" {
				label += "; edited by the operator"
			}
			add(label+":\n", false)
		} else if shared {
			add(fmt.Sprintf("Message from the operator (inbox item %s):\n", item.ItemID), false)
		}

		content.Blocks = append(content.Blocks, item.Content.Blocks...)
	}
	addImageFailures()
	return content
}

// InboxOrigin says who put an inbox item in the queue.
type InboxOrigin string

const (
	InboxOriginOperator InboxOrigin = "operator"
	InboxOriginAgent    InboxOrigin = "agent"
	InboxOriginJob      InboxOrigin = "job"
	InboxOriginGoal     InboxOrigin = "goal"
	InboxOriginWake     InboxOrigin = "wake"
	InboxOriginDAGHold  InboxOrigin = "dag_hold"
)

// InboxState is where an inbox item is in its delivery.
type InboxState string

const (
	InboxStatePending   InboxState = "pending"
	InboxStatePreparing InboxState = "preparing"
	InboxStateDelivered InboxState = "delivered"
	InboxStateFailed    InboxState = "failed"
	InboxStateRemoved   InboxState = "removed"
	InboxStateCancelled InboxState = "cancelled"
)

// InboxCauseWaitsForRequest is the cause of a pending item whose request was
// refused: it goes along with the conversation's next request, and does not
// start a turn by itself.
const InboxCauseWaitsForRequest = "waits_for_next_request"

// WaitsForRequest reports a pending item that starts no turn of its own.
func (item InboxItem) WaitsForRequest() bool {
	return item.State == InboxStatePending && item.Cause == InboxCauseWaitsForRequest
}

// InboxBoundary is the model-turn boundary an item is prepared to cross.
type InboxBoundary string

const (
	InboxBoundaryToolRound InboxBoundary = "tool_round"
)

// Inbox messages belong to a conversation, never an observed operation generation.
// Boot puts back the items the inbox queue log holds open (queued, with no settle line).
// Preparing is an immutable reservation, not evidence of model receipt.
type InboxItem struct {
	Provenance           *TranscriptProvenance `json:"provenance,omitempty"`
	ItemID               OpaqueID              `json:"item_id"`
	InterruptOperationID OpaqueID              `json:"interrupt_operation_id,omitempty"`
	ConversationID       OpaqueID              `json:"conversation_id"`
	Origin               InboxOrigin           `json:"origin"`
	Transport            string                `json:"transport,omitempty"`
	EditedBy             OpaqueID              `json:"edited_by,omitempty"`
	SourceRef            string                `json:"source_ref,omitempty"`
	DAGHold              *InboxDAGHold         `json:"dag_hold,omitempty"`
	AgentMessage         *InboxAgentMessage    `json:"agent_message,omitempty"`
	ChildResult          *InboxChildResult     `json:"child_result,omitempty"`
	Content              Content               `json:"content"`
	State                InboxState            `json:"state"`
	Revision             int64                 `json:"revision"`
	ArrivalSequence      int64                 `json:"arrival_sequence"`
	CreatedAt            time.Time             `json:"created_at"`
	OperationID          OpaqueID              `json:"operation_id,omitempty"`
	Boundary             InboxBoundary         `json:"boundary,omitempty"`
	Sequence             uint64                `json:"sequence,omitempty"`
	Cause                string                `json:"cause,omitempty"`
	Send                 *SendCommand          `json:"-"`
	// TaskOriginID is the Jobs attempt a steer was sent to, whoever wrote it.
	TaskOriginID OpaqueID `json:"-"`
}

// IsHostImageNote recognizes the host-only inbox representation. SourceRef is
// assigned by host code and is not accepted from the inbox wire request.
func (item InboxItem) IsHostImageNote() bool {
	return item.Origin == InboxOriginWake && item.SourceRef == "Host" && len(item.Content.Blocks) == 1 &&
		item.Content.Blocks[0].Type == ContentBlockText && strings.HasPrefix(item.Content.Blocks[0].Text, "Host: the operator did not see image ")
}

// InboxDelivery associates a source item with its actual shared model operation.
// Several source items can truthfully name the same acceptance and result.
type InboxDelivery struct {
	Item     InboxItem `json:"item"`
	Accepted *Accepted `json:"accepted,omitempty"`
	Result   *Result   `json:"result,omitempty"`
}

type InboxActivationStore interface {
	ListPendingInboxOwners(context.Context, SurfaceEndpoint) ([]AttachmentCoordinate, error)
	// RestoreDurableInbox puts the saved inbox queue's waiting items back
	// once per process, before the pending owners are listed.
	RestoreDurableInbox(context.Context) error
}

type InboxSubmit struct {
	InterruptOperationID OpaqueID           `json:"-"`
	FallbackBinding      *BindingCoordinate `json:"-"`
	FallbackRouteModel   *RouteModelIntent  `json:"-"`
	// ExactTarget is set by page ingress after resolving its open attachment.
	ExactTarget bool `json:"-"`
	// HostAuthored is set only by host code, never by the inbox wire request.
	HostAuthored bool `json:"-"`
	// HostSourceRef is a host-owned retained source label for ordinary inbox items.
	HostSourceRef string `json:"-"`
	AttachmentCoordinate
	ItemID     OpaqueID          `json:"item_id"`
	Content    Content           `json:"content"`
	Mode       string            `json:"mode"`
	RouteModel *RouteModelIntent `json:"route_model,omitempty"`
	// OnQueued is called once the item's line is saved in the inbox queue log,
	// before it is stored as a claimable inbox item; a line that did not save
	// never calls it. Send now uses it to cancel the running turn. The
	// non-exact route also cancels when its grace timer runs out first, so a
	// slow write cannot keep the turn running; that cancel can come before the
	// write returns, and a write that then fails leaves the turn cancelled and
	// the message refused to its sender.
	OnQueued func() `json:"-"`
}

type InboxControlSubmission struct {
	Item    InboxItem
	Command LiveControlCommand
	Owner   AttachmentCoordinate
}
type InboxControlStore interface {
	SubmitInboxControl(context.Context, LiveControlBegin) (InboxControlSubmission, error)
}

type InboxMutation struct {
	AttachmentCoordinate
	ItemID           OpaqueID `json:"item_id"`
	ExpectedRevision int64    `json:"expected_revision"`
	Content          Content  `json:"content"`
}

type InboxBatch struct {
	Items    []InboxItem
	Turn     *WorkingTurn
	Revision uint64
}

type InboxStore interface {
	SubmitInbox(context.Context, InboxSubmit) (InboxItem, error)
	ListInbox(context.Context, AttachmentCoordinate) ([]InboxItem, error)
	EditInbox(context.Context, InboxMutation, bool) (InboxItem, error)
	PrepareInboxTurn(context.Context, LiveControlTarget, uint64) (InboxBatch, error)
	PrepareInboxStart(context.Context, OpaqueID) ([]InboxItem, error)
	FinishInbox(context.Context, []OpaqueID, OpaqueID, InboxState, string) error
	BindInboxAttempt(context.Context, []OpaqueID, OpaqueID, OpaqueID) error
	RecoverInbox(context.Context, OpaqueID, []OpaqueID) error
}

// InboxInterruptStore durably binds a Send-now interrupt to the exact batch
// already pending when the host captures its active operation target.
type InboxInterruptStore interface {
	CapturePendingInboxInterrupt(context.Context, AttachmentCoordinate, OpaqueID) (InboxInterruptCapture, error)
}

type InboxStopIntent string

const (
	InboxStopIntentStop      InboxStopIntent = "stop"
	InboxStopIntentInterrupt InboxStopIntent = "interrupt"
)

type InboxInterruptCapture struct {
	PendingItemIDs     []OpaqueID `json:"pending_item_ids"`
	MatchedItemIDs     []OpaqueID `json:"matched_item_ids"`
	SkippedPriorIntent int        `json:"skipped_prior_intent"`
}

// Conversation notices are presentation evidence, never model input. Repeated
// occurrences share a condition row while retaining their individual identity.
type ConversationNoticeOccurrence struct {
	EventID    OpaqueID  `json:"event_id"`
	ObservedAt time.Time `json:"observed_at"`
}
type ConversationNotice struct {
	NoticeID          OpaqueID                       `json:"notice_id"`
	ConversationID    OpaqueID                       `json:"conversation_id"`
	Code              string                         `json:"code"`
	Message           string                         `json:"message"`
	AnchorOperationID OpaqueID                       `json:"anchor_operation_id,omitempty"`
	Generation        int64                          `json:"generation"`
	Sequence          float64                        `json:"sequence"`
	Historical        bool                           `json:"historical"`
	Occurrences       []ConversationNoticeOccurrence `json:"occurrences"`
}
type ConversationNoticeStore interface {
	RecordConversationNotice(context.Context, AttachmentCoordinate, ConversationNotice, OpaqueID) (ConversationNotice, error)
	ListConversationNotices(context.Context, AttachmentCoordinate) ([]ConversationNotice, error)
}

// InboxChangedSchema is the frame schema recorded when an inbox item settles
// inside the operation that owns it.
const InboxChangedSchema = "gormlin.conversation.inbox.changed.v1"

// InboxChangedEvent is the body of that frame.
type InboxChangedEvent struct {
	Item InboxItem `json:"item"`
}

type inboxDeliveryDiagnosticOwnerKey struct{}

// WithInboxDeliveryDiagnosticOwner identifies a caller that will report any
// FinishInbox error itself. The store returns the full cause without raising
// a second operator alert for the same write.
func WithInboxDeliveryDiagnosticOwner(ctx context.Context) context.Context {
	return context.WithValue(ctx, inboxDeliveryDiagnosticOwnerKey{}, true)
}

func HasInboxDeliveryDiagnosticOwner(ctx context.Context) bool {
	owned, _ := ctx.Value(inboxDeliveryDiagnosticOwnerKey{}).(bool)
	return owned
}
