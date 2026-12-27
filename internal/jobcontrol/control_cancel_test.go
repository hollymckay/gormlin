package jobcontrol

import (
	"context"

	"io"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// recordingProcess reports each terminate request; its group never exits on its own.
type recordingProcess struct {
	panicBoundaryProcess
	terminated chan struct{}
	calls      atomic.Int32
}

func (p *recordingProcess) Terminate(context.Context) error {
	p.calls.Add(1)
	select {
	case p.terminated <- struct{}{}:
	default:
	}
	return nil
}

// gatedStore holds AdmitCancel until released, so a test can see what happened first.
type gatedStore struct {
	seam.JobRepository
	entered chan struct{}
	release chan struct{}
	err     error
}

func (s *gatedStore) AdmitCancel(_ context.Context, c seam.JobCancelCommand) (seam.JobCancelAdmission, error) {
	s.entered <- struct{}{}
	<-s.release
	if s.err != nil {
		return seam.JobCancelAdmission{}, s.err
	}
	job := seam.JobRecord{JobTarget: c.JobTarget, CancelRequested: true}
	return seam.JobCancelAdmission{Job: job, Disposition: seam.JobCancelStopping,
		Action: seam.JobAction{Receipt: seam.JobActionReceipt{JobTarget: c.JobTarget, CommandID: c.CommandID}, State: seam.JobActionAdmitted}}, nil
}

func (*gatedStore) SetAction(context.Context, seam.JobTarget, seam.OpaqueID, seam.HostProcessIdentity, seam.JobActionState, string) (seam.JobAction, error) {
	return seam.JobAction{}, nil
}

func cancelRig(store *gatedStore) (*Authority, *recordingProcess, seam.JobTarget) {
	target := seam.JobTarget{JobID: "job", JobAttemptID: "attempt"}
	ready := make(chan struct{})
	close(ready)
	p := &recordingProcess{terminated: make(chan struct{}, 4)}
	job := seam.JobRecord{JobTarget: target}
	job.Producer = seam.JobProducer{PrincipalID: "p", HostID: "h"}
	e := &execution{job: job, process: p, ready: ready, done: make(chan struct{}), launchCancel: func() {}}
	a := &Authority{Options: Options{Store: store, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}, live: map[seam.JobTarget]*execution{target: e}}
	return a, p, target
}

func stopper(target seam.JobTarget, id string) seam.JobCancelCommand {
	return seam.JobCancelCommand{JobTarget: seam.JobTarget{JobID: target.JobID}, CommandID: seam.OpaqueID(id),
		Actor: seam.JobControlActor{Endpoint: seam.SurfaceEndpoint{PrincipalID: "p", HostID: "h"}}}
}

// Any endpoint of the job's own principal may stop it: the phone stopping a
// command a goal turn started (its producer is the Gormlin host) is the same
// operator (gormlin_bugs:256, ruling gormlin:185).
func TestCancelFromAnotherEndpointOfTheSamePrincipal(t *testing.T) {
	store := &gatedStore{entered: make(chan struct{}, 4), release: make(chan struct{})}
	close(store.release)
	a, p, target := cancelRig(store)
	command := stopper(target, "phone")
	command.Actor.Endpoint.HostID = "phone-endpoint"
	if _, err := a.Cancel(context.Background(), command); err != nil {
		t.Fatalf("the same principal on another endpoint was refused: %v", err)
	}
	if p.calls.Load() == 0 {
		t.Fatal("the job was not stopped")
	}
}

// gormlin_bugs:428: stopping a task stops the commands its worker left running, and no other.
func TestCancelForAttemptStopsOnlyThatAttemptsCommands(t *testing.T) {
	store := &gatedStore{entered: make(chan struct{}, 4), release: make(chan struct{})}
	close(store.release)
	a, p, target := cancelRig(store)
	a.live[target].job.Producer.Upstream = &seam.JobUpstream{RunID: "run", TaskID: "task", AttemptID: "stopped"}
	endpoint := seam.SurfaceEndpoint{PrincipalID: "p", HostID: "h"}
	if err := a.CancelForAttempt(context.Background(), endpoint, "other"); err != nil || p.calls.Load() != 0 {
		t.Fatalf("another attempt's stop reached the command: %v, %d stops", err, p.calls.Load())
	}
	if err := a.CancelForAttempt(context.Background(), endpoint, "stopped"); err != nil || p.calls.Load() == 0 {
		t.Fatalf("the command was not stopped: %v", err)
	}
}
