package main

// browser_mcp_tabs.go covers tab lifetime.

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

const tabIdle = 15 * time.Minute

type takeoverSessionKey struct{}

// The session lock covers admission, idle expiry and closing, including unpublished slots.
type browserMCPTab struct {
	label   string
	sib     *headlessSibling
	gate    browserMCPGate
	family  *browsertools.Family
	life    context.Context
	cancel  context.CancelFunc
	timer   *time.Timer
	expires time.Time
	running int
	closing bool
}

func tabRefusal(text string) (tools.ToolResult, error) {
	return tools.ToolResult{Content: text, IsError: true}, nil
}

func (s *browserMCPSession) openTab(ctx context.Context) (tools.ToolResult, error) {
	limit := time.Now().Add(15 * time.Second)
	ctx, cancel := context.WithDeadline(ctx, limit)
	defer cancel()
	openError := func(err error) (tools.ToolResult, error) {
		if !time.Now().Before(limit) {
			return tabRefusal("the tab did not open in 15 seconds; call new_tab again")
		}
		if err == nil {
			return tabRefusal("tab opening ended before delivery; call new_tab")
		}
		return tools.ToolResult{}, err
	}
	lease, err := s.retained(ctx, limit)
	if err == errPreviousPageClosing {
		return tabRefusal(err.Error())
	}
	if err != nil {
		return openError(err)
	}
	if _, err := s.workers.waitLease(ctx, lease); err != nil {
		return openError(err)
	}
	s.mu.Lock()
	s.sweepLocked()
	if len(s.tabs) >= 4 {
		s.mu.Unlock()
		return tabRefusal("all 4 tabs of this browser are open or closing; close one you opened with close_tab, or retry later")
	}
	sib, err := s.workers.openSibling(ctx, lease, nil, headlessBlankPage)
	if err != nil {
		s.mu.Unlock()
		return openError(err)
	}
	id := rand.Text()
	tab := &browserMCPTab{sib: sib}
	tab.life, tab.cancel = context.WithCancel(lease.tabLife)
	tab.gate.textRoot = s.textRoot
	s.tabs[id] = tab
	s.next++
	label := fmt.Sprintf("tab-%d", s.next)
	tab.label = label
	s.mu.Unlock()

	page, err := s.workers.waitSibling(ctx, sib)
	if err == nil {
		// Offered before the agent has the tab_id, so before the page can load anything.
		err = s.offerDownloads(ctx, id, lease.profile, sib.creation)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	deadline, _ := ctx.Deadline()
	if err != nil || ctx.Err() != nil || !time.Now().Before(deadline) || tab.life.Err() != nil || tab.closing {
		s.closeLocked(tab)
		return openError(err)
	}
	tab.family = tab.gate.family(s.workers.pageFamily(lease, page))
	tab.family.ListTabs = func() browsertools.TabList {
		return browsertools.TabList{ActiveTabID: label, Tabs: []browsertools.TabInfo{{ID: label, Active: true}}}
	}
	s.armLocked(tab)
	s.log.Info("headless tab opened", "module", "browser", "tab", label)
	return tools.ToolResult{Content: `{"tab_id":"` + id + `"}`}, nil
}

// A crashed sibling retains its slot until explicitly closed or idle, unlike a lost lease.
func (s *browserMCPSession) sweepLocked() {
	for id, tab := range s.tabs {
		select {
		case <-tab.life.Done():
			s.closeLocked(tab)
		default:
			if tab.running == 0 && !tab.expires.IsZero() && !time.Now().Before(tab.expires) {
				s.closeLocked(tab)
			}
		}
		if tab.closing {
			select {
			case <-tab.sib.released:
				delete(s.tabs, id)
			default:
			}
		}
	}
}

func (s *browserMCPSession) armLocked(tab *browserMCPTab) {
	tab.expires = time.Now().Add(tabIdle)
	tab.timer = time.AfterFunc(tabIdle, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.sweepLocked()
	})
}

func (s *browserMCPSession) closeLocked(tab *browserMCPTab) {
	if !tab.closing {
		tab.closing = true
		if tab.timer != nil {
			tab.timer.Stop()
		}
		tab.cancel()
		s.workers.closeSibling(tab.sib)
	}
}

func (s *browserMCPSession) useTab(ctx context.Context, id, action string, call tools.ToolCall) (tools.ToolResult, error) {
	s.mu.Lock()
	s.sweepLocked()
	tab := s.tabs[id]
	if tab == nil || tab.closing || tab.family == nil {
		s.mu.Unlock()
		return tabRefusal("no open tab has this tab_id: it was closed or the browser restarted; call new_tab")
	}
	if notice, ok := ctx.Value(tabPopupKey{}).(*tabPopup); ok {
		notice.source, _ = tab.sib.page.host.(interface{ takePopups() uint64 })
	}
	if action == "close_tab" {
		if err := tab.gate.admit(); err != nil {
			s.mu.Unlock()
			return tools.ToolResult{}, err
		}
		s.closeLocked(tab)
		s.mu.Unlock()
		wait, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		select {
		case <-tab.sib.released:
			return tools.ToolResult{Content: "closed"}, nil
		case <-wait.Done():
			return tools.ToolResult{Content: "closing"}, nil
		}
	}
	tab.running++
	tab.timer.Stop()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		tab.running--
		if tab.running == 0 && !tab.closing {
			s.armLocked(tab)
		}
	}()
	page, err := s.workers.waitSibling(ctx, tab.sib)
	if err != nil || page.alive() != nil {
		return tabRefusal("this tab is no longer usable; call close_tab then new_tab")
	}
	live, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(tab.life, cancel)()
	guarded := cef.WithAdditionalInputGuard(live, func() error {
		if err := tab.life.Err(); err != nil {
			return err
		}
		return tab.sib.lease.live(live)
	})
	if action == "request_takeover" {
		guarded = context.WithValue(guarded, takeoverSessionKey{}, s)
	}
	// The family knows no fill_totp: it runs here, and only under a profile's view.
	if view, ok := ctx.Value(browserMCPTOTPViewKey{}).(*browserMCPTOTPView); ok && action == browserMCPFillTOTP {
		return view.fill(guarded, tab, call)
	}
	return tab.family.Dispatch(guarded, call)
}

func (tab *browserMCPTab) lost() bool {
	select {
	case <-tab.life.Done():
	case <-tab.sib.lease.done:
	case <-tab.sib.creation.Retired():
	case <-tab.sib.page.retired:
	default:
		return tab.sib.page.alive() != nil
	}
	return true
}

// Subscribe before checking liveness so a renderer loss cannot slip between check and wait.
func (tab *browserMCPTab) rendererChange() <-chan struct{} {
	surface, ok := tab.sib.page.host.(*headlessSurface)
	if !ok {
		return nil
	}
	surface.mu.Lock()
	defer surface.mu.Unlock()
	return surface.changed
}
