package main

// browser_mcp_profile_cookies.go covers profile cookie transfer.

import (
	"context"
	"fmt"
)

// restore loads the jar into the session's page before its first call. A
// failure leaves restored false, so no later export replaces the saved state.
func (c *browserMCPProfileClaim) restore(ctx context.Context, bridge headlessCookieBridge) error {
	cookies, err := c.jar.Load(c.now())
	unread := err != nil
	if err == nil {
		browserMCPRestoreOrder(cookies)
		err = bridge.ImportCookies(ctx, cookies)
	}
	if err == nil {
		err = c.mark(ctx, bridge)
	}
	if err == nil {
		c.remember(cookies)
		err = c.markOpen()
	}
	c.mu.Lock()
	c.restored = err == nil
	c.mu.Unlock()
	c.log.Info("browser MCP profile restored", "module", "browser", "receipt", true, "profile", c.name,
		"count", len(cookies), "outcome", browserMCPProfileOutcome(err))
	if unread {
		return fmt.Errorf("profile %q's saved cookies were not restored; %w", c.name, errBrowserMCPSignInsKept)
	}
	if err != nil {
		return fmt.Errorf("profile %q's saved cookies were not restored", c.name)
	}
	return nil
}

// export is the last save, once, only after a successful restore and only
// from a complete export; any failure keeps the previous sealed jar. It waits
// for a running save within ctx, so the newer cookies are the ones kept.
func (c *browserMCPProfileClaim) export(ctx context.Context, bridge headlessCookieBridge) {
	c.mu.Lock()
	run := c.restored && !c.final
	c.final = true
	c.mu.Unlock()
	if !run {
		return
	}
	c.stopSaving()
	select {
	case c.gate <- struct{}{}:
	default:
		c.log.Info("browser MCP profile last save waiting for a running save", "module", "browser", "receipt", true, "profile", c.name)
		select {
		case c.gate <- struct{}{}:
		case <-ctx.Done():
			c.mu.Lock()
			c.abandoned = true
			c.mu.Unlock()
			c.settle("deadline", 0)
			return
		}
	}
	c.mu.Lock()
	if c.lost {
		c.mu.Unlock()
		<-c.gate
		return
	}
	c.renaming = true
	c.mu.Unlock()
	cookies, err := bridge.ExportCookies(ctx)
	if err == nil && ctx.Err() == nil {
		c.publish(ctx, cookies)
		return
	}
	outcome := "export_failed"
	if err == nil {
		outcome = "deadline" // a result that arrived at the deadline is stale
	}
	c.settle(outcome, len(cookies))
	c.free()
}
