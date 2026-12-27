//go:build windows

package singleinstance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/windows"
)

// Acquire decides whether this process owns dataRoot.
//
// The decision is a session-local named mutex, which Windows resolves
// atomically across processes: exactly one creator observes a fresh object and
// every later one observes ERROR_ALREADY_EXISTS. The mutex is never waited on
// and never acquired as a lock; only its creation result is the ruling, so a
// primary that dies without releasing anything still frees the name.
//
// A primary also starts the named-pipe listener before returning, so an
// activation forwarded immediately after this call has somewhere to land.
func acquire(dataRoot string, log *slog.Logger, window bool) (*Holder, error) {
	return acquireWindows(dataRoot, log, window, true)
}

// acquireLockOnly claims a data root by the same mutex as acquire and creates
// no named pipe, so a forward to this holder finds nothing to dial.
func acquireLockOnly(dataRoot, _ string, log *slog.Logger) (*Holder, error) {
	return acquireWindows(dataRoot, log, false, false)
}

func acquireWindows(dataRoot string, log *slog.Logger, window, listen bool) (*Holder, error) {
	if log == nil {
		log = slog.Default()
	}
	root, err := ResolveRoot(dataRoot)
	if err != nil {
		return nil, err
	}
	names := NamesFor(root)
	mutexName, err := windows.UTF16PtrFromString(names.Mutex)
	if err != nil {
		return nil, err
	}
	// initialOwner false: this process never holds the mutex, so no abandoned
	// wait state can outlive it. Creation is the whole ruling.
	handle, err := windows.CreateMutex(nil, false, mutexName)
	switch {
	case errors.Is(err, windows.ERROR_ALREADY_EXISTS):
		// The handle is valid even with this error; release it at once, because
		// a secondary must own nothing.
		if handle != 0 {
			_ = windows.CloseHandle(handle)
		}
		holder := &Holder{names: names, role: RoleSecondary, log: log}
		log.Info("single instance observed", holder.Receipt()...)
		return holder, nil
	case err != nil:
		return nil, err
	}
	if !listen {
		holder := &Holder{names: names, role: RolePrimary, log: log, stop: make(chan struct{})}
		holder.release = func() error { return windows.CloseHandle(handle) }
		log.Info("single instance claimed", append(holder.Receipt(), "activation_listener", false)...)
		return holder, nil
	}

	holder := &Holder{
		names:       names,
		role:        RolePrimary,
		log:         log,
		activations: activationQueue(window),
		stop:        make(chan struct{}),
	}
	listener, err := newPipeListener(holder)
	if err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	holder.stopListener = listener.cancelActive
	holder.release = func() error {
		// Keep the root name until the exact outstanding operation and listener
		// are drained. Close has already requested cancellation before children.
		_ = listener.cancelActive()
		holder.stopped.Wait()
		return windows.CloseHandle(handle)
	}
	holder.stopped.Add(1)
	go func() {
		defer holder.stopped.Done()
		listener.serveUntilStopped()
	}()
	log.Info("single instance claimed", holder.Receipt()...)
	return holder, nil
}

// ForwardPID hands payload to the running primary for dataRoot and waits for
// its acknowledgement. It returns the primary's process id whenever the
// greeting was read (0 otherwise), also alongside an error, so a caller that
// gives up can name the owner. A primary that is quitting answers with the
// typed shutting_down reply and ErrOwnerShuttingDown is returned.
//
// Before writing the payload it reads the primary's process id from the pipe
// and grants that process foreground rights. This process was started by the
// operator's own click, so it holds the foreground privilege Windows will not
// give the already-running host; without the grant the primary can raise its
// window and still lose the foreground race, and the click would look ignored.
func ForwardPID(dataRoot, payload string, timeout time.Duration, log *slog.Logger) (uint32, error) {
	started := time.Now()
	if log == nil {
		log = slog.Default()
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if len(payload) == 0 || len(payload)+1 > maxPayloadBytes {
		return 0, errors.New("singleinstance: activation payload is empty or larger than the bounded limit")
	}
	if !utf8.ValidString(payload) {
		return 0, errors.New("singleinstance: activation payload is not valid UTF-8")
	}
	root, err := ResolveRoot(dataRoot)
	if err != nil {
		return 0, err
	}
	names := NamesFor(root)
	pipe, err := dialPipe(names.Pipe, deadline)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(pipe)

	observer := pipeIOObserver{log: log, rootKey: names.Key, side: "client"}
	greeting, err := readMessage(pipe, "greeting_read", deadline, nil, observer)
	if err != nil {
		return 0, err
	}
	pid, ok := parseGreeting(greeting)
	if ok {
		grantForeground(pid, names.Key, log)
	}
	if !time.Now().Before(deadline) {
		return pid, fmt.Errorf("singleinstance: forward deadline expired after foreground grant: %w", context.DeadlineExceeded)
	}
	if err = writeMessage(pipe, payload, "payload_write", deadline, nil, observer); err != nil {
		return pid, err
	}
	ack, err := readMessage(pipe, "ack_read", deadline, nil, observer)
	if err != nil {
		return pid, err
	}
	if ack == noWindowPayload {
		return pid, ErrNoWindowOwner
	}
	if ack == shuttingDownPayload {
		return pid, ErrOwnerShuttingDown
	}
	if ack != ackPayload {
		return pid, ErrForwardRefused
	}
	log.Info("single instance forwarded", "module", "singleinstance", "receipt", true,
		"root_key", names.Key, "pipe", names.Pipe, "primary_pid", pid,
		"payload_bytes", len(payload), "acknowledged", true, "elapsed_ms", time.Since(started).Milliseconds())
	return pid, nil
}
