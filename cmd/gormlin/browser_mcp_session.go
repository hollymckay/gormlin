package main

// One connection owns a blank cookie-context holder; only its siblings serve calls.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

type browserMCPSession struct {
	// id keys the pool's reservation. It is minted per connection, never taken from the origin or a call's arguments, so two clients never share a profile.
	id      seam.OpaqueID
	client  context.Context // ends at EOF, cancellation or an early error
	workers *headlessBrowsers

	textRoot *os.Root
	// profile is the trusted composition's binding, fixed at construction; nil keeps the session in memory. No call, argument or initialization field reaches it.
	profile *browserMCPProfileBinding
	log     *slog.Logger

	mu    sync.Mutex
	lease *headlessLease
	tabs  map[string]*browserMCPTab
	next  uint64
}

// newBrowserMCPSession is the session of the one client whose connection lives as long as clientCtx.
func newBrowserMCPSession(clientCtx context.Context, workers *headlessBrowsers) *browserMCPSession {
	return newBoundBrowserMCPSession(clientCtx, workers, nil)
}

// newBoundBrowserMCPSession is newBrowserMCPSession bound to profile, which only the trusted composition supplies; nil is unbound.
func newBoundBrowserMCPSession(clientCtx context.Context, workers *headlessBrowsers, profile *browserMCPProfileBinding) *browserMCPSession {
	return &browserMCPSession{id: seam.NewOpaqueID(), client: clientCtx, workers: workers, tabs: make(map[string]*browserMCPTab),
		profile: profile, log: workers.log}
}

// Dispatch removes the capability before the family can include it in a receipt.
func (s *browserMCPSession) Dispatch(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
	execution := tools.ExecutionContextFrom(ctx)
	if execution.OperationID == "" || execution.OperationDone == nil {
		return tools.ToolResult{}, errors.New("headless browser: the call carries no operation identity or lifetime")
	}
	if s.client.Err() != nil {
		return tabRefusal("headless browser: the client has disconnected")
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tools.ToolResult{}, err
	}
	action := browserMCPAction(call.Arguments)
	if action == "new_tab" {
		if _, supplied := args["url"]; supplied {
			return tabRefusal("new_tab takes no url; call navigate with the returned tab_id")
		}
		return s.openTab(ctx)
	}
	var id string
	if json.Unmarshal(args["tab_id"], &id) != nil || id == "" {
		return tabRefusal("tab_id is required: call new_tab first, then pass the tab_id it returns")
	}
	delete(args, "tab_id")
	call.Arguments, _ = json.Marshal(args)
	return s.useTab(ctx, id, action, call)
}

var errPreviousPageClosing = errors.New("the previous page is still closing; call new_tab again")

// Only a failure already visible at admission may delay this call; never retry its own reservation.
func (s *browserMCPSession) retained(ctx context.Context, limit time.Time) (*headlessLease, error) {
	s.mu.Lock()
	if previous := s.lease; previous != nil {
		s.workers.mu.Lock()
		closing := previous.err != nil || previous.closing
		s.workers.mu.Unlock()
		s.mu.Unlock()
		if !closing {
			return previous, nil
		}
		select {
		case <-previous.released:
		case <-s.client.Done():
			return nil, previous.ended()
		case <-ctx.Done():
			if time.Now().Before(limit) {
				return nil, ctx.Err()
			}
			return nil, errPreviousPageClosing
		}
		s.mu.Lock()
		if !time.Now().Before(limit) {
			s.mu.Unlock()
			return nil, errPreviousPageClosing
		}
		if s.lease != previous {
			replacement := s.lease
			s.mu.Unlock()
			return replacement, nil
		}
	}
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.client.Err() != nil {
		return nil, errors.New("headless browser: the client has disconnected")
	}
	var claim *browserMCPProfileClaim
	if s.profile != nil {
		var err error
		if claim, err = s.profile.claim(s.log); err != nil {
			return nil, err
		}
	}
	lease, err := s.workers.reserveBound(s.id, s.client, claim)
	if err != nil {
		return nil, err
	}
	s.lease = lease
	return s.lease, nil
}

// WaitRetired returns once the disconnected client's reservation has been
// freed by exact native retirement, or at once when none was made. ctx bounds
// the wait only: its end is an error, never retirement.
func (s *browserMCPSession) WaitRetired(ctx context.Context) error {
	select {
	case <-s.client.Done():
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	lease := s.lease
	s.mu.Unlock()
	if lease == nil {
		return nil
	}
	select {
	case <-lease.released:
		s.mu.Lock()
		s.sweepLocked()
		s.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (worker browserMCPWorker) session(connection context.Context) *browserMCPSession {
	session := newBoundBrowserMCPSession(connection, worker.workers, worker.profile)
	session.textRoot = worker.textRoot
	return session
}
