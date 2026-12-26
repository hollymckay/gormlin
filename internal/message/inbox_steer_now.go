package message

import (
	"context"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type inboxSteerStore interface {
	PrepareInboxSteer(ctx context.Context, conversation, operation, item seam.OpaqueID) (seam.InboxItem, bool, error)
	FinishInbox(ctx context.Context, ids []seam.OpaqueID, operation seam.OpaqueID, state seam.InboxState, cause string) error
}

// steerSubmittedInbox gives a message the person sent while a turn is running
// to that turn now, when the provider can take input mid-turn. It returns
// true when the provider took it. Otherwise the message stays queued and is
// delivered at the operation's next boundary, as on routes whose turns the
// host drives itself.
func (a *Authority) steerSubmittedInbox(ctx context.Context, item seam.InboxItem) bool {
	if item.State != seam.InboxStatePending || item.Origin != seam.InboxOriginOperator || item.InterruptOperationID != "" {
		return false
	}
	if _, ok := steerableText(item.Content); !ok {
		return false
	}
	store, ok := a.store.(inboxSteerStore)
	operation := a.conversationOperation(item.ConversationID, "")
	if !ok || operation == "" || a.live == nil {
		return false
	}
	_, current, handle, err := a.snapshotLiveInvocation(ctx, operation)
	if err != nil || handle == nil || !current.Provider.CanSteer {
		return false
	}
	claimed, prepared, err := store.PrepareInboxSteer(ctx, item.ConversationID, operation, item.ItemID)
	if err != nil || !prepared {
		return false
	}
	// The claimed content is what goes out: the person may have edited it since.
	native, applyErr := seam.ProviderLiveResult{Reason: "edited_not_steerable"}, error(nil)
	if text, ok := steerableText(claimed.Content); ok {
		native, applyErr = handle.Apply(ctx, seam.ProviderLiveCommand{CommandID: item.ItemID, Expected: current.Provider,
			Action: seam.ProviderLiveSteer, Text: text}, func(context.Context) error { return nil })
	}
	// A text the provider may have taken is never left queued: it would
	// arrive a second time when the turn ends.
	delivered := native.Acknowledged || (native.Issued && native.Reason != "steer_rejected")
	state, cause := seam.InboxStateDelivered, ""
	if !delivered {
		state = seam.InboxStatePending
	}
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	finishErr := store.FinishInbox(settle, []seam.OpaqueID{item.ItemID}, operation, state, cause)
	log := a.logWith(operation, current.TraceID)
	reason := native.Reason
	if applyErr != nil && reason == "" {
		reason = applyErr.Error()
	}
	if finishErr != nil {
		log.Error("message sent into the running turn could not be settled", "receipt", true, "item_id", item.ItemID,
			"delivered", delivered, "cause", finishErr.Error(), "effect", "the queued row for this message may be out of date")
	}
	if delivered {
		log.Info("message delivered into the running turn", "receipt", true, "item_id", item.ItemID,
			"acknowledged", native.Acknowledged, "reason", reason)
	} else {
		log.Info("message stays queued for the next boundary", "receipt", true, "item_id", item.ItemID, "provider_refusal", reason)
	}
	return delivered
}

// steerableText is content as one steer; ok is false when a steer cannot carry it.
func steerableText(content seam.Content) (string, bool) {
	text, ok := textOnly(content)
	return text, ok && len(text) <= seam.LiveControlMaxTextBytes
}

// textOnly returns the content's text when it is made of text and nothing else.
func textOnly(content seam.Content) (string, bool) {
	var b strings.Builder
	for _, block := range content.Blocks {
		if block.Type != seam.ContentBlockText {
			return "", false
		}
		b.WriteString(block.Text)
	}
	text := b.String()
	return text, strings.TrimSpace(text) != ""
}
