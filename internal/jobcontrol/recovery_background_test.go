package jobcontrol

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/joboutput"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type lineCapture struct {
	mu    sync.Mutex
	lines []string // "LEVEL message"
}

func (c *lineCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *lineCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	c.lines = append(c.lines, r.Level.String()+" "+r.Message)
	c.mu.Unlock()
	return nil
}
func (c *lineCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *lineCapture) WithGroup(string) slog.Handler      { return c }
func (c *lineCapture) count(level slog.Level, message string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, l := range c.lines {
		if l == level.String()+" "+message {
			n++
		}
	}
	return n
}

// recoveryRig has one job left by a dead-or-alive previous owner. container makes it a
// container job that was already running.
func recoveryRig(t *testing.T, container bool, state *atomic.Value, capture *lineCapture) (*Authority, *jobs.Store, seam.JobTarget) {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := homes.Open(t.TempDir(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	store := jobs.NewStore(h, quiet)
	old := seam.HostProcessIdentity{MachineID: "m", PID: 1, CreationToken: "old"}
	intent := seam.JobStartIntent{Owner: old, Producer: seam.JobProducer{Kind: "agent", ConversationID: "c", StandingAgentID: "a", OperationID: "o", ToolCallID: "t", ConfigRevision: seam.ConfigRevisionString("1")}}
	if container {
		intent.Command = seam.JobCommand{ResolvedRuntime: "container:docker", Argv: []string{"run", "--rm", "--name", "gormlin-abc123"}}
	}
	admitted, err := store.Admit(context.Background(), intent)
	if err != nil {
		t.Fatal(err)
	}
	target := admitted.Job.JobTarget
	if container {
		root := seam.HostProcessIdentity{MachineID: "m", PID: 5, CreationToken: "root"}
		if _, err = store.BeginLaunch(context.Background(), target, old); err == nil {
			_, err = store.MarkRunning(context.Background(), target, old, root)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	a, err := New(Options{Store: store, OutputStore: joboutput.NewStore(h, objects.Store{Root: t.TempDir()}, store, quiet), Launcher: noLauncher{},
		Owner: seam.HostProcessIdentity{MachineID: "m", PID: 2, CreationToken: "new"},
		Observe: func(context.Context, seam.HostProcessIdentity) seam.HostProcessObservation {
			return seam.HostProcessObservation{State: state.Load().(string)}
		},
		KillOrphan: func(context.Context, seam.HostProcessIdentity) (seam.OrphanOutcome, error) {
			return seam.OrphanOutcome{Ended: true, Cause: "group_absent"}, nil
		},
		Logger: slog.New(capture)})
	if err != nil {
		t.Fatal(err)
	}
	return a, store, target
}

// A container job left by a dead owner is settled with its unconfirmed completion recorded as
// the cause. It used to stay unresolved for the life of the app, rechecked every second.
func TestRecoverSettlesContainerJobWithCause(t *testing.T) {
	var state atomic.Value
	state.Store("dead")
	capture := &lineCapture{}
	a, store, target := recoveryRig(t, true, &state, capture)
	result, err := a.Recover(context.Background())
	if err != nil || result.Interrupted != 1 || result.Held != 0 {
		t.Fatalf("recovery %+v: %v", result, err)
	}
	job, err := store.Get(context.Background(), target)
	if err != nil || job.State != seam.JobTerminal || !strings.Contains(job.Cause, "container's completion was not confirmed") {
		t.Fatalf("job %v cause %q: %v", job.State, job.Cause, err)
	}
	if capture.count(slog.LevelWarn, "job container completion unconfirmed after restart") != 1 {
		t.Fatalf("expected one WARN naming the leftover container: %v", capture.lines)
	}
}
