package egress

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Guard applies each agent's live egress policy. Security is read on every
// check, so an Admin edit takes effect on the next call.
type Guard struct {
	Security func() seam.SecurityConfig
	// FullAccess reports a call made under the Full tier. Full skips the
	// built-in network policy only when no explicit deny_private or allowlist
	// policy is configured. User and Admin site rules apply in every tier.
	// nil means no call is treated as Full.
	FullAccess func(context.Context) bool
	Log        *slog.Logger
	Resolver   *net.Resolver // nil uses the system resolver
}

func (g *Guard) policy(agent string) (seam.EgressMode, []string) {
	if g.Security != nil {
		for _, row := range g.Security().Egress {
			if row.Agent == agent {
				return row.Mode, row.Allow
			}
		}
	}
	return seam.EgressDefault, nil
}

func (g *Guard) refuse(agent string, mode seam.EgressMode, dest, rule, how string) *Denied {
	d := &Denied{Destination: dest, Rule: rule, Mode: mode, Agent: agent}
	if g.Log != nil {
		g.Log.Info("egress refused", "module", "egress", "receipt", true, "agent", agent, "policy", string(mode),
			"destination", dest, "rule", rule, "checked_at", how)
	}
	return d
}

// checkHost applies the allowlist rule, which needs the name the agent chose.
func (g *Guard) checkHost(agent string, mode seam.EgressMode, allow []string, host string, port int, how string) error {
	if mode != seam.EgressAllowlist || hostAllowed(allow, host, port) {
		return nil
	}
	return g.refuse(agent, mode, host, "is not on the allowlist", how)
}

// checkIP applies the address rules to one resolved address. An allowlisted
// literal IP is the operator naming that address, so only the allowlist decides.
func (g *Guard) checkIP(agent string, mode seam.EgressMode, allow []string, host string, ip net.IP, port int, how string) error {
	if mode == seam.EgressAllowlist && hostAllowed(allow, ip.String(), port) {
		return nil
	}
	checkMode := mode
	if mode == seam.EgressAllowlist {
		checkMode = seam.EgressDefault
	}
	if rule := classify(checkMode, ip, port); rule != "" {
		dest := ip.String()
		if host != "" && host != dest {
			dest = host + " (" + dest + ")"
		}
		return g.refuse(agent, mode, dest, rule, how)
	}
	return nil
}

// Dialer returns a guarded dial function for agent-chosen destinations: it
// checks the allowlist name, then the address actually being connected to,
// so a name that resolves differently later cannot slip through.
func (g *Guard) Dialer(agent string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		mode, allow := g.policy(agent)
		if g.skipNetworkPolicy(ctx, mode) {
			return (&net.Dialer{Timeout: 30 * time.Second, Resolver: g.Resolver}).DialContext(ctx, network, addr)
		}
		host, portText, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("egress: bad dial address: %w", err)
		}
		port, _ := strconv.Atoi(portText)
		if err := g.checkHost(agent, mode, allow, host, port, "dial"); err != nil {
			return nil, err
		}
		d := net.Dialer{Timeout: 30 * time.Second, Resolver: g.Resolver, Control: func(_, address string, _ syscall.RawConn) error {
			ipText, p, splitErr := net.SplitHostPort(address)
			if splitErr != nil {
				return fmt.Errorf("egress: bad connect address: %w", splitErr)
			}
			pn, _ := strconv.Atoi(p)
			return g.checkIP(agent, mode, allow, host, net.ParseIP(ipText), pn, "connect")
		}}
		return d.DialContext(ctx, network, addr)
	}
}

// full reports a call under the full permission tier.
func (g *Guard) full(ctx context.Context) bool { return g.FullAccess != nil && g.FullAccess(ctx) }

func (g *Guard) skipNetworkPolicy(ctx context.Context, mode seam.EgressMode) bool {
	return mode != seam.EgressDenyPrivate && mode != seam.EgressAllowlist && g.full(ctx)
}

// CheckURL preflights a browser destination using the same rules as Dialer.
// It does not bind the browser's subsequent DNS resolution or socket. Schemes
// that open no network connection (about:, data:, file:) pass.
func (g *Guard) CheckURL(ctx context.Context, agent, raw string) error {
	mode, allow := g.policy(agent)
	if g.skipNetworkPolicy(ctx, mode) {
		return nil
	}
	host, port, network, err := networkTarget(raw)
	if err != nil || !network {
		return err
	}
	_, err = g.checkNetwork(ctx, agent, mode, allow, host, port)
	return err
}

func (g *Guard) checkNetwork(ctx context.Context, agent string, mode seam.EgressMode, allow []string, host string, port int) (int, error) {
	if err := g.checkHost(agent, mode, allow, host, port, "preflight"); err != nil {
		return 0, err
	}
	if ip := net.ParseIP(host); ip != nil {
		return 1, g.checkIP(agent, mode, allow, "", ip, port, "preflight")
	}
	resolver := g.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	ips, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return 0, fmt.Errorf("egress: %s could not be resolved for the policy check (agent %s): %w", host, agent, err)
	}
	for _, ip := range ips {
		if err := g.checkIP(agent, mode, allow, host, ip.IP, port, "preflight"); err != nil {
			return 0, err
		}
	}
	return len(ips), nil
}

// faceAgent labels a browser MCP face refusal, which has no agent policy row.
const faceAgent = "browser-mcp face"

// CheckFaceNavigation preflights a browser MCP face navigation: http, https or
// exactly about:blank, always under deny_private. It reads no agent row,
// allowlist or permission tier, so no configuration can widen it.
func (g *Guard) CheckFaceNavigation(ctx context.Context, raw string) error {
	const mode = seam.EgressDenyPrivate
	raw = strings.TrimSpace(raw)
	if scheme, rest, ok := strings.Cut(raw, ":"); ok && strings.EqualFold(scheme, "about") && rest == "blank" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return g.refuse(faceAgent, mode, "the destination", "is not a valid URL", "preflight")
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return g.refuse(faceAgent, mode, "the destination", "is not an allowed scheme for the browser MCP face (http, https or about:blank)", "preflight")
	}
	if u.Hostname() == "" {
		return g.refuse(faceAgent, mode, "the destination", "has no host", "preflight")
	}
	if p := u.Port(); p != "" {
		// url.Parse accepts any digits, and a browser may read an out-of-range port differently than the rules below do.
		if port, err := strconv.Atoi(p); err != nil || port < 1 || port > 65535 {
			return g.refuse(faceAgent, mode, "the destination", "has a port outside 1-65535", "preflight")
		}
	}
	host, port, _, err := networkTarget(raw)
	if err != nil {
		return err
	}
	checked, err := g.checkNetwork(ctx, faceAgent, mode, nil, host, port)
	if err == nil && checked == 0 {
		// Zero addresses would pass the per-address loop unchecked.
		return fmt.Errorf("egress: %s resolved to no address for the policy check (agent %s)", u.Hostname(), faceAgent)
	}
	return err
}

// networkTarget reads the host and port a URL connects to. network is false
// for schemes that open no connection.
func networkTarget(raw string) (host string, port int, network bool, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", 0, false, fmt.Errorf("egress: destination is not a valid URL")
	}
	defaults := map[string]int{"http": 80, "ws": 80, "https": 443, "wss": 443, "ftp": 21}
	port, network = defaults[strings.ToLower(u.Scheme)]
	if !network {
		return "", 0, false, nil
	}
	if p := u.Port(); p != "" {
		port, _ = strconv.Atoi(p)
	}
	return u.Hostname(), port, true, nil
}
