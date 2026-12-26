package jobs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobcontrol"
	"github.com/jeffpierce/gormlin/internal/joboutput"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	jobtools "github.com/jeffpierce/gormlin/internal/tools/jobs"
)

type edgePart struct {
	Start    int64   `json:"start"`
	End      int64   `json:"end"`
	Source   string  `json:"source"`
	Gap      bool    `json:"gap"`
	Data     []byte  `json:"data_base64"`
	Text     *string `json:"text_utf8"`
	Fragment string  `json:"utf8_fragment"`
}

type edgePage struct {
	NextCursor int64      `json:"next_cursor"`
	HasMore    bool       `json:"has_more"`
	Parts      []edgePart `json:"parts"`
}

type edgeOffer struct {
	source seam.JobOutputSource
	data   string
}

// capturedJob offers each write in order to a real job capture, finishes it,
// and returns a reader that calls the real jobs tool's output action.
func capturedJob(t *testing.T, offers []edgeOffer) func(cursor int64, maxBytes int) (edgePage, string) {
	t.Helper()
	h, err := homes.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = h.CloseWithin(ctx)
	})
	ctx := acceptedContext("local-gui")
	repo := jobs.NewStore(h, nil)
	out := joboutput.NewStore(h, objects.Store{}, repo, nil)
	owner := seam.HostProcessIdentity{MachineID: "machine", PID: 1, CreationToken: "owner"}
	authority, err := jobcontrol.New(jobcontrol.Options{Store: repo, OutputStore: out, Launcher: unusedLauncher{}, Owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	admitted, err := repo.Admit(ctx, seam.JobStartIntent{Owner: owner, Producer: seam.JobProducer{
		Kind: "agent", PrincipalID: "principal", HostID: "host", OperationID: "operation",
		ToolCallID: "edge-fragment", ConversationID: "conversation", StandingAgentID: "standing",
		ConfigRevision: seam.ConfigRevisionInt(1),
	}, Command: seam.JobCommand{Executable: "/usr/bin/go"}})
	if err != nil {
		t.Fatal(err)
	}
	capture, err := out.Open(ctx, admitted.Job.JobTarget, owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range offers {
		capture.Offer(o.source, []byte(o.data))
	}
	if _, err := capture.Finish(ctx, true); err != nil {
		t.Fatal(err)
	}
	handler := jobtools.Handler(nil, authority, nil)
	return func(cursor int64, maxBytes int) (edgePage, string) {
		t.Helper()
		result, err := handler(ctx, tools.ToolCall{ID: "read", Arguments: json.RawMessage(fmt.Sprintf(
			`{"action":"output","job_id":%q,"job_attempt_id":%q,"cursor":%d,"max_bytes":%d}`,
			admitted.Job.JobID, admitted.Job.JobAttemptID, cursor, maxBytes))})
		if err != nil {
			t.Fatal(err)
		}
		var page edgePage
		if err := json.Unmarshal([]byte(result.Content), &page); err != nil {
			t.Fatal(err)
		}
		return page, result.Content
	}
}

// Reported by Dot on PR #49 at 9bf2171 (gormlin_bugs:636 a): stderr "x"
// first, then stdout 0x80 "OK". Read from cursor 0, stdout has no earlier
// byte, so its 0x80 at [1,2) is binary, not possibly inside a character.
func TestAStreamsFirstByteIsKnownWhenThatStreamHasNoEarlierByte(t *testing.T) {
	read := capturedJob(t, []edgeOffer{{seam.JobStderr, "x"}, {seam.JobStdout, "\x80OK"}})
	page, raw := read(0, 65536)
	var got []string
	for _, part := range page.Parts {
		switch {
		case part.Fragment != "":
			got = append(got, fmt.Sprintf("%s %d-%d fragment %s", part.Source, part.Start, part.End, part.Fragment))
		case part.Text != nil:
			got = append(got, fmt.Sprintf("%s %d-%d text %q", part.Source, part.Start, part.End, *part.Text))
		default:
			got = append(got, fmt.Sprintf("%s %d-%d binary", part.Source, part.Start, part.End))
		}
	}
	want := `stderr 0-1 text "x"; stdout 1-2 binary; stdout 2-4 text "OK"`
	if strings.Join(got, "; ") != want {
		t.Fatalf("parts:\n got %s\nwant %s\n%s", strings.Join(got, "; "), want, raw)
	}
}

// Reported by Dot on PR #49 at 9bf2171 (gormlin_bugs:636 b): a finished
// capture of just F0 9F. From cursor 0 both bytes are binary, since the
// character never finished; reading from cursor 1 must say the same about
// 9F instead of starts_inside_a_character.
func TestAnUnfinishedCharacterInCompleteOutputIsBinaryFromAnyCursor(t *testing.T) {
	read := capturedJob(t, []edgeOffer{{seam.JobStdout, "\xf0\x9f"}})
	for _, cursor := range []int64{0, 1} {
		page, raw := read(cursor, 65536)
		for _, part := range page.Parts {
			if part.Fragment != "" || part.Text != nil {
				t.Fatalf("cursor %d: %d-%d is not binary (fragment %q): %s", cursor, part.Start, part.End, part.Fragment, raw)
			}
		}
		if len(page.Parts) == 0 || page.Parts[len(page.Parts)-1].End != 2 {
			t.Fatalf("cursor %d: page does not cover the capture: %s", cursor, raw)
		}
	}
}
