package ms365mcp

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const verifyTimeout = 30 * time.Second

// Manager implements seam.MS365Gateway. It never holds a token: the server's
// own cache does, and verify asks the server whether it can use it.
type Manager struct {
	layout Layout
	log    *slog.Logger
	life   context.Context

	mu        sync.Mutex
	settings  Settings
	scopes    []string
	state     string
	account   string
	cause     string
	cancelIn  context.CancelFunc // non-nil while a sign-in helper runs
	helperEnd chan struct{}      // closed once the last sign-in helper has exited
	signInID  uint64             // exact attempt allowed to publish completion
	envSource func() string
	op        string
	// sink tells the page that a sign-in settled (state_push.go).
	sink atomic.Pointer[sinkBox]
}

var _ seam.MS365Gateway = (*Manager)(nil)

// NewManager reads the saved ids; life bounds background sign-ins.
func NewManager(life context.Context, dataRoot string, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	m := &Manager{layout: NewLayout(dataRoot), log: log, life: life}
	if s, err := m.layout.readSettings(); err == nil {
		m.settings = s
	} else {
		m.cause = err.Error()
	}
	return m
}

// Status reads the panel. A read that finds the server's answer has moved (a
// verify that now says signed out) tells every other window once.
func (m *Manager) Status(ctx context.Context) (seam.MS365Status, error) {
	status, moved := m.status(ctx)
	if moved {
		m.push("status_read_found_change")
	}
	return status, nil
}

func (m *Manager) status(ctx context.Context) (status seam.MS365Status, moved bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := m.viewLocked()
	defer func() { moved = m.viewLocked() != before }()
	if m.cancelIn == nil && m.state != "error" {
		m.refreshLocked(ctx, "status")
	}
	return m.snapshotLocked(), false
}

// Do runs one action. Whatever the action changed in what the panel shows (a
// verify, a sign-out, a configure, a sign-in starting, or a refusal that left an
// error cause) is pushed once after the lock is released, so a second window or
// the phone follows without having sent the action.
func (m *Manager) Do(ctx context.Context, req seam.MS365ActionRequest) (seam.MS365Status, error) {
	status, moved, err := m.do(ctx, req)
	if moved {
		m.push("action_" + string(req.Action))
	}
	return status, err
}

func (m *Manager) do(ctx context.Context, req seam.MS365ActionRequest) (status seam.MS365Status, moved bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := m.viewLocked()
	defer func() { moved = m.viewLocked() != before }()
	status, err = m.doLocked(ctx, req)
	return status, false, err
}

func (m *Manager) doLocked(ctx context.Context, req seam.MS365ActionRequest) (seam.MS365Status, error) {
	op := string(seam.NewOpaqueID())
	m.op = op
	m.log.Info("ms365 action requested", "module", "mcp.ms365", "operation_id", op, "action", string(req.Action), "state", m.state)
	switch req.Action {
	case seam.MS365ActionConfigure:
		return m.configureLocked(ctx, req, op)
	case seam.MS365ActionSignIn:
		return m.signInLocked(op)
	case seam.MS365ActionSignOut:
		return m.signOutLocked(ctx, op)
	case seam.MS365ActionVerify:
		m.refreshLocked(ctx, op)
		return m.snapshotLocked(), nil
	}
	return seam.MS365Status{}, errors.New("action_unknown: use configure, sign_in, sign_out or verify")
}

func (m *Manager) configureLocked(ctx context.Context, req seam.MS365ActionRequest, op string) (seam.MS365Status, error) {
	if m.cancelIn != nil {
		return seam.MS365Status{}, errors.New("sign_in_pending: a sign-in is waiting in the browser; sign out to cancel it")
	}
	// Sign-in sends no ids. An organization with its own approved application
	// saves its id once in settings.json (client_id); it is kept, not blanked.
	clientSource := "request"
	if req.ClientID == "" {
		req.ClientID, clientSource = m.settings.ClientID, "saved_settings"
		if req.ClientID == "" {
			clientSource = "server_built_in"
		}
	}
	tenantSource := "request"
	if req.TenantID == "" {
		switch tenant := tenantFromCodex(); {
		case m.settings.TenantID != "" && m.settings.TenantID != "organizations":
			req.TenantID, tenantSource = m.settings.TenantID, "saved_settings"
		case tenant != "":
			req.TenantID, tenantSource = tenant, "codex_config"
		default:
			tenantSource = "organizations (none saved, no Codex Microsoft 365 entry on this computer)"
		}
	}
	settings, err := (Settings{ClientID: req.ClientID, TenantID: req.TenantID}).Validate()
	if err != nil {
		m.log.Info("ms365 configure refused", "module", "mcp.ms365", "operation_id", op, "cause", err.Error())
		return seam.MS365Status{}, err
	}
	if _, ok := m.layout.installedVersion(); !ok {
		tc, terr := m.resolveToolchain(true)
		if terr != nil {
			m.log.Warn("ms365 install refused", "module", "mcp.ms365", "operation_id", op, "cause", terr.Error())
			m.state, m.cause = "error", terr.Error()
			return m.snapshotLocked(), terr
		}
		if err := m.layout.install(ctx, m.log, op, tc); err != nil {
			m.state, m.cause = "error", err.Error()
			return m.snapshotLocked(), err
		}
	}
	if err := m.layout.ensure(); err != nil {
		return seam.MS365Status{}, err
	}
	if settings != m.settings {
		m.account, m.state = "", ""
	}
	if err := m.layout.writeSettings(settings); err != nil {
		return seam.MS365Status{}, err
	}
	m.settings, m.scopes, m.cause = settings, nil, ""
	m.log.Info("ms365 configured", "module", "mcp.ms365", "receipt", true, "operation_id", op, "client_id", settings.ClientID, "client_source", clientSource,
		"tenant_id", settings.TenantID, "tenant_source", tenantSource, "auth_dir", m.layout.AuthDir)
	m.refreshLocked(ctx, op)
	return m.snapshotLocked(), nil
}

func (m *Manager) signOutLocked(ctx context.Context, op string) (seam.MS365Status, error) {
	if m.cancelIn != nil {
		// The helper writes the same cache that --logout clears. Until it has stopped, the sign-in stays pending:
		// another sign-in is refused, and pressing Cancel again waits for it again.
		m.cancelIn()
		stop, cancel := context.WithTimeout(ctx, verifyTimeout)
		defer cancel()
		select {
		case <-m.helperEnd:
			m.cancelIn = nil
		case <-stop.Done():
			m.cause = "sign_out_failed: the sign-in helper has not stopped yet; press Cancel sign-in again"
			return m.snapshotLocked(), errors.New(m.cause)
		}
	} else if _, ok := m.layout.installedVersion(); !ok || !m.settings.configured() {
		m.state, m.account = "", ""
		return m.snapshotLocked(), nil
	}
	err := m.clearCacheLocked(ctx, op)
	return m.snapshotLocked(), err
}

func (m *Manager) clearCacheLocked(ctx context.Context, op string) error {
	if m.life.Err() != nil {
		m.state, m.cause = "error", "sign_out_failed: Gormlin is shutting down before the cache could be cleared"
		return errors.New(m.cause)
	}
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	res := m.runServer(ctx, "--logout")
	if res.err != nil || res.exit != 0 {
		m.state, m.cause = "error", "sign_out_failed: exit "+strconv.Itoa(res.exit)+": "+redactLine(lastLine(res.stderr))
		m.log.Warn("ms365 sign-out failed", "module", "mcp.ms365", "operation_id", op, "cause", m.cause)
		return errors.New(m.cause)
	}
	for _, name := range []string{m.layout.TokenCache(), m.layout.SelectedAccount()} {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			m.state, m.cause = "error", "sign_out_incomplete: the server signed out but "+filepath.Base(name)+" could not be removed: "+err.Error()
			m.log.Warn("ms365 sign-out left a credential file", "module", "mcp.ms365", "operation_id", op, "file", filepath.Base(name), "cause", err.Error())
			return errors.New(m.cause)
		}
	}
	m.state, m.account, m.cause = "signed_out", "", ""
	m.log.Info("ms365 signed out", "module", "mcp.ms365", "receipt", true, "operation_id", op, "effect", "server cache cleared by the server's --logout")
	return nil
}

func (m *Manager) snapshotLocked() seam.MS365Status {
	_, installed := m.layout.installedVersion()
	state := m.state
	switch {
	case !installed:
		state = "not_installed"
	case !m.settings.configured():
		state = "not_configured"
	case state == "":
		state = "signed_out"
	}
	scopes := append([]string{}, m.scopes...)
	sort.Strings(scopes)
	status := seam.MS365Status{Installed: installed, Version: Version, ClientID: m.settings.ClientID, TenantID: m.settings.TenantID,
		State: state, Account: m.account, Cause: m.cause, Scopes: scopes, CacheDir: m.layout.AuthDir,
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), OperationID: m.op}
	if installed && m.settings.configured() {
		if cfg, err := m.layout.ServerConfig(m.settings); err == nil {
			status.Server = cfg
		} else {
			status.State, status.Cause = "error", err.Error()
			m.log.Warn("ms365 server prerequisites refused", "module", "mcp.ms365", "cause", status.Cause, "effect", "server_config_unavailable")
		}
	}
	return status
}
