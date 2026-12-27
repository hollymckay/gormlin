package jobcontrol

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A recorded move to the background hands the job to the moved-job link (its
// goal waits for it, gormlin_bugs:254); a link that fails leaves the move standing.
func TestDetachRunsTheMovedLink(t *testing.T) {
	for _, failing := range []bool{false, true} {
		ctx := context.Background()
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		h, err := homes.Open(t.TempDir(), log)
		if err != nil {
			t.Fatal(err)
		}
		owner := seam.HostProcessIdentity{MachineID: "m", PID: 17, CreationToken: "host"}
		store := jobs.NewStore(h, log)
		parent := seam.JobParent{OperationID: "op", CommandID: "cmd", UsageAttemptID: "usage", Conversation: seam.ConversationCoordinate{ConversationID: "c", StandingAgentID: "a"}, Binding: seam.WorkBindingIntent{ModelBindingID: "binding"}, ConfigRevision: seam.ConfigRevisionString("1")}
		admission, err := store.AdmitForeground(ctx, seam.JobStartIntent{Owner: owner, Producer: seam.JobProducer{PrincipalID: "p", HostID: "h", OperationID: "op", ToolCallID: "tool"}}, seam.JobForegroundIntent{Parent: parent, ExecutionDeadline: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		target := admission.Job.JobTarget
		e := &execution{job: admission.Job, waiter: admission.Waiter.JobWaiterIdentity, transferred: make(chan struct{})}
		a := &Authority{Options: Options{Store: store, Owner: owner, Logger: log}, live: map[seam.JobTarget]*execution{target: e}, closed: make(chan struct{})}
		var linked []seam.JobRecord
		a.SetMovedLink(func(_ context.Context, job seam.JobRecord) error {
			linked = append(linked, job)
			if failing {
				return errors.New("no goal")
			}
			return nil
		})
		command := seam.JobDetachCommand{CommandID: "move", Target: admission.Waiter.JobWaiterTarget, Actor: seam.JobControlActor{Endpoint: seam.SurfaceEndpoint{PrincipalID: "p", HostID: "h"}}}
		got, err := a.Detach(ctx, command)
		if err != nil || got.Waiter.State != seam.JobWaiterTransferred {
			t.Fatalf("failing=%v Detach: %+v %v", failing, got, err)
		}
		if len(linked) != 1 || linked[0].JobTarget != target || linked[0].Producer.OperationID != "op" {
			t.Fatalf("failing=%v moved link got %+v, want the moved job once", failing, linked)
		}
	}
}
