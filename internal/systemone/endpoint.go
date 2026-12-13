package systemone

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jeffpierce/gormlin/internal/routing"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Endpoint is the configuration accepted for one routing operation. A later edit
// applies to a later operation, never to another request in this one.
type Endpoint struct {
	URL      string
	Revision uint64
	// KeepAlive is the operator's Ollama keep_alive for the decision model
	// (Admin's Auto router keep-alive). Empty takes defaultDecisionKeepAlive.
	KeepAlive string
}

// defaultDecisionKeepAlive is what Auto asks Ollama to keep the decision model
// loaded for when the captured setting is empty (a capture without the field).
// It matches the configuration default (defaultRoutingDecisionKeepAlive): after
// 30 idle minutes Ollama unloads the router, so an unused router does not hold
// memory.
const defaultDecisionKeepAlive = "30m"

// effectiveKeepAlive is the string sent on every decision request: the bound
// setting as-is, or defaultDecisionKeepAlive when it is empty.
func effectiveKeepAlive(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return defaultDecisionKeepAlive
	}
	return value
}

func (c *Client) capture(ctx context.Context) (*Client, error) {
	if c.endpoint != nil {
		endpoint, err := c.endpoint(ctx)
		if err != nil {
			cause := fmt.Sprintf("configuration_read_failed (%T)", err)
			var typed seam.TypedError
			if errors.As(err, &typed) {
				cause = string(typed.Code) + ":" + typed.UnderlyingCause.Type + ": " + typed.Message
			}
			c.log.Warn("routing: configuration unreadable", "receipt", true, "cause", cause)
			return nil, &routing.DecideError{Cause: routing.DeciderConfigFailed, Message: "Auto could not read its configuration; no decision request was sent. " + cause}
		}
		return c.Bind(endpoint)
	}
	return c.Bind(Endpoint{URL: c.baseURL(ctx)})
}

// Bind captures a destination before selection/status can make any network call.
// Children own their processor evidence, held status and model observations.
func (c *Client) Bind(endpoint Endpoint) (*Client, error) {
	owner := c
	if c.owner != nil {
		owner = c.owner
	}
	raw := strings.TrimRight(strings.TrimSpace(endpoint.URL), "/")
	if raw == "" {
		raw = owner.base
	}
	parsed, err := url.Parse(raw)
	if err != nil || !localURL(raw) {
		label := "invalid_endpoint"
		if err == nil {
			label = parsed.Scheme + "://" + parsed.Host
		}
		return nil, &endpointRefusal{label: label, decide: &routing.DecideError{Cause: routing.DeciderNotLocal, Message: "Auto asks only this machine's Ollama; the configured Ollama URL " +
			label + " is not this machine. Configure localhost or a loopback address to use Auto."}}
	}

	keepAlive := effectiveKeepAlive(endpoint.KeepAlive)
	key := fmt.Sprintf("%d:%s:%s", endpoint.Revision, raw, keepAlive)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if child := owner.children[key]; child != nil {
		return child, nil
	}
	transport := localTransport(parsed)
	child := &Client{bound: true, revision: endpoint.Revision, owner: owner, base: raw, keepAlive: keepAlive,
		digest: owner.digest, digestSource: owner.digestSource, lifetime: owner.lifetime,
		http: &http.Client{Transport: transport, CheckRedirect: transport.redirect}, log: owner.log.With("decision_endpoint", parsed.Scheme+"://"+parsed.Host, "decision_config_revision", endpoint.Revision)}
	// Only retained lookup entries are bounded. An operation keeps its own client
	// alive, including its download, even after a new configuration replaces it.
	if len(owner.children) >= 8 {
		owner.children = make(map[string]*Client)
	}
	owner.children[key] = child
	return child, nil
}

// keepAliveValue is what this client sends as keep_alive: its bound setting, or
// defaultDecisionKeepAlive for a client that never bound one.
func (c *Client) keepAliveValue() string { return effectiveKeepAlive(c.keepAlive) }

func (c *Client) endpointLabel() string {
	u, err := url.Parse(c.base)
	if err != nil {
		return "invalid_endpoint"
	}
	return u.Scheme + "://" + u.Host
}

// endpointRefusal is a configured endpoint Auto will not call. Its label is the
// endpoint's scheme://host: it names the destination for the operator without
// the URL's credentials, path or query.
type endpointRefusal struct {
	label  string
	decide *routing.DecideError
}

func (e *endpointRefusal) Error() string { return e.decide.Error() }
func (e *endpointRefusal) Unwrap() error { return e.decide }

func endpointDecisionError(err error) *routing.DecideError {
	var typed *routing.DecideError
	if errors.As(err, &typed) {
		return typed
	}
	return &routing.DecideError{Cause: routing.DeciderOriginRefused, Message: "Auto refused a request outside its captured local Ollama endpoint."}
}

func endpointStatus(err error) routing.DeciderStatus {
	failure := endpointDecisionError(err)
	status := routing.DeciderStatus{Cause: failure.Cause, Message: failure.Message}
	var refusal *endpointRefusal
	if errors.As(err, &refusal) {
		status.OllamaURL = refusal.label
	}
	return status
}

// A download is still one operator-started operation across endpoint edits.
func (c *Client) beginPull() *Client {
	owner := c.owner
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.activePull != nil {
		return owner.activePull
	}
	owner.activePull = c
	return nil
}
func (c *Client) endPull() {
	owner := c.owner
	owner.mu.Lock()
	if owner.activePull == c {
		owner.activePull = nil
	}
	owner.mu.Unlock()
}

// requestURL keeps the configured path/query and authentication at their intended
// URL components instead of concatenating an API path after a query/fragment.
func (c *Client) requestURL(path string) string {
	u, _ := url.Parse(c.base)
	u.Path = strings.TrimRight(u.Path, "/") + path
	u.RawPath, u.Fragment = "", ""
	return u.String()
}

func (c *Client) withActivePull(status routing.DeciderStatus) routing.DeciderStatus {
	owner := c
	if c.owner != nil {
		owner = c.owner
	}
	owner.mu.Lock()
	active := owner.activePull
	owner.mu.Unlock()
	if active == nil {
		return status
	}
	active.mu.Lock()
	if active.pull != nil {
		copied := *active.pull
		status.Pull = &copied
	}
	active.mu.Unlock()
	return status
}

// Unavailable retains the routing/UI surface for a configured endpoint that
// cannot be used locally. Resolving an account model list itself needs no Ollama.
func Unavailable(err error) routing.Decider { return unavailableDecider{endpointStatus(err)} }

type unavailableDecider struct{ status routing.DeciderStatus }

func (u unavailableDecider) Status(context.Context) routing.DeciderStatus    { return u.status }
func (u unavailableDecider) StartPull(context.Context) routing.DeciderStatus { return u.status }
func (u unavailableDecider) Decide(context.Context, routing.DecisionState) (routing.Verdict, error) {
	return routing.Verdict{}, &routing.DecideError{Cause: u.status.Cause, Message: u.status.Message}
}
