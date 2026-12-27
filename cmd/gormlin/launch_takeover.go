package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/nativealert"
	"github.com/jeffpierce/gormlin/internal/singleinstance"
)

// errTakeoverHandled marks a failure the person has already been told about
// in plain words by a native message (failBoot must not stack a second one).
var errTakeoverHandled = errors.New("the running Gormlin did not release the profile")

const (
	takeoverWaitBudget   = 60 * time.Second // owner must release the profile within this; a page's open Leave or Stay is not counted
	takeoverProbeTimeout = 250 * time.Millisecond
	takeoverEndGrace     = 10 * time.Second // after the person ends the owner
	takeoverWaitLogEach  = 5 * time.Second
)

// takeoverMode: a --restart-running successor forwards one restart request and
// waits; an ordinary second launch forwards its activation and exits, but when
// the owner answers shutting_down it waits for the owner to release instead.
// Either one ends quietly when the person chooses Stay and the owner goes on.
type takeoverMode struct {
	prefix     string // log message prefix: app.restart or app.launch
	restart    bool
	payload    string // ordinary launch: what to forward
	unattended bool   // the diagnostic timer starts only after startup
}

// takeoverDeps are the effects the decision logic uses; tests inject them.
type takeoverDeps struct {
	log        *slog.Logger
	openLog    func() *slog.Logger // ordinary launch: opens the successor log once the owner says shutting_down
	acquire    func() (*singleinstance.Holder, error)
	forward    func(payload string, timeout time.Duration) (uint32, error)
	probe      func(timeout time.Duration) (uint32, error)
	markerPID  func() uint32
	image      func(pid uint32) (string, bool)
	confirm    func(nativealert.Alert) (bool, error)
	alert      func(nativealert.Alert) error
	endProcess func(pid uint32) error
	now        func() time.Time
	wait       func(ctx context.Context, d time.Duration) error
}

func takeoverWait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// claimTakeover returns the claimed holder (primary), or forwarded=true when an
// ordinary launch was delivered to a live owner. Every decision is logged on
// d.log with the elapsed time and the owner's pid.
func claimTakeover(ctx context.Context, mode takeoverMode, d takeoverDeps) (*singleinstance.Holder, bool, error) {
	started := d.now()
	forwardUntil := started.Add(forwardDeadline) // ordinary launch: how long "no listener yet" is retried
	waitUntil := started.Add(takeoverWaitBudget)
	var ownerPID uint32
	requested, shuttingDown := false, false
	quitting, asking := false, false // as the owner answers a probe; one of an older version never says so
	lastWaitLog := started
	elapsed := func() int64 { return d.now().Sub(started).Milliseconds() }
	if mode.restart {
		d.log.Info(mode.prefix+".successor_started", "module", "singleinstance", "receipt", true, "wait_budget_ms", takeoverWaitBudget.Milliseconds())
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		holder, err := d.acquire()
		if err != nil {
			return nil, false, fmt.Errorf("claim profile instance: %w", err)
		}
		if holder.Primary() {
			if mode.restart || shuttingDown {
				d.log.Info(mode.prefix+".profile_acquired", "module", "singleinstance", "receipt", true, "root_key", holder.Names().Key,
					"prior_quit_requested", requested, "owner_pid", ownerPID, "elapsed_ms", elapsed())
			}
			return holder, false, nil
		}
		if holder.Role() == singleinstance.RoleUnsupported {
			_ = holder.Close()
			return nil, false, errors.New("write-capable boot requires supported data-root ownership")
		}
		_ = holder.Close()
		now := d.now()
		pause := 25 * time.Millisecond
		if mode.restart {
			pause = 100 * time.Millisecond
			if !now.Before(waitUntil) {
				return d.giveUp(ctx, mode, started, ownerPID, "owner_did_not_release_profile")
			}
			if !requested {
				pid, ferr := d.forward(mode.payload, min(waitUntil.Sub(now), forwardDeadline))
				ownerPID = firstPID(pid, ownerPID)
				switch {
				case ferr == nil:
					requested = true
					d.log.Info(mode.prefix+".forwarded", "module", "singleinstance", "receipt", true, "root_key", holder.Names().Key,
						"decision", "await_profile_release", "owner_pid", ownerPID, "elapsed_ms", elapsed())
				case errors.Is(ferr, singleinstance.ErrOwnerShuttingDown):
					requested, shuttingDown = true, true
					d.log.Info(mode.prefix+".forwarded", "module", "singleinstance", "receipt", true, "root_key", holder.Names().Key,
						"decision", "owner_already_shutting_down", "owner_pid", ownerPID, "elapsed_ms", elapsed())
				case errors.Is(ferr, singleinstance.ErrNoPrimary):
					// Between the owner's release and our next Acquire; the loop re-tries the claim.
				case errors.Is(ferr, singleinstance.ErrNoWindowOwner), errors.Is(ferr, singleinstance.ErrUnsupported):
					return nil, false, fmt.Errorf("forward restart to profile owner: %w", ferr)
				default:
					pause = time.Second
					d.log.Warn(mode.prefix+".forward_failed", "module", "singleinstance", "receipt", true, "owner_pid", ownerPID,
						"elapsed_ms", elapsed(), "effect", "the_running_app_may_not_have_been_asked_to_quit_retrying", "cause", ferr.Error())
				}
			}
		} else {
			if !shuttingDown && !now.Before(forwardUntil) {
				return nil, false, errors.New("profile owner did not become ready before the launch handoff deadline")
			}
			until := forwardUntil
			if shuttingDown {
				until = waitUntil
			}
			pid, ferr := d.forward(mode.payload, max(until.Sub(now), time.Millisecond))
			ownerPID = firstPID(pid, ownerPID)
			switch {
			case ferr == nil:
				return holder, true, nil
			case errors.Is(ferr, singleinstance.ErrOwnerShuttingDown):
				if !shuttingDown {
					shuttingDown = true
					if d.openLog != nil {
						d.log = d.openLog()
					}
					waitUntil = now.Add(takeoverWaitBudget)
					d.log.Info(mode.prefix+".owner_shutting_down", "module", "singleinstance", "receipt", true, "root_key", holder.Names().Key,
						"owner_pid", ownerPID, "decision", "wait_for_owner_to_release_then_start", "wait_budget_ms", takeoverWaitBudget.Milliseconds())
				}
				pause = 500 * time.Millisecond
			case shuttingDown:
				// The owner said it is leaving; a slow or refused poll does not end the wait.
				pause = 500 * time.Millisecond
				d.log.Debug(mode.prefix+".owner_poll_failed", "module", "singleinstance", "owner_pid", ownerPID, "cause", ferr.Error())
			case !errors.Is(ferr, singleinstance.ErrNoPrimary) || !now.Before(forwardUntil):
				// An owner can be between its atomic claim and listener creation. Only
				// no-connection permits retry; a lost acknowledgement may have effects.
				return nil, false, fmt.Errorf("forward launch to profile owner: %w", ferr)
			}
			if shuttingDown && !d.now().Before(waitUntil) {
				return d.giveUp(ctx, mode, started, ownerPID, "owner_still_shutting_down")
			}
		}
		if requested || shuttingDown {
			_, perr := d.probe(takeoverProbeTimeout)
			switch {
			case errors.Is(perr, singleinstance.ErrOwnerAsksLeaveOrStay):
				waitUntil = d.now().Add(takeoverWaitBudget)
				if !asking {
					d.log.Info(mode.prefix+".owner_asks_leave_or_stay", "module", "singleinstance", "receipt", true, "owner_pid", ownerPID,
						"decision", "wait_for_the_person_without_counting", "elapsed_ms", elapsed())
				}
				quitting, asking = true, true
			case errors.Is(perr, singleinstance.ErrOwnerShuttingDown):
				quitting, asking = true, false
			case perr == nil && quitting && mode.restart: // an ordinary launch's next forward is delivered
				d.log.Info(mode.prefix+".owner_stays", "module", "singleinstance", "receipt", true, "owner_pid", ownerPID,
					"decision", "exit_quietly", "cause", "the person chose Stay", "elapsed_ms", elapsed())
				return holder, true, nil
			}
		}
		if (requested || shuttingDown) && d.now().Sub(lastWaitLog) >= takeoverWaitLogEach {
			lastWaitLog = d.now()
			d.log.Info(mode.prefix+".waiting", "module", "singleinstance", "receipt", true, "owner_pid", ownerPID,
				"elapsed_ms", elapsed(), "remaining_ms", waitUntil.Sub(d.now()).Milliseconds())
		}
		if err := d.wait(ctx, pause); err != nil {
			return nil, false, err
		}
	}
}

func firstPID(pid, fallback uint32) uint32 {
	if pid != 0 {
		return pid
	}
	return fallback
}

// takeoverDepsFor wires the production effects for one profile root.
func takeoverDepsFor(root string, log *slog.Logger) takeoverDeps {
	return takeoverDeps{
		log:     log,
		acquire: func() (*singleinstance.Holder, error) { return singleinstance.Acquire(root, log) },
		forward: func(payload string, timeout time.Duration) (uint32, error) {
			return singleinstance.ForwardPID(root, payload, timeout, log)
		},
		probe:      func(timeout time.Duration) (uint32, error) { return singleinstance.Probe(root, timeout, log) },
		markerPID:  func() uint32 { return markerOwnerPID(root) },
		image:      ownerProcessImage,
		confirm:    nativealert.Confirm,
		alert:      nativealert.Show,
		endProcess: endOwnerProcess,
		now:        time.Now,
		wait:       takeoverWait,
	}
}

// claimRestartOrLaunch is the production entry. A restart successor writes its
// own lines to the successor log from the first one. An ordinary second launch
// normally forwards and exits without creating any file in the profile; it
// opens the successor log only once the owner answers shutting_down. The pipe
// and claim calls keep logging on early: they run every poll and would flood
// the file.
func claimRestartOrLaunch(ctx context.Context, root string, early *slog.Logger, mode takeoverMode) (*singleinstance.Holder, bool, error) {
	d := takeoverDepsFor(root, early)
	closeLog := func() {}
	defer func() { closeLog() }()
	if mode.restart {
		d.log, closeLog = openSuccessorLog(root, early)
	} else {
		d.openLog = func() *slog.Logger {
			var log *slog.Logger
			log, closeLog = openSuccessorLog(root, early)
			return log
		}
	}
	return claimTakeover(ctx, mode, d)
}
