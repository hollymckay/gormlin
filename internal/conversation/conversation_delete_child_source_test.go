package conversation

import (
	"context"
	"testing"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestDeleteConversationAllowsChildWithoutWorkEvidence(t *testing.T) {
	s, _, dispatch, _, _ := workStopFixture(t)
	job, err := s.homes.Jobs.Read(string(dispatch.command.WorkOriginID))
	if err != nil {
		t.Fatal(err)
	}
	job.State = jobfiles.StateDone
	if err = s.homes.Jobs.Write(job); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteConversation(context.Background(), seam.ConversationArchiveCommand{ConversationID: dispatch.command.Target.ConversationID, By: "operator"}); err != nil {
		t.Fatalf("child without retained work evidence was unnecessarily held: %v", err)
	}
}
