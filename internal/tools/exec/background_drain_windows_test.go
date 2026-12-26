//go:build windows

package exec

import (
	"context"
	"encoding/json"
	"log/slog"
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
)

func drainAuthority(t *testing.T, w winWorld) (*jobcontrol.Authority, *jobs.Store) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	store := jobs.NewStore(h, log)
	authority, err := jobcontrol.New(jobcontrol.Options{Store: store, Sources: testJobSources{}, OutputStore: joboutput.NewStore(h, objects.Store{Root: t.TempDir()}, store, log),
		Launcher: jobprocess.NewWithLogger(log), Owner: seam.HostProcessIdentity{MachineID: "m", PID: 1, CreationToken: "t"}, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	return authority, store
}

// startDrainJob runs command as an agent's background job through the default
// runtime and the full-tier sandbox, the path the exec tool takes.
func (w winWorld) startDrainJob(t *testing.T, authority *jobcontrol.Authority, command string) seam.JobTarget {
	t.Helper()
	ctx := agentCtx(context.Background(), w.ws, seam.PermissionTierFull)
	p := Params{Command: command, Workdir: w.ws, Background: true}
	prepared, err := w.tool.Prepare(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("runtime %s executable %s confinement %q", prepared.Runtime, prepared.Executable, prepared.Spec.Confinement)
	producer := seam.JobProducer{Kind: "agent", ConversationID: "c", StandingAgentID: "a", OperationID: seam.NewOpaqueID(), ToolCallID: "tc", ConfigRevision: seam.ConfigRevisionString("1")}
	result, err := startBackground(ctx, authority, producer, p, prepared)
	if err != nil {
		t.Fatal(err)
	}
	var admitted BackgroundResult
	if err := json.Unmarshal([]byte(result.Content), &admitted); err != nil {
		t.Fatal(err)
	}
	return seam.JobTarget{JobID: admitted.JobID, JobAttemptID: admitted.JobAttemptID}
}

// waitDrainOutput returns once the inner command has printed, so it is running.
func (w winWorld) waitDrainOutput(t *testing.T, authority *jobcontrol.Authority, actor seam.JobControlActor, target seam.JobTarget) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		status, err := authority.Status(context.Background(), actor, target)
		if err != nil {
			t.Fatal(err)
		}
		if status.Job.State == seam.JobTerminal {
			t.Fatalf("job ended before its inner command printed: outcome %q cause %q\n%s", status.Job.Outcome, status.Job.Cause, processLines(w.logs.String()))
		}
		page, err := authority.Output(context.Background(), actor, seam.JobOutputQuery{JobTarget: target, MaxBytes: 4096})
		if err != nil {
			t.Fatal(err)
		}
		var text strings.Builder
		for _, part := range page.Parts {
			text.Write(part.Data)
		}
		if strings.Contains(text.String(), "inner started") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("inner command did not print within a minute")
}

func waitDrainTerminal(t *testing.T, authority *jobcontrol.Authority, actor seam.JobControlActor, target seam.JobTarget, bound time.Duration) seam.JobRecord {
	t.Helper()
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		status, err := authority.Status(context.Background(), actor, target)
		if err != nil {
			t.Fatal(err)
		}
		if status.Job.State == seam.JobTerminal {
			return status.Job
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("job not terminal within %v", bound)
	return seam.JobRecord{}
}

func exitText(exit *seam.JobProcessExit) string {
	if exit == nil {
		return "<none>"
	}
	data, _ := json.Marshal(exit)
	return string(data)
}

// processLines keeps the job process observations from the captured log.
func processLines(log string) string {
	var kept []string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "module=jobs pid=") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}
