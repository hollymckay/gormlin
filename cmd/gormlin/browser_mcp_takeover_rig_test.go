//go:build unix

package main

// browser_mcp_takeover_rig_test.go covers takeover session fixtures.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// takeoverMCPHandover is one call of the fixture handover seam: the test answers reply and closes back for the trusted hand-back.
type takeoverMCPHandover struct {
	park  *takeoverPark
	conn  *browserMCPConn
	reply chan error
	back  chan struct{}
}

// takeoverMCPRig shares one takeover listener across stdio sessions and controls handover and park expiry.
// While ready is set the handover succeeds at once, so a call that reaches it proceeds to mint.
type takeoverMCPRig struct {
	t         *testing.T
	l         *takeoverListener
	clock     *takeoverTestClock
	handovers chan *takeoverMCPHandover
	deadlines chan chan time.Time
	ready     atomic.Bool
}

func newTakeoverMCPRig(t *testing.T) *takeoverMCPRig {
	// Stdio needs admission state but no socket or credential file.
	clock := &takeoverTestClock{now: time.Unix(1_800_000_000, 0)}
	l := &takeoverListener{expectedHost: "fixture.test", expectedOrigin: "http://fixture.test",
		credentialSum: sha256.Sum256([]byte(takeoverTestCredential)), now: clock.read,
		parks: map[takeoverTarget]*takeoverPark{}, tickets: map[[sha256.Size]byte]*takeoverTicket{}}
	return &takeoverMCPRig{t: t, l: l, clock: clock, handovers: make(chan *takeoverMCPHandover, 32), deadlines: make(chan chan time.Time, 32)}
}

func (r *takeoverMCPRig) port() browserMCPTakeoverPort {
	return browserMCPTakeoverPort{
		listener: r.l,
		handover: func(ctx context.Context, p *takeoverPark) (<-chan struct{}, error) {
			h := &takeoverMCPHandover{park: p, conn: browserMCPConnFrom(ctx), reply: make(chan error, 1), back: make(chan struct{})}
			r.handovers <- h
			if r.ready.Load() {
				return h.back, nil
			}
			select {
			case err := <-h.reply:
				if err != nil {
					return nil, err
				}
				return h.back, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		after: func(d time.Duration) (<-chan time.Time, func()) {
			if d <= 0 || d > 60*time.Second {
				r.t.Errorf("park deadline %s, want at most 60 s", d)
			}
			c := make(chan time.Time, 1)
			r.deadlines <- c
			return c, func() {}
		},
	}
}

func (r *takeoverMCPRig) handover(t *testing.T) *takeoverMCPHandover {
	t.Helper()
	select {
	case h := <-r.handovers:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("no handover was requested within 5 s")
		return nil
	}
}

// expire fires the deadline of the newest park.
func (r *takeoverMCPRig) expire(t *testing.T) {
	t.Helper()
	var latest chan time.Time
	for {
		select {
		case c := <-r.deadlines:
			latest = c
			continue
		default:
		}
		break
	}
	if latest == nil {
		t.Fatal("no park deadline is armed")
	}
	latest <- time.Time{}
}

func (r *takeoverMCPRig) noHandover(t *testing.T, why string) {
	t.Helper()
	if n := len(r.handovers); n != 0 {
		t.Fatalf("%s: %d handovers were requested, want none", why, n)
	}
}

// ticketState is the listener's refusal for ticket on a probe target: ticket_target_mismatch while its park is live,
// park_not_current or ticket_unknown after it ended. It runs before any charge, so it consumes nothing.
func (r *takeoverMCPRig) ticketState(ticket string) string {
	_, err := r.l.admit(takeoverAdmission{host: r.l.expectedHost, origins: []string{r.l.expectedOrigin},
		target: takeoverTarget{session: "probe", tab: "probe"}, ticket: ticket})
	var refusal *takeoverRefusal
	if errors.As(err, &refusal) {
		return refusal.cause
	}
	return fmt.Sprint(err)
}

// takeoverTicketDead is a ticket whose park ended (park_not_current) or that a mint swept or an admission consumed (ticket_unknown).
func takeoverTicketDead(state string) bool {
	return state == takeoverParkNotCurrent || state == takeoverTicketUnknown
}

func (r *takeoverMCPRig) admission(target takeoverTarget, ticket string) takeoverAdmission {
	return takeoverAdmission{host: r.l.expectedHost, origins: []string{r.l.expectedOrigin}, target: target,
		ticket: ticket, credential: []byte(takeoverTestCredential)}
}

func waitParkEnded(t *testing.T, p *takeoverPark) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the listener park did not end within 5 s")
	}
}

// takeoverMCPSession is one stdio connection's server over a fixture family whose active tab is fixed and whose target check can deny.
// The park binds to a real session's one tab, which lose retires.
type takeoverMCPSession struct {
	page   fakeHeadlessCreation
	server *browserMCPServer
	gate   *browserMCPGate
	target takeoverTarget
	deny   atomic.Bool
	real   *browserMCPSession
	lose   func()
}

func (r *takeoverMCPRig) session(id, tab string) *takeoverMCPSession {
	s := &takeoverMCPSession{gate: &browserMCPGate{}, target: takeoverTarget{session: id, tab: tab}}
	base := &browsertools.Family{
		DOM:           fakeHeadlessPage{c: &s.page},
		Document:      fakeHeadlessPage{c: &s.page}.document,
		AdmitMutation: func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil },
		ListTabs: func() browsertools.TabList {
			return browsertools.TabList{ActiveTabID: tab, Tabs: []browsertools.TabInfo{{ID: tab, Active: true}}}
		},
		GuardTarget: func(context.Context, string, string) error {
			if s.deny.Load() {
				return errors.New("fixture: the target check denied the call")
			}
			return nil
		},
	}
	family := s.gate.family(base)
	n, pool := newFakeHeadlessPool(r.t)
	client := newFakeMCPClient(r.t, pool)
	opened := client.openTab(r.t)
	s.real, s.lose = client.session, func() { n.creation(1).retire() }
	s.real.mu.Lock()
	s.real.id, s.real.tabs[opened].label = seam.OpaqueID(id), tab
	s.real.mu.Unlock()
	s.server = &browserMCPServer{session: id, takeover: &browserMCPTakeover{port: r.port()}}
	s.server.mountBrowser(func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		return family.Dispatch(context.WithValue(ctx, takeoverSessionKey{}, s.real), call)
	})
	return s
}
