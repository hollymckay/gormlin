package message

import (
	"context"
	"errors"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type steerAuthorRig struct {
	seam.LiveControlStore
	seam.ForegroundCommandJobs
	steerStore
	refuses        bool
	direct, queued string
}

func (r *steerAuthorRig) Qualify(_ context.Context, _ seam.LiveControlActor, t seam.LiveControlTarget) (seam.LiveControlTarget, error) {
	return t, nil
}

func (r *steerAuthorRig) ListForeground(context.Context, seam.JobControlActor, seam.OpaqueID) ([]seam.JobWaiter, error) {
	return []seam.JobWaiter{{State: seam.JobWaiterAttached}}, nil
}

func (r *steerAuthorRig) Detach(context.Context, seam.JobDetachCommand) (seam.JobDetachAdmission, error) {
	return seam.JobDetachAdmission{}, nil
}

func (r *steerAuthorRig) TaskSteerTarget(context.Context, seam.LiveControlBegin) (seam.OpaqueID, bool, error) {
	return "", false, nil
}

func (r *steerAuthorRig) SteerAllowed(context.Context, seam.LiveControlActor, seam.OpaqueID) error {
	return nil
}

func (r *steerAuthorRig) SubmitInboxControl(_ context.Context, req seam.LiveControlBegin) (seam.InboxControlSubmission, error) {
	r.queued, _ = steerText([]seam.InboxItem{req.SteerItem()})
	return seam.InboxControlSubmission{}, errors.New("queued")
}

func (r *steerAuthorRig) Snapshot() seam.ProviderLiveState {
	return seam.ProviderLiveState{ParticipantID: "p", Revision: 1, Phase: seam.ProviderLiveRunning, CanSteer: true,
		Session: seam.ProviderSession{ProviderSessionID: "s", ProviderTurnID: "t"}}
}

func (r *steerAuthorRig) Apply(_ context.Context, command seam.ProviderLiveCommand, _ func(context.Context) error) (seam.ProviderLiveResult, error) {
	r.direct = command.Text
	return seam.ProviderLiveResult{Issued: true, Acknowledged: !r.refuses, Reason: "steer_rejected"}, nil
}

// gormlin_bugs:619: a correction given to a running native turn names its
// author as the queued one does; the operator's own stays as typed.
func TestSteerNamesItsAuthorOnBothWays(t *testing.T) {
	for name, c := range map[string]struct {
		actor seam.LiveControlActor
		want  string
	}{
		"agent":    {seam.LiveControlActor{OperationID: "o", StandingAgentID: "agent:a"}, "Message from agent:a (inbox item c):\nuse main"},
		"operator": {seam.LiveControlActor{Endpoint: &seam.SurfaceEndpoint{}}, "use main"},
	} {
		for _, refuses := range []bool{false, true} {
			rig := &steerAuthorRig{refuses: refuses}
			a := New(Config{Store: newFakeStore(), Classifier: fakeClassifier{}, LiveControls: rig, ForegroundJobs: rig})
			t.Cleanup(a.Close)
			target := seam.LiveControlTarget{OperationID: "w", Provider: rig.Snapshot()}
			op := &opState{}
			a.mu.Lock()
			a.inFlight["w"] = op
			a.live.invocations["w"] = &liveInvocation{authority: a, op: op, target: target, handle: rig}
			a.mu.Unlock()
			_, err := a.controlInboxSteer(context.Background(), rig, seam.LiveControlBegin{CommandID: "c", Action: seam.LiveControlSteer,
				Text: "use main", Actor: c.actor, Target: seam.LiveControlTarget{OperationID: "w"}})
			a.mu.Lock()
			delete(a.inFlight, "w")
			delete(a.live.invocations, "w")
			a.mu.Unlock()
			if (err != nil) != refuses || rig.direct != c.want || (refuses && rig.queued != c.want) {
				t.Errorf("%s, refused %v: %v\ndirect %q\nqueued %q\nwant %q", name, refuses, err, rig.direct, rig.queued, c.want)
			}
		}
	}
}
