package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func (m *Manager) Status(ctx context.Context) ([]seam.MCPServerState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := append([]string(nil), m.order...)
	if len(names) == 0 {
		names = sortedNames(m.servers)
	}
	out := make([]seam.MCPServerState, 0, len(names))
	for _, name := range names {
		if e := m.servers[name]; e != nil {
			out = append(out, m.stateLocked(name, e))
		}
	}
	return out, nil
}

func (m *Manager) Enable(ctx context.Context, name string) (seam.MCPServerState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	e := m.servers[name]
	if e == nil {
		m.mu.Unlock()
		return seam.MCPServerState{}, unknownServer(name)
	}
	cfg, rev := cloneConfig(e.config), e.revision
	connected := e.current != nil && e.runtimeEnabled
	if connected {
		state := m.stateLocked(name, e)
		m.mu.Unlock()
		return state, nil
	}
	prep := m.beginPreparationLocked(ctx, e, cfg, rev)
	m.mu.Unlock()
	m.statusMoved(name, "enable_connecting")
	state, err := m.runPreparation(prep)
	return state, err
}

func (m *Manager) Disable(ctx context.Context, name string) (seam.MCPServerState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return seam.MCPServerState{}, err
	}
	m.mu.Lock()
	e := m.servers[name]
	if e == nil {
		m.mu.Unlock()
		return seam.MCPServerState{}, unknownServer(name)
	}
	invalidatePreparation(e)
	old := make(map[*runtimeSession]bool, len(e.sessions))
	for session := range e.sessions {
		old[session] = true
	}
	m.clearLanesLocked(e)
	e.current = nil
	e.runtimeEnabled = false
	e.runtimeDisabled = true
	e.state = "stopped"
	e.cause = ""
	e.observed = time.Now().UTC()
	state := m.stateLocked(name, e)
	m.mu.Unlock()
	m.statusMoved(name, "disabled")
	diag.Withdraw(m.log, connectorSentence(name))
	for session := range old {
		session.retire(true)
	}
	return state, nil
}

func (m *Manager) Reconnect(ctx context.Context, name string) (seam.MCPServerState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	e := m.servers[name]
	if e == nil {
		m.mu.Unlock()
		return seam.MCPServerState{}, unknownServer(name)
	}
	cfg, rev := cloneConfig(e.config), e.revision
	prep := m.beginPreparationLocked(ctx, e, cfg, rev)
	m.mu.Unlock()
	m.statusMoved(name, "reconnect_connecting")
	return m.runPreparation(prep)
}

func (m *Manager) Catalog(ctx context.Context, name string, refresh bool) ([]seam.MCPRemoteTool, error) {
	s, err := m.acquire(name)
	if err != nil {
		return nil, err
	}
	defer s.release()
	if refresh {
		if err := s.refreshCatalog(ctx); err != nil {
			if isAuthenticationError(err) {
				m.markAuthenticationRequired(name, s)
				execution := tools.ExecutionContextFrom(ctx)
				operationID := execution.OperationID
				if operationID == "" {
					operationID = seam.NewOpaqueID()
				}
				m.log.Info("mcp client authentication required", "module", "mcp.client", "operation_id", operationID,
					"server", name, "generation", s.generation, "decision_point", "authorization",
					"decision", "auth_required", "cause", "http_401_or_403")
				return nil, errors.New(authRequiredMessage)
			}
			return nil, err
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.catalogStale {
		return nil, errors.New("MCP catalog is stale; explicit refresh failed")
	}
	return cloneTools(s.catalog), nil
}

func (m *Manager) acquire(name string) (*runtimeSession, error) {
	m.mu.RLock()
	e := m.servers[name]
	if e == nil {
		valid := append([]string(nil), m.order...)
		m.mu.RUnlock()
		sort.Strings(valid)
		return nil, unknownServerWithNames(name, valid)
	}
	if !e.runtimeEnabled || e.current == nil {
		m.mu.RUnlock()
		return nil, errors.New("MCP server is not runtime-enabled")
	}
	s := e.current
	if !s.acquire() {
		m.mu.RUnlock()
		return nil, errors.New("MCP server connection is closing")
	}
	m.mu.RUnlock()
	return s, nil
}
func cloneTools(in []seam.MCPRemoteTool) []seam.MCPRemoteTool {
	out := make([]seam.MCPRemoteTool, len(in))
	for i, t := range in {
		out[i] = seam.MCPRemoteTool{Name: t.Name, Descriptor: append(json.RawMessage(nil), t.Descriptor...)}
	}
	return out
}

func unknownServer(name string) error { return fmt.Errorf("MCP server %q is not configured", name) }
func unknownServerWithNames(name string, names []string) error {
	return fmt.Errorf("MCP server %q is not configured; valid names: %v", name, names)
}
