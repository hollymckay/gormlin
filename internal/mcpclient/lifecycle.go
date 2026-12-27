package mcpclient

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type preparation struct {
	operationID seam.OpaqueID
	entry       *serverEntry
	config      seam.MCPServerConfig
	revision    uint64
	intent      uint64
	generation  uint64
	ctx         context.Context
	cancel      context.CancelFunc
	stopCaller  func() bool
}

var errPreparationSuperseded = errors.New("MCP connection preparation was superseded")

// ApplyConfig updates the desired server list and prepares independent changes concurrently.
func (m *Manager) ApplyConfig(ctx context.Context, configs []seam.MCPServerConfig, revision uint64) error {
	if err := validateConfigList(configs); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	seen := make(map[string]bool, len(configs))
	for _, config := range configs {
		seen[config.Name] = true
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("MCP manager is closed")
	}
	retire := make(map[*runtimeSession]bool)
	preparations := make([]*preparation, 0)
	// moved: the server list or a server's state changed, so mcp.status is pushed once the lock is released.
	moved, orderBefore := false, append([]string(nil), m.order...)
	var over []string // servers that are gone or switched off: what was said about them is over
	for name, entry := range m.servers {
		if !seen[name] {
			moved = true
			over = append(over, name)
			invalidatePreparation(entry)
			for session := range entry.sessions {
				retire[session] = true
			}
			m.clearLanesLocked(entry)
			delete(m.servers, name)
		}
	}
	m.order = m.order[:0]
	for _, config := range configs {
		m.order = append(m.order, config.Name)
		entry, existed := m.servers[config.Name]
		if !existed {
			entry = &serverEntry{sessions: map[*runtimeSession]struct{}{}}
			m.servers[config.Name] = entry
		}
		oldConfig, wasSavedEnabled := entry.config, entry.config.Enabled
		changed := !sameConfig(oldConfig, config)
		wasPreparing := entry.preparing != nil
		entry.config, entry.revision = cloneConfig(config), revision
		if !config.Enabled {
			if existed && !changed {
				entry.observed = time.Now().UTC()
				continue
			}
			over = append(over, config.Name)
			invalidatePreparation(entry)
			for session := range entry.sessions {
				retire[session] = true
			}
			m.clearLanesLocked(entry)
			entry.current, entry.runtimeEnabled = nil, false
			entry.state, entry.cause, entry.observed = "stopped", "", time.Now().UTC()
			moved = true
			continue
		}
		if !changed && wasPreparing && entry.prepareContext != nil && entry.prepareContext.Err() == nil {
			entry.observed = time.Now().UTC()
			continue
		}
		if !changed && entry.current != nil && entry.runtimeEnabled {
			entry.observed = time.Now().UTC()
			continue
		}
		// A revision-only update must preserve an explicit runtime disable. A
		// newly enabled or actually changed server still prepares automatically.
		if !existed || !wasSavedEnabled || changed || !entry.runtimeDisabled {
			preparations = append(preparations, m.beginPreparationLocked(ctx, entry, config, revision))
			moved = true
		}
	}
	moved = moved || !slices.Equal(orderBefore, m.order)
	m.mu.Unlock()
	for _, name := range over {
		diag.Withdraw(m.log, connectorSentence(name))
	}
	if moved {
		m.statusMoved("", "config_applied")
	}
	for session, cancel := range retire {
		session.retire(cancel)
	}

	var wg sync.WaitGroup
	errs := make(chan error, len(preparations))
	for _, prep := range preparations {
		wg.Add(1)
		go func(p *preparation) {
			defer wg.Done()
			_, err := m.runPreparation(p)
			if err != nil {
				errs <- err
			}
		}(prep)
	}
	wg.Wait()
	close(errs)
	var failures []error
	for err := range errs {
		if !errors.Is(err, errPreparationSuperseded) && !errors.Is(err, context.Canceled) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func sameConfig(a, b seam.MCPServerConfig) bool { return reflect.DeepEqual(a, b) }

// beginPreparationLocked assigns intent before asynchronous work can race a
// disable, removal, or newer configuration.
func (m *Manager) beginPreparationLocked(ctx context.Context, e *serverEntry, cfg seam.MCPServerConfig, revision uint64) *preparation {
	if e.preparing != nil {
		e.preparing()
	}
	e.intent++
	e.nextGeneration++
	prepCtx, cancel := context.WithCancel(m.ctx)
	stopCaller := context.AfterFunc(ctx, cancel)
	e.preparing = cancel
	e.prepareContext = prepCtx
	e.runtimeDisabled = false
	e.state, e.cause, e.observed = "connecting", "", time.Now().UTC()
	m.prepWG.Add(1)
	// The tool call's operation ID when one dispatched this, so the stdio
	// child's credential-withholding receipt correlates with the call.
	return &preparation{operationID: newOperationID(ctx), entry: e, config: cloneConfig(cfg), revision: revision,
		intent: e.intent, generation: e.nextGeneration, ctx: prepCtx, cancel: cancel, stopCaller: stopCaller}
}

func invalidatePreparation(e *serverEntry) {
	e.intent++
	if e.preparing != nil {
		e.preparing()
		e.preparing = nil
	}
}

func (m *Manager) runPreparation(p *preparation) (seam.MCPServerState, error) {
	defer m.prepWG.Done()
	defer func() { p.stopCaller(); p.cancel() }()
	if failure := unreadableSecret(p.config); failure != nil {
		return m.finishPreparationFailure(p, *failure)
	}
	reviewedLaunches := m.reviewedLaunchMatches(p.config)
	session, err := openRuntime(p.ctx, m.ctx, p.config, p.operationID, p.generation, p.revision, m.log, m.changed, m.confiner, m.requestDeps(), "")
	if err != nil {
		return m.finishPreparationFailure(p, err)
	}

	session.reviewedLaunches = reviewedLaunches
	m.mu.Lock()
	if m.sessions == nil {
		m.sessions = map[*runtimeSession]struct{}{}
	}
	session.onClose = func() { m.forgetSession(p.entry, session) }
	m.sessions[session] = struct{}{}
	if p.entry.sessions == nil {
		p.entry.sessions = map[*runtimeSession]struct{}{}
	}
	p.entry.sessions[session] = struct{}{}
	valid := !m.closed && m.servers[p.config.Name] == p.entry && p.entry.intent == p.intent &&
		p.ctx.Err() == nil && sameConfig(p.entry.config, p.config)
	if !valid {
		state := m.latestStateLocked(p.config.Name)
		cause := preparationObsoleteError(p)
		m.mu.Unlock()
		session.retire(true)
		return state, cause
	}
	old := p.entry.current
	p.entry.current, p.entry.gen, p.entry.runtimeEnabled = session, p.generation, true
	p.entry.state, p.entry.cause, p.entry.observed = "connected", "", time.Now().UTC()
	p.entry.preparing = nil
	// The conversations' sessions opened under the replaced connection go with
	// it; each conversation's next call opens one under this one.
	var replacedLanes []*runtimeSession
	if old != nil {
		replacedLanes = m.dropLanesLocked(p.entry, old, laneConnectionReplaced)
	}
	state := m.stateLocked(p.config.Name, p.entry)
	m.mu.Unlock()
	m.statusMoved(p.config.Name, "connected")
	diag.Withdraw(m.log, connectorSentence(p.config.Name))
	// From here an end the manager did not ask for marks the server failed (session_end.go).
	if ended, err := session.watchEnd(func(err error) { m.sessionEnded(p.entry, session, err) }); ended {
		m.sessionEnded(p.entry, session, err)
	}
	session.queueCatalogChange()
	m.reconcileSession(p.config.Name, session)
	if old != nil {
		retireAll(replacedLanes)
		old.retire(false)
	}
	m.log.Info("mcp client connection ready", "module", "mcp.client", "server", p.config.Name, "transport", p.config.Transport, "generation", p.generation, "config_revision", p.revision, "shared", p.config.SharesSession(), "catalog_count", state.CatalogCount, "catalog_stale", state.CatalogStale)
	return state, nil
}

func (m *Manager) finishPreparationFailure(p *preparation, err error) (seam.MCPServerState, error) {
	cause, stderr := failureDetails(err)
	m.mu.Lock()
	current := m.servers[p.config.Name]
	var replaced *runtimeSession
	var replacedLanes []*runtimeSession
	if current == p.entry && current.intent == p.intent {
		current.preparing = nil
		current.state, current.cause, current.observed, current.stderrTail = "failed", cause, time.Now().UTC(), stderr
		if cause == "auth_required" {
			current.state = "auth_required"
			current.cause = authRequiredMessage
		}
		// A failed Reconnect must not leave the row saying failed while tool calls still go to the session it was
		// replacing (acquire serves entry.current while runtimeEnabled): retire that session so both agree.
		replaced, current.current, current.runtimeEnabled = current.current, nil, false
		if replaced != nil {
			replacedLanes = m.dropLanesLocked(p.entry, replaced, laneConnectionGone)
		}
	}
	state := m.stateLocked(p.config.Name, p.entry)
	currentIntent := current == p.entry && current.intent == p.intent
	if !currentIntent {
		state = m.latestStateLocked(p.config.Name)
	}
	m.mu.Unlock()
	if replaced != nil {
		retireAll(replacedLanes)
		replaced.retire(true)
	}
	if !currentIntent {
		return state, preparationObsoleteError(p)
	}
	m.statusMoved(p.config.Name, "connection_"+state.State)
	if cause == "auth_required" {
		m.log.Info("mcp client authentication required", "module", "mcp.client", "operation_id", p.operationID,
			"server", p.config.Name, "generation", p.generation, "config_revision", p.revision,
			"decision_point", "authorization", "decision", "auth_required", "cause", "http_401_or_403")
	} else {
		retry := timeoutRetryCandidate(p, cause) // boot_timeout_retry.go
		effect := "MCP server unavailable"
		if retry {
			effect = "MCP server unavailable; one automatic retry is scheduled"
		}
		args := []any{"module", "mcp.client", "operation_id", p.operationID,
			"server", p.config.Name, "generation", p.generation, "config_revision", p.revision, "cause", cause, "effect", effect}
		if !retry { // a scheduled retry may still fix it, so only the last failure asks for action
			args = append(args, diag.PersonCan, connectorSentence(p.config.Name))
		}
		m.log.Warn("mcp client connection preparation failed", args...)
		if retry {
			m.scheduleTimeoutRetry(p, p.intent)
		}
	}
	return state, errors.New(cause)
}

func (m *Manager) latestStateLocked(name string) seam.MCPServerState {
	if entry := m.servers[name]; entry != nil {
		return m.stateLocked(name, entry)
	}
	return seam.MCPServerState{Name: name, State: "stopped"}
}

func preparationObsoleteError(p *preparation) error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	return errPreparationSuperseded
}

func (m *Manager) forgetSession(entry *serverEntry, session *runtimeSession) {
	m.mu.Lock()
	delete(m.sessions, session)
	delete(entry.sessions, session)
	m.mu.Unlock()
}
