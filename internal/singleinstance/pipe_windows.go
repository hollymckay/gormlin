//go:build windows

package singleinstance

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const pipeServerExchangeTimeout = 5 * time.Second

// pipeListener owns the one server handle and the single outstanding overlapped
// operation on it. The handle remains open until the serving goroutine drains
// that operation and exits.
type pipeListener struct {
	holder *Holder
	handle windows.Handle
	name   string

	mu      sync.Mutex
	closing bool
	active  *pipeIOOperation
}

func newPipeListener(holder *Holder) (*pipeListener, error) {
	name, err := windows.UTF16PtrFromString(holder.names.Pipe)
	if err != nil {
		return nil, err
	}
	// PIPE_REJECT_REMOTE_CLIENTS: this is a local activation route only. A
	// remote process has no business handing this host an event identity.
	handle, err := windows.CreateNamedPipe(name,
		windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED,
		windows.PIPE_TYPE_MESSAGE|windows.PIPE_READMODE_MESSAGE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		windows.PIPE_UNLIMITED_INSTANCES, maxPayloadBytes, maxPayloadBytes, 0, nil)
	if err != nil {
		return nil, err
	}
	return &pipeListener{holder: holder, handle: handle, name: holder.names.Pipe}, nil
}

func (l *pipeListener) serveUntilStopped() {
	defer windows.CloseHandle(l.handle)
	observer := pipeIOObserver{log: l.holder.log, rootKey: l.holder.names.Key, side: "server"}
	for {
		select {
		case <-l.holder.stop:
			return
		default:
		}
		_, err := runPipeIO(l.handle, l, "accept", time.Time{}, nil, observer,
			func(overlapped *windows.Overlapped, _ *uint32) error {
				return windows.ConnectNamedPipe(l.handle, overlapped)
			})
		if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			select {
			case <-l.holder.stop:
				return
			default:
			}
			l.holder.logAcceptFailed("pipe", l.name,
				"error_type", "pipe_accept", "error", err.Error())
			if !sleepUntilStopped(l.holder.stop, 100*time.Millisecond) {
				return
			}
			continue
		}
		l.holder.logAcceptRecovered()
		l.serveConnection()
		if err := windows.DisconnectNamedPipe(l.handle); err != nil && !errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
			select {
			case <-l.holder.stop:
			default:
				l.holder.log.Warn("single instance pipe disconnect failed", "module", "singleinstance",
					"root_key", l.holder.names.Key, "error_type", fmt.Sprintf("%T", err), "error", err.Error())
			}
		}
		select {
		case <-l.holder.stop:
			return
		default:
		}
	}
}

func sleepUntilStopped(stop <-chan struct{}, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-stop:
		return false
	case <-timer.C:
		return true
	}
}

// serveConnection runs one bounded exchange. The greeting carries the current
// process id first so the forwarder can grant foreground rights before sending
// the activation payload.
func (l *pipeListener) serveConnection() {
	deadline := time.Now().Add(pipeServerExchangeTimeout)
	started := time.Now()
	observer := pipeIOObserver{log: l.holder.log, rootKey: l.holder.names.Key, side: "server"}
	pid := windows.GetCurrentProcessId()
	if err := writeMessage(l.handle, greetingFor(pid), "greeting_write", deadline, l, observer); err != nil {
		l.logConnectionFailure("greeting", err, "this forwarded launch request was lost; the instance is not brought forward", started)
		return
	}
	payload, err := readMessage(l.handle, "payload_read", deadline, l, observer)
	if err != nil {
		l.logConnectionFailure("payload_read", err, "this forwarded launch request was lost; the instance is not brought forward", started)
		return
	}
	if payload == pingPayload {
		if err := writeMessage(l.handle, l.holder.probeReply(), "ping_ack_write", deadline, l, observer); err != nil {
			l.logConnectionFailure("ping_ack", err, "the compatibility ping was not acknowledged", started)
			return
		}
		l.waitForPeerClose(deadline, observer)
		return
	}

	if l.holder.shutdownReply(len(payload)) {
		if err := writeMessage(l.handle, shuttingDownPayload, "shutdown_ack_write", deadline, l, observer); err != nil {
			l.logConnectionFailure("shutdown_ack", err, "the forwarder was not told the host is shutting down", started)
			return
		}
		l.waitForPeerClose(deadline, observer)
		return
	}

	delivered := l.holder.deliver(payload)
	l.holder.log.Info("single instance activation received", "module", "singleinstance",
		"receipt", true, "root_key", l.holder.names.Key, "primary_pid", pid,
		"payload_bytes", len(payload), "enqueued", delivered)
	ack := ackPayload
	if !delivered {
		if l.holder.activations == nil {
			ack = noWindowPayload
		} else {
			ack = "singleinstance:dropped"
		}
	}
	if err := writeMessage(l.handle, ack, "ack_write", deadline, l, observer); err != nil {
		l.holder.log.Warn("single instance acknowledgement was not confirmed", "effect", "delivery outcome is uncertain; the launch is not replayed",
			"module", "singleinstance", "root_key", l.holder.names.Key, "payload_bytes", len(payload),
			"enqueued", delivered, "ack", ack, "error_type", fmt.Sprintf("%T", err), "error", err.Error())
		return
	}
	l.holder.log.Info("single instance acknowledgement sent", "module", "singleinstance", "root_key", l.holder.names.Key,
		"payload_bytes", len(payload), "enqueued", delivered, "ack", ack)
	l.waitForPeerClose(deadline, observer)
}

func (l *pipeListener) waitForPeerClose(deadline time.Time, observer pipeIOObserver) {
	buffer := make([]byte, 1)
	count, err := readPipeBytes(l.handle, buffer, deadline, l, responseDrainPhase, observer)
	if pipePeerEnded(err) {
		return
	}
	if err != nil {
		l.holder.log.Warn("single instance response drain ended", "module", "singleinstance", "root_key", l.holder.names.Key,
			"bytes", count, "error_type", fmt.Sprintf("%T", err), "error", err.Error())
		return
	}
	l.holder.log.Warn("single instance peer wrote after its response", "module", "singleinstance", "root_key", l.holder.names.Key,
		"bytes", count, "cause", "unexpected_post_response_data")
}

func (l *pipeListener) logConnectionFailure(phase string, err error, effect string, started time.Time) {
	select {
	case <-l.holder.stop:
		l.holder.log.Info("single instance pipe operation stopped", "module", "singleinstance",
			"root_key", l.holder.names.Key, "phase", phase, "elapsed_ms", time.Since(started).Milliseconds(), "completion_observed", true)
	default:
		l.holder.log.Warn("single instance pipe exchange failed", "effect", effect, "module", "singleinstance",
			"root_key", l.holder.names.Key, "phase", phase, "elapsed_ms", time.Since(started).Milliseconds(),
			"error_type", fmt.Sprintf("%T", err), "error", err.Error())
	}
}
