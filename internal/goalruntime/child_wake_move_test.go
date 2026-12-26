package goalruntime

import (
	"context"

	"testing"

	"github.com/jeffpierce/gormlin/internal/conversation"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func pendingWakes(t *testing.T, c *conversation.Store, chat seam.ConversationCoordinate) int {
	t.Helper()
	page, err := c.ReadPendingWakes(context.Background(), chat.StandingAgentID, chat.ConversationID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	return len(page.Wakes)
}
