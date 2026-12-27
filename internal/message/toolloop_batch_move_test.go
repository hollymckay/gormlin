package message

// A batch of a quick call and a long foreground command: the quick result must
// reach the model without waiting for the command, and the command's job goes
// on in the background (seam.BatchFirstDone, internal/jobcontrol/batch_move.go).
// The command is this test binary re-run as a 20 s sleeper, on a real job
// authority and launcher, so the move is the shipped one.

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobcontrol"
	"github.com/jeffpierce/gormlin/internal/joboutput"
	"github.com/jeffpierce/gormlin/internal/jobprocess"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const batchSleeperEnv = "GORMLIN_BATCH_SLEEPER"

// TestBatchSleeper is the 20 s command; it does nothing in an ordinary run.
func TestBatchSleeper(t *testing.T) {
	if os.Getenv(batchSleeperEnv) == "" {
		t.Skip("helper process of TestBatchMovesLongCommandToBackground")
	}
	time.Sleep(20 * time.Second)
}

type batchJobSources struct{}

func (batchJobSources) QualifyJobProducer(_ context.Context, p seam.JobProducer) (seam.JobProducer, seam.JobParent, error) {
	return p, seam.JobParent{OperationID: "operation", CommandID: "command", UsageAttemptID: "usage",
		Conversation:   seam.ConversationCoordinate{ConversationID: "conversation", StandingAgentID: "agent"},
		Binding:        seam.WorkBindingIntent{ModelBindingID: "binding"},
		ConfigRevision: seam.ConfigRevisionInt(1)}, nil
}

func (batchJobSources) QualifyJobActor(_ context.Context, a seam.JobControlActor) (seam.JobControlActor, error) {
	return a, nil
}

func TestBatchMovesLongCommandToBackground(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	store := jobs.NewStore(h, log)
	authority, err := jobcontrol.New(jobcontrol.Options{Store: store, Sources: batchJobSources{},
		OutputStore: joboutput.NewStore(h, objects.Store{Root: t.TempDir()}, store, log),
		Launcher:    jobprocess.NewWithLogger(log),
		Owner:       seam.HostProcessIdentity{MachineID: "m", PID: 1, CreationToken: "t"}, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authority.Close(context.Background()) })

	jobTarget := make(chan seam.JobTarget, 1)
	registry := tools.NewRegistry()
	registry.Register(tools.ToolDefinition{Name: "quick_batch"}, func(context.Context, tools.ToolCall) (string, error) {
		return "quick result", nil
	})
	// The command call does what the exec tool does: start a foreground job and
	// wait for it with the context the tool loop gave the call.
	registry.Register(tools.ToolDefinition{Name: "command_batch"}, func(ctx context.Context, call tools.ToolCall) (string, error) {
		actor := seam.JobControlActor{Endpoint: seam.SurfaceEndpoint{PrincipalID: "p", HostID: "h"},
			OperationID: "operation", ToolCallID: seam.OpaqueID(call.ID)}
		producer := seam.JobProducer{PrincipalID: "p", HostID: "h", Kind: "agent", ConversationID: "conversation",
			StandingAgentID: "agent", OperationID: "operation", UsageAttemptID: "usage", ToolCallID: seam.OpaqueID(call.ID),
			ConfigRevision: seam.ConfigRevisionInt(1)}
		_, parent, _ := batchJobSources{}.QualifyJobProducer(ctx, producer)
		spec := seam.JobProcessSpec{Executable: os.Args[0], Args: []string{"-test.run=^TestBatchSleeper$"},
			Env: append(os.Environ(), batchSleeperEnv+"=1"), Workdir: t.TempDir()}
		admission, err := authority.StartForeground(ctx, ctx, seam.JobStartIntent{Producer: producer,
			Command: seam.JobCommand{Command: "sleeper", Executable: spec.Executable, Argv: spec.Args}},
			spec, seam.JobForegroundIntent{Parent: parent, ExecutionDeadline: time.Now().Add(time.Minute)})
		if err != nil {
			return "", err
		}
		jobTarget <- admission.Job.JobTarget
		result, err := authority.WaitForeground(ctx, actor, admission.Waiter.JobWaiterIdentity)
		if err != nil {
			return "", err
		}
		return "command waiter " + string(result.Waiter.State), nil
	})

	_, wrapped := newBatchProbeSink()
	var parts []seam.ContentBlock
	started := time.Now()
	done := make(chan error, 1)
	go func() {
		_, got, err := RunToolLoop(fullTierCtx(), ToolLoopParams{Sink: wrapped, Registry: registry, Log: log,
			Redispatch: func(_ context.Context, p []seam.ContentBlock) (ToolLoopOutcome, error) {
				parts = p
				return ToolLoopOutcome{StopReason: StopReasonEndTurn}, nil
			},
		}, ToolLoopOutcome{StopReason: StopReasonToolUse, ToolCalls: []tools.ToolCall{
			{ID: "call-command", Name: "command_batch"}, {ID: "call-quick", Name: "quick_batch"}}})
		_ = got
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the batch still waits for its 20 s command after 15 s")
	}
	if elapsed := time.Since(started); elapsed > 6*time.Second {
		t.Fatalf("batch took %v, want under 6 s", elapsed)
	}
	var texts []string
	for _, part := range parts {
		texts = append(texts, textOf(part))
	}
	all := strings.Join(texts, "\n")
	if !strings.Contains(all, "quick result") || !strings.Contains(all, "command waiter transferred") {
		t.Fatalf("results %q, want the quick result and the moved command", all)
	}
	target := <-jobTarget
	status, err := authority.Status(context.Background(), seam.JobControlActor{Endpoint: seam.SurfaceEndpoint{PrincipalID: "p", HostID: "h"}}, target)
	if err != nil {
		t.Fatal(err)
	}
	if status.Job.State == seam.JobTerminal {
		t.Fatalf("the command's job ended with the batch: %+v", status.Job)
	}
}
