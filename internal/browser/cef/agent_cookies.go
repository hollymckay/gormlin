//go:build windows || darwin || linux

package cef

/*
#include <stdint.h>
#include "shim.h"
extern int shim_agent_cookies_visit(int handle, uint64_t request);
extern int shim_agent_cookie_set(int handle, uint64_t request, int index,
    const unsigned short* url, int url_len, const unsigned short* name, int name_len,
    const unsigned short* value, int value_len, const unsigned short* domain, int domain_len,
    const unsigned short* path, int path_len, int secure, int httponly,
    long long creation, int has_expires, long long expires, int same_site, int priority);
*/
import "C"

// agent_cookies.go -- a headless agent page's own request-context cookies
// (shim_agent_cookies.c), for a browser MCP session bound to a persistent
// profile. The manager is the page's actual context's, which its siblings
// share and nothing else does. A request a caller stopped waiting for is
// dropped, so a late native callback finds nothing and writes nothing.

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

type agentCookieRequest struct {
	mu                          sync.Mutex
	cookies                     []SecureCookie
	total, pending              int
	failed                      int
	results                     []int8 // per imported index: 0 unreported, 1 set, -1 failed
	invalid, capped, incomplete bool
	done                        chan struct{}
	closed                      bool
}

var (
	agentCookieID       atomic.Uint64
	agentCookieMu       sync.Mutex
	agentCookieRequests = map[uint64]*agentCookieRequest{}
)

func newAgentCookieRequest(pending int) (uint64, *agentCookieRequest) {
	r := &agentCookieRequest{pending: pending, results: make([]int8, pending), done: make(chan struct{})}
	id := agentCookieID.Add(1)
	agentCookieMu.Lock()
	agentCookieRequests[id] = r
	agentCookieMu.Unlock()
	return id, r
}

func dropAgentCookieRequest(id uint64) {
	agentCookieMu.Lock()
	delete(agentCookieRequests, id)
	agentCookieMu.Unlock()
}

func findAgentCookieRequest(id uint64) *agentCookieRequest {
	agentCookieMu.Lock()
	defer agentCookieMu.Unlock()
	return agentCookieRequests[id]
}

func (r *agentCookieRequest) finishLocked() {
	if !r.closed {
		r.closed = true
		close(r.done)
	}
}

// agentSession is the ticket's published page, or an error when it has none.
func (t *AgentCreationTicket) agentSession() (*AgentSession, error) {
	o, _ := t.Observe()
	if !o.Ready || o.Terminal || o.Session == nil || o.Session.FetchSession == nil {
		return nil, errors.New("cef: the agent page is not open")
	}
	return o.Session, nil
}

// ExportCookies is every cookie of the page's request context. Only a
// complete, uncapped visit is returned; anything else is an error.
func (t *AgentCreationTicket) ExportCookies(ctx context.Context) ([]SecureCookie, error) {
	s, err := t.agentSession()
	if err != nil {
		return nil, err
	}
	id, r := newAgentCookieRequest(0)
	defer dropAgentCookieRequest(id)
	if err := s.windowlessCall(ctx, func() error {
		if C.shim_agent_cookies_visit(C.int(s.handle), C.uint64_t(id)) == 0 {
			return errors.New("cef: agent cookie visit was refused")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.invalid || r.capped || r.incomplete || len(r.cookies) != r.total {
		return nil, fmt.Errorf("cef: agent cookie export was incomplete or capped (%d of %d)", len(r.cookies), r.total)
	}
	return append([]SecureCookie(nil), r.cookies...), nil
}

// ImportCookies sets each cookie in the page's request context; it succeeds
// only when every set was confirmed, and refuses more than SecureCookieCap.
func (t *AgentCreationTicket) ImportCookies(ctx context.Context, cookies []SecureCookie) error {
	if len(cookies) > SecureCookieCap {
		return fmt.Errorf("cef: %d agent cookies exceeds the %d cookie bound", len(cookies), SecureCookieCap)
	}
	if len(cookies) == 0 {
		return nil
	}
	s, err := t.agentSession()
	if err != nil {
		return err
	}
	snapshot := append([]SecureCookie(nil), cookies...)
	id, r := newAgentCookieRequest(len(snapshot))
	defer dropAgentCookieRequest(id)
	if err := s.windowlessCall(ctx, func() error {
		for i, c := range snapshot {
			if setAgentCookie(s.handle, id, i, c) == 0 {
				r.recordSet(i, false)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed != 0 {
		return fmt.Errorf("cef: %d of %d agent cookies were not set", r.failed, len(snapshot))
	}
	return nil
}

// recordSet counts index's first result only: a refused set is reported both by the caller and by its callback's release.
func (r *agentCookieRequest) recordSet(index int, success bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || index < 0 || index >= len(r.results) || r.results[index] != 0 {
		return
	}
	r.results[index] = -1
	if success {
		r.results[index] = 1
	}
	r.pending--
	if !success {
		r.failed++
	}
	if r.pending == 0 {
		r.finishLocked()
	}
}

// setAgentCookie is setSecureCookie's URL and field encoding on the agent page's manager.
func setAgentCookie(handle Handle, id uint64, index int, c SecureCookie) C.int {
	host, domain := strings.TrimPrefix(c.Domain, "."), ""
	if strings.HasPrefix(c.Domain, ".") {
		domain = c.Domain
	}
	scheme, path := "http://", c.Path
	if c.Secure {
		scheme = "https://"
	}
	if path == "" {
		path = "/"
	}
	url, name, value := utf16Units(scheme+host+path), utf16Units(c.Name), utf16Units(c.Value)
	dom, p := utf16Units(domain), utf16Units(c.Path)
	hasExpires := C.int(0)
	if !c.Expires.IsZero() {
		hasExpires = 1
	}
	rc := C.shim_agent_cookie_set(C.int(handle), C.uint64_t(id), C.int(index), u16ptr(url), C.int(len(url)),
		u16ptr(name), C.int(len(name)), u16ptr(value), C.int(len(value)), u16ptr(dom), C.int(len(dom)),
		u16ptr(p), C.int(len(p)), boolInt(c.Secure), boolInt(c.HTTPOnly), C.longlong(toBaseTime(c.Creation)),
		hasExpires, C.longlong(toBaseTime(c.Expires)), C.int(c.SameSite), C.int(c.Priority))
	runtime.KeepAlive(url)
	runtime.KeepAlive(name)
	runtime.KeepAlive(value)
	runtime.KeepAlive(dom)
	runtime.KeepAlive(p)
	return rc
}

//export goCefAgentCookie
func goCefAgentCookie(request C.ulonglong, count C.int, total C.int, name *C.ushort, nameLen C.int, value *C.ushort, valueLen C.int,
	domain *C.ushort, domainLen C.int, path *C.ushort, pathLen C.int, secure C.int, httpOnly C.int,
	creation C.longlong, hasExpires C.int, expires C.longlong, sameSite C.int, priority C.int) {
	r := findAgentCookieRequest(uint64(request))
	if r == nil {
		return
	}
	c := SecureCookie{Name: decodeUTF16(name, nameLen), Value: decodeUTF16(value, valueLen), Domain: decodeUTF16(domain, domainLen),
		Path: decodeUTF16(path, pathLen), Secure: secure != 0, HTTPOnly: httpOnly != 0, SameSite: int(sameSite), Priority: int(priority),
		Creation: fromBaseTime(int64(creation))}
	if hasExpires != 0 {
		c.Expires = fromBaseTime(int64(expires))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || len(r.cookies) >= SecureCookieCap || int(count) != len(r.cookies) || int(total) <= int(count) ||
		(count > 0 && r.total != int(total)) {
		r.invalid = true
		return
	}
	r.total = int(total)
	r.cookies = append(r.cookies, c)
}

//export goCefAgentCookiesVisited
func goCefAgentCookiesVisited(request C.ulonglong, count C.int, total C.int, capped C.int, incomplete C.int) {
	r := findAgentCookieRequest(uint64(request))
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if int(count) != len(r.cookies) || (count > 0 && int(total) != r.total) {
		r.invalid = true
	}
	r.capped, r.incomplete = capped != 0, incomplete != 0
	r.finishLocked()
}

//export goCefAgentCookieSet
func goCefAgentCookieSet(request C.ulonglong, index C.int, success C.int) {
	if r := findAgentCookieRequest(uint64(request)); r != nil {
		r.recordSet(int(index), success != 0)
	}
}
