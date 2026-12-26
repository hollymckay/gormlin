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

// Observed 2026-12-07 (Jeff): jobs output returned plain UTF-8 command output
// only as data_base64, unreadable in practice, and cut pages mid-line. Every
// UTF-8 part now carries text_utf8 (and no base64), each page with more after
// it ends on a line end, and the pages join back to the exact output.
func TestJobsOutputPagesUTF8AsTextOnLineEnds(t *testing.T) {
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
		ToolCallID: "text-pages", ConversationID: "conversation", StandingAgentID: "standing",
		ConfigRevision: seam.ConfigRevisionInt(1),
	}, Command: seam.JobCommand{Executable: "/usr/bin/go"}})
	if err != nil {
		t.Fatal(err)
	}
	capture, err := out.Open(ctx, admitted.Job.JobTarget, owner)
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	for i := range 200 {
		line := fmt.Sprintf("ok  \tgithub.com/example/pkg%03d\t0.%03ds — résumé\n", i, i)
		want.WriteString(line)
		capture.Offer(seam.JobStdout, []byte(line))
	}
	if _, err := capture.Finish(ctx, true); err != nil {
		t.Fatal(err)
	}
	handler := jobtools.Handler(nil, authority, nil)
	var got strings.Builder
	cursor := int64(0)
	for pages := 0; ; pages++ {
		if pages > 1000 {
			t.Fatal("pages did not end")
		}
		result, err := handler(ctx, tools.ToolCall{ID: "read", Arguments: json.RawMessage(fmt.Sprintf(
			`{"action":"output","job_id":%q,"job_attempt_id":%q,"cursor":%d,"max_bytes":1000}`, admitted.Job.JobID, admitted.Job.JobAttemptID, cursor))})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(result.Content, "data_base64") {
			t.Fatalf("UTF-8 output came as base64: %.200s", result.Content)
		}
		var page struct {
			NextCursor int64 `json:"next_cursor"`
			HasMore    bool  `json:"has_more"`
			Parts      []struct {
				Text *string `json:"text_utf8"`
			} `json:"parts"`
		}
		if err := json.Unmarshal([]byte(result.Content), &page); err != nil {
			t.Fatal(err)
		}
		var text strings.Builder
		for _, part := range page.Parts {
			if part.Text == nil {
				t.Fatalf("part without text_utf8: %.200s", result.Content)
			}
			text.WriteString(*part.Text)
		}
		if page.HasMore && !strings.HasSuffix(text.String(), "\n") {
			t.Fatalf("page at cursor %d ends mid-line: %q", cursor, text.String()[max(0, text.Len()-40):])
		}
		got.WriteString(text.String())
		if !page.HasMore {
			break
		}
		cursor = page.NextCursor
	}
	if got.String() != want.String() {
		t.Fatalf("paged text (%d bytes) is not the output (%d bytes)", got.Len(), want.Len())
	}
}
