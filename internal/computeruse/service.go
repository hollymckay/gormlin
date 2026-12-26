package computeruse

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Service is the sole input authority. Cancellation revokes under mu without
// waiting for the action slot, the native provider, or a persisted write.
type Service struct {
	mu              sync.Mutex
	slot            chan struct{}
	state           State
	backend         Backend
	indicator       Indicator
	cleanups        map[string]Request
	log             *slog.Logger
	ctx             context.Context
	cancel          context.CancelFunc
	stopDone        chan struct{}
	stopErr         error
	closed          bool
	revoked         map[string]revocation
	operationDone   <-chan struct{}
	observations    map[string]Response
	windows         map[string]Window
	inputUncertain  bool
	pendingInput    *Request
	workerUncertain bool
	holders         func() []string
	prompts         PromptProbe
	needed          func()      // called once, when the first session starts
	secure          func() bool // true while any secure browser tab exists
	sink            atomic.Pointer[stateSinkBox]
	// indicatorShown is whether this session's indicator came up. A session
	// that started without one runs without one: its actions are not refused
	// for an indicator that was never there.
	indicatorShown bool
}

type revocation struct {
	done         <-chan struct{}
	humanInputID string
}

func New(backend Backend, indicator Indicator, log *slog.Logger) (*Service, error) {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{backend: backend, indicator: indicator, log: log,
		slot: make(chan struct{}, 1), revoked: map[string]revocation{}, observations: map[string]Response{},
		state: State{SchemaVersion: Schema, Supported: NativeAvailable(), Status: "idle", Mode: "automation", UpdatedAt: time.Now().UTC()}}
	s.slot <- struct{}{}
	if err := s.recoverInterrupted(); err != nil {
		return nil, err
	}
	return s, nil
}

// SetStateChangeSink gives the service the sink its status is pushed through.
func (s *Service) SetStateChangeSink(sink seam.StateChangeSink) {
	s.sink.Store(&stateSinkBox{sink: sink})
}

type stateSinkBox struct{ sink seam.StateChangeSink }

// stateChanged reports that the status the page shows moved. It never blocks and takes no lock.
func (s *Service) stateChanged() {
	if box := s.sink.Load(); box != nil && box.sink != nil {
		box.sink.Changed(seam.StateTopicComputerUse, seam.StateScopeGlobal, 0)
	}
}

func (s *Service) Status() State { s.mu.Lock(); defer s.mu.Unlock(); return s.state }

func (s *Service) Execute(ctx context.Context, owner Owner, done <-chan struct{}, req Request) (Response, error) {
	if err := ValidateRequest(req); err != nil {
		return refused(err.Error()), nil
	}
	if req.Action == "status" {
		return Response{OK: true}, nil
	}
	if req.Action == "stop" {
		s.mu.Lock()
		ours := sameOwner(s.state.Owner, owner)
		if ours && s.state.Status == "active" {
			s.state.ToolCallID = owner.TraceID
			s.state.Action = "stop"
		}
		s.mu.Unlock()
		if !ours {
			return refused("session_owner_changed"), nil
		}
		return Response{OK: true}, s.Stop(ctx, "agent_finished")
	}
	if owner.OperationID == "" || owner.ConversationID == "" || owner.AgentID == "" || done == nil {
		return refused("accepted_operation_required"), nil
	}
	select {
	case <-ctx.Done():
		return Response{}, ctx.Err()
	case <-done:
		return refused("operation_finished"), nil
	case <-s.slot:
	}
	defer func() { s.slot <- struct{}{} }()
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	select {
	case <-done:
		return refused("operation_finished"), nil
	default:
	}
	if err := s.begin(owner, done); err != nil {
		return refusedFrom(err), nil
	}
	s.mu.Lock()
	s.state.ToolCallID = owner.TraceID
	s.mu.Unlock()
	if req.Action == "start" {
		if s.Status().Status != "active" {
			return refused("session_stopped"), nil
		}
		return Response{OK: true, Message: "Computer use is active. Prefer UI Automation; call stop when finished. Operator Stop/Escape revokes this operation's input."}, nil
	}
	return s.action(ctx, req)
}

// begin is called only while holding the action slot, including during Show.
func (s *Service) begin(owner Owner, done <-chan struct{}) error {
	if err := s.holderError(owner); err != nil {
		return err
	}
	if err := platformSessionError(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("host_closing")
	}
	if !s.state.Supported {
		s.mu.Unlock()
		return errors.New("platform_unsupported")
	}
	if s.inputUncertain || s.workerUncertain {
		s.mu.Unlock()
		return errors.New("native_cleanup_unconfirmed")
	}
	for id, terminal := range s.revoked {
		select {
		case <-terminal.done:
			delete(s.revoked, id)
		default:
		}
	}
	if prior, revoked := s.revoked[owner.OperationID]; revoked {
		currentHuman := ""
		if owner.HumanInput != nil {
			currentHuman = owner.HumanInput()
		}
		if owner.HumanInputID == "" || owner.HumanInputID == prior.humanInputID || owner.HumanInputID != currentHuman {
			s.mu.Unlock()
			return errors.New("operator_stopped_operation")
		}
		delete(s.revoked, owner.OperationID)
	}
	if s.state.Status == "active" {
		ours := sameOwner(s.state.Owner, owner)
		if ours {
			s.state.Owner.HumanInputID, s.state.Owner.HumanInput = owner.HumanInputID, owner.HumanInput
		}
		s.mu.Unlock()
		if !ours {
			return errors.New("computer_in_use_by_another_operation")
		}
		return nil
	}
	if s.state.Status == "stopping" {
		s.mu.Unlock()
		return errors.New("computer_cleanup_in_progress")
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.operationDone = done
	s.stopDone = make(chan struct{})
	s.stopErr = nil
	s.inputUncertain = false
	s.pendingInput = nil
	s.workerUncertain = false
	s.state = State{SchemaVersion: Schema, Supported: true, SessionID: string(seam.NewOpaqueID()), Generation: s.state.Generation + 1,
		Status: "active", Mode: "automation", Owner: owner, ToolCallID: owner.TraceID, Target: desktopTarget(), CanStop: true, StartedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	s.stateChanged()
	s.observations = map[string]Response{}
	s.windows = map[string]Window{}
	state := s.state
	sessionCtx := s.ctx
	needed := s.needed
	s.needed = nil
	s.mu.Unlock()
	if err := s.record("session_started", state, Response{}, 0); err != nil {
		s.failStart("receipt_unavailable")
		return err
	}
	if needed != nil {
		go needed()
	}
	showErr := s.indicator.Show(state, func(reason string) { go s.stopFromIndicator(reason) })
	s.mu.Lock()
	s.indicatorShown = showErr == nil
	s.mu.Unlock()
	if showErr != nil {
		// The session runs without its indicator (project lead, 2026-11-10: computer use never started on
		// macOS, where the indicator's Escape listener needs a permission nobody had been asked
		// for). Stop in Gormlin still ends it; only the on-screen indicator and its Escape key are missing.
		s.log.Warn("computer use runs without its indicator", "effect", "session_started_without_indicator; Stop in Gormlin is the only way to end it", "module", "computeruse", "receipt", true, "operation_id", owner.OperationID, "cause", showErr)
	}
	go func(id string) {
		select {
		case <-done:
			s.mu.Lock()
			same := s.state.SessionID == id
			s.mu.Unlock()
			if same {
				s.stopFromIndicator("operation_finished")
			}
		case <-sessionCtx.Done():
		}
	}(state.SessionID)
	return nil
}

func (s *Service) failStart(reason string) {
	s.mu.Lock()
	if s.state.Status == "stopping" {
		s.mu.Unlock()
		return
	}
	s.cancel()
	s.state.Status = "failed"
	s.state.CanStop = false
	s.state.Reason = reason
	s.state.UpdatedAt = time.Now().UTC()
	s.stateChanged()
	st := s.state
	close(s.stopDone)
	s.mu.Unlock()
	_ = s.indicator.Hide()
	_ = s.record("session_failed", st, Response{Cause: reason}, 0)
}

func (s *Service) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return errors.Join(s.Stop(ctx, "host_shutdown"), s.backend.Close())
}

func refused(cause string) Response { return Response{Cause: cause, Message: cause} }

func sameOwner(a, b Owner) bool {
	return a.OperationID == b.OperationID && a.ConversationID == b.ConversationID && a.AgentID == b.AgentID
}
