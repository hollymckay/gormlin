//go:build darwin || linux

package singleinstance

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"syscall"
)

// acquireLockOnly claims a data root by a lock in lockDir and the root's own, and opens no activation socket.
func acquireLockOnly(dataRoot, lockDir string, log *slog.Logger) (*Holder, error) {
	if log == nil {
		log = slog.Default()
	}
	names, root, err := lockOnlyNames(dataRoot, lockDir)
	if err != nil {
		return nil, err
	}
	return claimUnix(names, root, log, false, false)
}

// Acquire claims a data root with an exclusive lock file before startup can
// open its data files or Palace. With listen, the primary binds its local
// activation socket before returning; a secondary owns no descriptor and
// forwards separately.
func acquireUnix(dataRoot string, log *slog.Logger, window, listen bool) (*Holder, error) {
	if log == nil {
		log = slog.Default()
	}
	names, root, err := unixNames(dataRoot, true)
	if err != nil {
		return nil, err
	}
	return claimUnix(names, root, log, window, listen)
}

// claimUnix takes names' lock and the root's own, then serves the activation socket when listen is set.
func claimUnix(names Names, root string, log *slog.Logger, window, listen bool) (*Holder, error) {
	lock, primary, err := lockRoot(names, true)
	if err != nil {
		return nil, fmt.Errorf("singleinstance: claim %s: %w", names.Mutex, err)
	}
	if !listen {
		names.Mutex = "" // The lock lies in the caller's private folder, so no log names it.
	}
	if !primary {
		holder := &Holder{names: names, role: RoleSecondary, log: log}
		log.Info("single instance observed", holder.Receipt()...)
		return holder, nil
	}
	legacy := &legacyClaims{}
	if err := legacy.claim(root, false); err != nil {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
		return nil, err
	}
	claimed := false
	defer func() {
		if !claimed {
			_ = legacy.close()
		}
	}()
	if !listen {
		// A socket file a dead owner left is not removed: this holder serves none, so a forward to it is refused either way.
		holder := &Holder{names: names, role: RolePrimary, log: log, stop: make(chan struct{})}
		holder.prepareRoot = func() error { return legacy.claim(root, true) }
		holder.prepareStage = func(stage string) error { return legacy.claim(stage, false) }
		holder.release = func() error {
			return errors.Join(legacy.close(), syscall.Flock(int(lock.Fd()), syscall.LOCK_UN), lock.Close())
		}
		claimed = true
		log.Info("single instance claimed", append(holder.Receipt(), "activation_listener", false)...)
		return holder, nil
	}
	stale, err := removeStaleSocket(names.Pipe)
	if err != nil {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
		return nil, err
	}
	if stale {
		// This logger has no file sink yet; boot repeats it as a WARN through the
		// file-backed logger (Holder.StaleSocketRemoved), so it is INFO here.
		log.Info("single instance stale socket removed", "module", "singleinstance", "receipt", true,
			"pipe", names.Pipe, "cause", "previous_owner_exited_without_release")
	}
	listener, err := net.Listen("unix", names.Pipe)
	if err == nil {
		err = os.Chmod(names.Pipe, 0o600)
	}
	if err != nil {
		if listener != nil {
			_ = listener.Close()
		}
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
		return nil, fmt.Errorf("singleinstance: listen %s: %w", names.Pipe, err)
	}
	state := &macListenerState{listener: listener}
	holder := &Holder{names: names, role: RolePrimary, log: log, staleSocketRemoved: stale,
		activations: activationQueue(window), stop: make(chan struct{})}
	holder.prepareRoot = func() error { return legacy.claim(root, true) }
	holder.prepareStage = func(stage string) error { return legacy.claim(stage, false) }
	holder.release = func() error {
		listenErr := state.close()
		holder.stopped.Wait()
		return errors.Join(listenErr, legacy.close(), syscall.Flock(int(lock.Fd()), syscall.LOCK_UN), lock.Close())
	}
	claimed = true
	holder.stopped.Add(1)
	go serveMac(holder, state)
	log.Info("single instance claimed", holder.Receipt()...)
	return holder, nil
}
