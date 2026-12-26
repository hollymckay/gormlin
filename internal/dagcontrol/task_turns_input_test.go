package dagcontrol_test

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

// worker is the conversation of a task's worker as an open chat.
func (r *turnRig) worker(key string) seam.AttachmentCoordinate {
	r.t.Helper()
	opened, err := r.conversations.ResumeConversation(r.ctx, seam.ResumeConversationCommand{CatalogActionOwner: seam.CatalogActionOwner{CommandID: seam.NewOpaqueID(), Endpoint: r.endpoint}, ConversationID: r.provider.seen(key)[0].conversation})
	if err != nil {
		r.t.Fatal(err)
	}
	return seam.AttachmentCoordinate{Endpoint: r.endpoint, AttachmentID: opened.Attachment.AttachmentID, AttachmentRevision: opened.Attachment.Revision, ConversationID: opened.Conversation.ConversationID}
}
