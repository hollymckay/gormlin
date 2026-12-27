package main

import (
	"context"
	"errors"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (b *browserWiring) postCloseState(a *cef.ShutdownAttempt, phase, message string, retry bool) {
	b.mu.Lock()
	next := seam.BrowserCloseStatus{Attempt: a.Identity().String(), Phase: phase, Message: message, Retryable: retry}
	if b.closeStatus != nil && *b.closeStatus == next {
		b.mu.Unlock()
		return
	}
	b.closeStatus = &next
	b.closeRevision++
	b.mu.Unlock()
	b.postState()
}

// Shutdown observes one retained attempt. A waiter deadline releases nothing.
// The outer application keeps this owner and its response routes until retirement.
func (b *browserWiring) Shutdown(ctx context.Context) error {
	b.closeMu.Lock()
	defer b.closeMu.Unlock()
	if b.adapter == nil || b.adapter.host == nil {
		return nil
	}
	h := b.adapter.host
	a := b.closeAttempt
	if a == nil {
		a = h.BeginShutdown("application_quit")
		b.closeAttempt = a
	}
	if b.closeDeclined {
		return b.finishDeclinedClose(ctx, a)
	}
	if observed, _ := a.Observe(); observed.Declined {
		if _, err := b.Declined(a); err != nil {
			return err
		}
		b.closeDeclined = true
		return b.finishDeclinedClose(ctx, a)
	}
	select {
	case <-h.Retired():
		return b.finishClose(ctx)
	default:
	}
	b.mu.Lock()
	b.shuttingDown = true
	handles := append([]cef.Handle(nil), b.tabOrder...)
	b.mu.Unlock()
	for _, handle := range handles {
		b.answerWithheldDialogs(handle)
	}
	b.postCloseState(a, "closing", "Closing pages and popup windows.", false)
	if b.ownership != nil {
		if err := b.ownership.SuspendForClose(); err != nil {
			b.postCloseBlocked(a, err)
			return err
		}
	}
	if b.webmcp != nil {
		if err := b.webmcp.Close(ctx); err != nil {
			return err
		}
	}
	preparation, err := b.PrepareClose(a)
	if err != nil {
		b.postCloseBlocked(a, err)
		return err
	}
	join := b.closeJoin
	for {
		observation, stepErr := a.Advance(ctx)
		if errors.Is(stepErr, cef.ErrCloseDeclined) || observation.Declined {
			if _, err = b.Declined(a); err != nil {
				return err
			}
			b.closeDeclined = true
			return b.finishDeclinedClose(ctx, a)
		}
		if stepErr != nil {
			b.postCloseBlocked(a, stepErr)
			return stepErr
		}
		if observation.NativeReturned {
			select {
			case <-h.Retired():
			case <-ctx.Done():
				b.logCloseWaiting(a, observation, preparation, join, ctx.Err())
				return ctx.Err()
			}
			return b.finishClose(ctx)
		}
		prepared, _ := preparation.Observe()
		if observation.VisibleClosed && prepared.Ready {
			join, err = b.JoinWriters(a)
			if err != nil {
				return err
			}
			b.closeJoin = join
			joined, _ := join.Observe()
			if joined.Error != nil {
				b.postCloseBlocked(a, joined.Error)
				return joined.Error
			}
			if joined.Ready && observation.NonShellClosed && !observation.ShellPermitted {
				if err = b.closeOwnership(); err != nil {
					b.postCloseBlocked(a, err)
					return err
				}
				if permitted, permitErr := a.PermitShell(ctx); permitErr != nil {
					b.logCloseWaiting(a, permitted, preparation, join, permitErr)
					return permitErr
				}
				continue
			}
			b.postCloseState(a, "saving", "Waiting for the latest browser state to finish saving.", false)
		}
		_, changed := a.Observe()
		select {
		case <-ctx.Done():
			b.logCloseWaiting(a, observation, preparation, join, ctx.Err())
			return ctx.Err()
		case <-changed:
		case <-time.After(50 * time.Millisecond):
		}
	}
}
func (b *browserWiring) postCloseBlocked(a *cef.ShutdownAttempt, err error) {
	b.log.Error("browser close retained blocker", "module", "browser", "receipt", true, "attempt", a.Identity().String(), "cause", err, "effect", "application_resources_retained")
	b.postCloseState(a, "blocked", "Closing is paused. Your browser and save owners are still retained. Retry to continue.", true)
}
func (b *browserWiring) finishDeclinedClose(ctx context.Context, a *cef.ShutdownAttempt) error {
	if err := a.Reopen(ctx); err != nil {
		return err
	}
	b.closeAttempt = nil
	b.closeJoin = nil
	b.closeDeclined = false
	b.mu.Lock()
	b.shuttingDown = false
	b.closeStatus = nil
	b.closeRevision++
	b.mu.Unlock()
	if b.ownership != nil {
		b.ownership.ResumeAfterDeclinedClose()
	}
	if b.webmcp != nil {
		b.webmcp.Resume()
	}
	b.postState()
	return cef.ErrCloseDeclined
}
func (b *browserWiring) finishClose(ctx context.Context) error {
	if b.closeJoin != nil {
		for {
			o, changed := b.closeJoin.Observe()
			if o.Retired {
				break
			}
			select {
			case <-changed:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	if b.stopFanout != nil {
		b.stopFanout()
	}
	if b.fanoutDone != nil {
		select {
		case <-b.fanoutDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
