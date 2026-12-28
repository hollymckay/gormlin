package onboardinglocal

import (
	"context"
	"errors"
	"os"
	"sync"
)

type retainedPathLocker struct {
	mu          sync.Mutex // retained for compatibility; never held across work
	refs        int
	active      bool
	activeOwner *operation
	cleanup     *retainedPathCleanup
	stage       *setupStagePathOwner
}

func (m *Manager) retryRetainedPathsFor(ctx context.Context, op *operation) bool {
	if op == nil {
		return true
	}
	m.mu.Lock()
	paths := make([]string, 0, len(m.retainedPaths))
	for path, owner := range m.retainedPaths {
		// A reserved cleanup whose effect is still running cannot be retried. An
		// attempt here did nothing but save the status once more in the background,
		// and that write in flight made the installer's next step refuse itself.
		if lock := m.retainedPathLocks[path]; lock != nil && lock.cleanup != nil && !lock.cleanup.ready {
			continue
		}
		if owner == op {
			paths = append(paths, path)
		}
	}
	m.mu.Unlock()
	return m.waitRetainedPaths(ctx, paths) == 0
}

func (m *Manager) removeOwnedPath(op *operation, path string) error {
	if path == "" {
		return nil
	}
	lock := m.tryRetainedPathOwner(path, op)
	if lock == nil {
		return errors.New("staging path cleanup is already active")
	}
	err := func() error {
		defer m.releaseRetainedPathOwner(path, lock)
		return m.removeOwnedPathLocked(op, path)
	}()
	_ = m.persistSetup(op)
	m.maybeReleaseSetupLease(op)
	return err
}

func (m *Manager) removeOwnedPathLocked(op *operation, path string) error {
	gate, err := m.beginPathCleanup(op, path)
	if err != nil {
		m.log.Warn("onboarding staging path retained for owned process or launch", "module", "onboarding.local",
			"operation_id", operationID(op), "cause_type", "process_cleanup_unconfirmed", "resource_retained", true)
		return err
	}
	defer m.endPathCleanup(gate)
	return m.removeOwnedPathWithGate(op, path, gate)
}

// The caller owns the logical path and operation cleanup reservations.
func (m *Manager) removeOwnedPathWithGate(op *operation, path string, gate *ownedLaunch) error {
	if err := m.verifySetupStageForCleanup(op, path); err != nil {
		m.mu.Lock()
		m.retainedPaths[path] = op
		m.bumpSetupProjection()
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	lock := m.retainedPathLocks[path]
	if m.pathCleanup[path] != nil || (lock != nil && lock.cleanup != nil) {
		m.retainedPaths[path] = op
		m.bumpSetupProjection()
		m.mu.Unlock()
		return errors.New("staging path awaits its owned cleanup action")
	}
	if m.pathCleanupHasOwnersLocked(op, gate) {
		m.retainedPaths[path] = op
		m.bumpSetupProjection()
		m.mu.Unlock()
		m.log.Warn("onboarding staging path retained for owned process", "module", "onboarding.local",
			"operation_id", operationID(op), "cause_type", "process_cleanup_unconfirmed", "resource_retained", true)
		return errors.New("staging path retained while an owned process remains")
	}
	m.mu.Unlock()
	handled, removeErr := cleanupOwnedSetupStage(m, op, path)
	if !handled && removeErr == nil {
		removeErr = os.RemoveAll(path)
	}
	if removeErr != nil {
		m.mu.Lock()
		m.retainedPaths[path] = op
		m.bumpSetupProjection()
		m.mu.Unlock()
		m.log.Warn("onboarding staging path removal failed", "module", "onboarding.local",
			"operation_id", operationID(op), "cause_type", "staging_cleanup_unconfirmed", "resource_retained", true)
		return errors.New("staging path removal failed")
	}
	if err := m.settleSetupResourcePath(op, path, "released"); err != nil {
		m.mu.Lock()
		m.retainedPaths[path] = op
		m.bumpSetupProjection()
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	if owner, exists := m.retainedPaths[path]; exists && owner != op {
		m.mu.Unlock()
		return errors.New("staging path owner changed")
	}
	delete(m.retainedPaths, path)
	m.bumpSetupProjection()
	m.mu.Unlock()
	return nil
}

func (m *Manager) retainOwnedPathUntil(op *operation, path string, cleanup func() error) error {
	token, err := m.reserveRetainedPathCleanup(op, path, cleanup)
	if err != nil {
		return err
	}
	if err = m.finishRetainedPathCleanup(token, true); err != nil {
		return err
	}
	return m.persistSetup(op)
}

func (m *Manager) hasOwnedProcessFor(op *operation) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if op != nil && op.cleanupProducers != 0 {
		return true
	}
	for process := range m.ownedProcesses {
		if m.processOperations[process] == op {
			return true
		}
	}
	return m.hasLaunchForLocked(op)
}

// forgetPersistedReleasedPathsLocked retires only a live owner's already
// observed and durably saved release. It never touches the current pathname.
// m.mu must be held; callers still check process and launch obligations.
func (m *Manager) forgetPersistedReleasedPathsLocked(op *operation) bool {
	if op == nil || op.setupPersistError || op.setupResourcePersisted != op.setupResourceRevision {
		return false
	}
	forgot := false
	for _, resource := range op.setupResources {
		path := resource.Path
		if path == "" || resource.Kind == "macos_mount" || resource.State != "released" || m.retainedPaths[path] != op || m.setupStageHandles[path] != nil ||
			m.pathCleanup[path] != nil || m.pathAttempts[path] != nil {
			continue
		}
		if lock := m.retainedPathLocks[path]; lock != nil && lock.refs != 0 {
			continue
		}
		matches := 0
		for _, other := range op.setupResources {
			if other.Path == path && other.Kind != "macos_mount" {
				matches++
			}
		}
		if matches == 1 {
			delete(m.retainedPaths, path)
			m.bumpSetupProjection()
			forgot = true
		}
	}
	return forgot
}

func (m *Manager) retryRetainedPaths(ctx context.Context) int {
	m.mu.Lock()
	paths := make([]string, 0, len(m.retainedPaths))
	for path := range m.retainedPaths {
		paths = append(paths, path)
	}
	m.mu.Unlock()
	return m.waitRetainedPaths(ctx, paths)
}

func (m *Manager) retryRetainedPath(path string) bool {
	lock := m.tryRetainedPathOwner(path, nil)
	if lock == nil {
		m.mu.Lock()
		op := m.retainedPaths[path]
		m.mu.Unlock()
		m.log.Warn("onboarding retained resource cleanup is busy", "module", "onboarding.local",
			"operation_id", operationID(op), "cause_type", "staging_cleanup_busy", "resource_retained", true)
		return false
	}
	defer func() {
		m.releaseRetainedPathOwner(path, lock)
	}()
	m.mu.Lock()
	op, cleanup := m.retainedPaths[path], m.pathCleanup[path]
	token := lock.cleanup
	pending := token != nil && !token.ready
	m.mu.Unlock()
	if pending {
		return false
	}
	if op == nil && cleanup == nil {
		return true
	}
	gate, err := m.beginPathCleanup(op, path)
	if err != nil {
		return false
	}
	defer m.endPathCleanup(gate)
	if err := m.verifySetupStageForCleanup(op, path); err != nil {
		return false
	}
	if cleanup != nil {
		if err := cleanup(); err != nil {
			m.log.Warn("onboarding retained resource cleanup action failed", "module", "onboarding.local",
				"operation_id", operationID(op), "cause_type", "staging_cleanup_unconfirmed", "resource_retained", true)
			return false
		}
		m.mu.Lock()
		if lock.cleanup != token {
			m.mu.Unlock()
			return false
		}
		delete(m.pathCleanup, path)
		if token != nil {
			lock.cleanup = nil
			lock.refs--
		}
		m.bumpSetupProjection()
		m.mu.Unlock()
	}
	return m.removeOwnedPathWithGate(op, path, gate) == nil
}
