package ms365mcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// serverRun runs one of the pinned server's one-shot flags unsandboxed (the
// host, not an agent, runs it) with the same environment and scope flags as
// the running server, so a sign-in lands in the cache the server reads. ctx
// alone bounds the run: a sign-in waits as long as the person needs.
func (m *Manager) runServer(ctx context.Context, flag string) childResult {
	tc, err := m.resolveToolchain(false)
	if err != nil {
		return childResult{exit: -1, err: err}
	}
	args := append([]string{m.layout.Entry(), flag}, scopeArgs()...)
	if flag == "--login" {
		args = append(args, "--auth-browser")
	}
	return runChild(ctx, m.layout.Root, tc.node, args, helperEnv(envList(m.layout.serverEnv(m.settings))...))
}

type loginReport struct {
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	UserData struct {
		UserPrincipalName string `json:"userPrincipalName"`
	} `json:"userData"`
}

// parseReport reads the server's one-line JSON report from its stdout.
func parseReport(stdout string) (loginReport, bool) {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); strings.HasPrefix(line, "{") {
			var r loginReport
			if json.Unmarshal([]byte(line), &r) == nil {
				return r, true
			}
		}
	}
	return loginReport{}, false
}

// refreshLocked asks the server whether its cache holds a usable sign-in. With
// no cache file there is nothing to ask, so no process starts.
func (m *Manager) refreshLocked(ctx context.Context, op string) {
	if _, ok := m.layout.installedVersion(); !ok || !m.settings.configured() {
		return
	}
	if len(m.scopes) == 0 {
		m.loadScopesLocked(ctx)
	}
	if _, err := os.Stat(m.layout.TokenCache()); err != nil {
		m.state, m.account = "signed_out", "" // a failed sign-in's cause stays visible until the next action
		return
	}
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	res := m.runServer(ctx, "--verify-login")
	report, ok := parseReport(res.stdout)
	switch {
	case res.err != nil:
		m.state, m.cause = "error", "verify_failed: "+res.err.Error()
	case ok && report.Success:
		m.state, m.account, m.cause = "signed_in", report.UserData.UserPrincipalName, ""
	case ok:
		m.state, m.account, m.cause = "signed_out", "", "session_unusable: "+redactLine(report.Message)
	default:
		m.state, m.cause = "error", "verify_failed: exit "+strconv.Itoa(res.exit)+": "+redactLine(lastLine(res.stderr))+res.overflowNote()
	}
	m.log.Info("ms365 verify observed", "module", "mcp.ms365", "receipt", true, "operation_id", op, "state", m.state,
		"cause", m.cause, "duration_ms", res.duration.Milliseconds(), "account_present", m.account != "")
}

func (m *Manager) loadScopesLocked(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	res := m.runServer(ctx, "--list-permissions")
	var out struct {
		Permissions []string `json:"permissions"`
	}
	// The scope list feeds the panel's tenant checklist; a failed read is reported, never left as an empty list
	// that looks like "the server asks for nothing".
	var cause string
	switch {
	case res.err != nil:
		cause = res.err.Error()
	case res.exit != 0:
		cause = "exit " + strconv.Itoa(res.exit) + ": " + redactLine(lastLine(res.stderr))
	default:
		if err := json.Unmarshal([]byte(res.stdout), &out); err != nil {
			cause = "unreadable permissions list: " + err.Error()
		}
	}
	if cause != "" {
		m.log.Warn("ms365 permissions not read", "module", "mcp.ms365", "cause", cause+res.overflowNote(),
			"effect", "the panel lists no scopes until the next status read")
		return
	}
	sort.Strings(out.Permissions)
	m.scopes = out.Permissions
}

// signInLocked starts the helper that opens the system browser and returns
// at once; the browser step can take minutes, longer than a bridge request.
func (m *Manager) signInLocked(op string) (seam.MS365Status, error) {
	if _, ok := m.layout.installedVersion(); !ok || !m.settings.configured() {
		return seam.MS365Status{}, errors.New("not_configured: install the server and save the client ID first")
	}
	if m.cancelIn != nil {
		return seam.MS365Status{}, errors.New("sign_in_pending: a sign-in is already waiting in the browser; sign out to cancel it")
	}
	ctx, cancel := context.WithCancel(m.life)
	m.cancelIn, m.state, m.cause, m.account = cancel, "signing_in", "", ""
	m.signInID++
	m.helperEnd = make(chan struct{})
	m.log.Info("ms365 sign-in starting", "module", "mcp.ms365", "receipt", true, "operation_id", op, "client_id", m.settings.ClientID,
		"tenant_id", m.settings.TenantID, "decision", "system browser via the pinned server's --auth-browser loopback redirect")
	go m.finishSignIn(ctx, cancel, m.helperEnd, m.signInID, op)
	return m.snapshotLocked(), nil
}

func (m *Manager) finishSignIn(ctx context.Context, cancel context.CancelFunc, ended chan struct{}, id uint64, op string) {
	defer cancel()
	res := m.runServer(ctx, "--login")
	close(ended)
	m.publishSignIn(ctx, id, op, res)
}

// publishSignIn records the current attempt's outcome and then tells the page;
// a cancelled or replaced attempt's late completion changes nothing.
func (m *Manager) publishSignIn(ctx context.Context, id uint64, op string, res childResult) {
	if m.settleSignIn(ctx, id, op, res) {
		m.signInSettled()
	}
}

func (m *Manager) settleSignIn(ctx context.Context, id uint64, op string, res childResult) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id != m.signInID || m.cancelIn == nil {
		m.log.Info("ms365 sign-in completion discarded", "module", "mcp.ms365", "operation_id", op, "cause", "cancelled_or_replaced", "duration_ms", res.duration.Milliseconds())
		return false
	}
	m.cancelIn = nil
	if ctx.Err() != nil {
		// The request stopped waiting before the helper exited. It may have written credentials on its way out.
		if m.clearCacheLocked(m.life, op) == nil {
			m.cause = "sign_in_cancelled"
		}
		m.log.Info("ms365 sign-in cancelled", "module", "mcp.ms365", "operation_id", op, "cause", ctx.Err().Error())
		return true
	}
	report, ok := parseReport(res.stdout)
	if res.err == nil && res.exit == 0 && ok && report.Success {
		m.state, m.account, m.cause = "signed_in", report.UserData.UserPrincipalName, ""
		m.log.Info("ms365 sign-in completed", "module", "mcp.ms365", "receipt", true, "operation_id", op, "duration_ms", res.duration.Milliseconds(), "account_present", m.account != "")
		return true
	}
	m.state, m.cause = "signed_out", signInCause(res)
	if ok && !report.Success && !aadsts.MatchString(res.stderr) {
		m.cause = "sign_in_failed: " + redactLine(report.Message)
	}
	m.log.Warn("ms365 sign-in failed", "module", "mcp.ms365", "operation_id", op, "cause", m.cause, "exit", res.exit, "duration_ms", res.duration.Milliseconds())
	return true
}
