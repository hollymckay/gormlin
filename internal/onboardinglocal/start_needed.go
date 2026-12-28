package onboardinglocal

import (
	"net"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// StartNeeded starts the Ollama installed on this computer at each address in endpoints that needs it. An address on
// another machine is not looked at, and an address where something listens is left alone: that is the person's own
// Ollama. It returns when each started server listens, has ended, or has not listened within daemonAnswerLimit.
func (m *Manager) StartNeeded(revision uint64, endpoints []string) {
	if !m.beginOwnedWork() {
		return
	}
	defer m.wg.Done()
	for _, endpoint := range endpoints {
		host, ok := ownedOllamaHost(endpoint)
		if !ok || listens(host) {
			continue
		}
		installed := m.installer.observe(m.ctx, m, nil)
		if installed.state != "installed" {
			m.log.Info("the needed Ollama is not installed on this computer", "module", "onboarding.local", "target", host, "install_state", installed.state)
			return
		}
		op := &operation{id: "start-with-gormlin", kind: "start", endpoint: endpoint, revision: revision, ctx: m.ctx, cancel: func() {},
			stateScope: m.ensureStateDelivery().global, view: seam.LocalModelOperation{Status: "running"}}
		started := time.Now()
		if err := m.installer.start(m.ctx, m, op, installed.appPath); err != nil {
			m.log.Warn("Ollama could not be started", "module", "onboarding.local", "effect", "finding by meaning and this computer's Ollama models do not work until it is started in Admin", "target", host, "cause", err.Error())
			continue
		}
		up := m.waitListens(op, host)
		m.changedGlobal() // the setup page and Admin read again what is true now
		if m.ctx.Err() != nil {
			return
		}
		if !up {
			m.log.Warn("Ollama was started but does not answer", "module", "onboarding.local", "effect", "finding by meaning and this computer's Ollama models do not work until it is started in Admin", "target", host, "waited_ms", time.Since(started).Milliseconds())
			continue
		}
		m.log.Info("Ollama started with Gormlin", "module", "onboarding.local", "target", host, "elapsed_ms", time.Since(started).Milliseconds())
	}
}

func (m *Manager) waitListens(op *operation, host string) bool {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for deadline := time.Now().Add(daemonAnswerLimit); time.Now().Before(deadline); {
		if listens(host) {
			return true
		}
		m.mu.Lock()
		ended := op.process == nil
		m.mu.Unlock()
		if ended {
			return false
		}
		select {
		case <-m.ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return false
}

func listens(host string) bool {
	connection, err := net.DialTimeout("tcp", host, 3*time.Second)
	if err != nil {
		return false
	}
	_ = connection.Close()
	return true
}
