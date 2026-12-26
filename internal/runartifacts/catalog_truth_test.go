package runartifacts

import (
	"context"
	"encoding/json"

	"os"

	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type truthSources struct {
	unavailableSources
	publicationErr, reviewErr error
}

func (s *truthSources) ReadRun(context.Context, seam.OpaqueID) (RunInfo, error) {
	return RunInfo{Principal: "p", Revision: 1}, nil
}
func (s *truthSources) Publications(context.Context, seam.OpaqueID) ([]json.RawMessage, error) {
	return nil, s.publicationErr
}
func (s *truthSources) ReviewProposals(context.Context, string, seam.OpaqueID) ([]ProposalRow, error) {
	return nil, s.reviewErr
}
func (s *truthSources) LogExports(context.Context, string, seam.OpaqueID) ([]LogExportRow, error) {
	return nil, nil
}

type truthJobs struct{ CommandJobs }

func (truthJobs) JobsForRun(context.Context, seam.OpaqueID) ([]seam.JobRecord, error) {
	return nil, nil
}

type truthTranscripts struct{ missing bool }

func (s *truthTranscripts) ResolveRunTranscriptTargets(context.Context, seam.OpaqueID) ([]seam.RunTranscriptTarget, error) {
	return []seam.RunTranscriptTarget{{RunID: "r", ConversationID: "first", StandingAgentID: "a"}, {RunID: "r", ConversationID: "later", StandingAgentID: "a"}}, nil
}
func (s *truthTranscripts) ArtifactTranscript(_ context.Context, c seam.ConversationCoordinate) (seam.ConversationCoordinate, int64, error) {
	if c.ConversationID == "first" && s.missing {
		return c, 0, os.ErrNotExist
	}
	c.HeadID, c.Generation = "head", 1
	return c, 100, nil
}
func (s *truthTranscripts) ReadArtifactTranscript(_ context.Context, id seam.OpaqueID, _ int64) ([]byte, bool, error) {
	if id == "first" && s.missing {
		return nil, false, os.ErrNotExist
	}
	return []byte("original transcript"), false, nil
}

func truthQuery(t *testing.T, s *Store) seam.RunArtifactsReply {
	t.Helper()
	got, err := s.QueryRunArtifacts(context.Background(), seam.SurfaceEndpoint{PrincipalID: "p"}, seam.RunArtifactsQuery{RunID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	return got
}
