package main

// browser_mcp_profile_keep.go covers sign-in retention.

// browser_mcp_profile_keep.go -- what keeps a bound profile's sign-ins from the
// restore to the last save: the saves of a running browser, the marker that
// tells a lost cookie list from a sign-out, the age limit, the mark of a run
// without an orderly end, and what the agent is told.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

const (
	// browserMCPProfileSaveEvery is how much of a running browser's cookie changes a kill can lose.
	browserMCPProfileSaveEvery = 30 * time.Second
	// browserMCPProfileMaxAge ends a saved cookie this long after the site last renewed it.
	browserMCPProfileMaxAge = 30 * 24 * time.Hour
	// browserMCPOpenMark stands in the profile root from the first page to a good last save.
	browserMCPOpenMark = "open"

	// The marker is one host-only cookie at a name no site can reach; an export without it is a lost list, not a sign-out.
	browserMCPMarkerName   = "gormlin-profile"
	browserMCPMarkerDomain = "gormlin.invalid"

	browserMCPTextSaveFailed = "Saving this browser's sign-ins failed: sign-ins made since the last save may be lost. Tell the user."
	browserMCPTextListLost   = "This browser lost its cookies while running: sign-ins made since the last save may be lost, and it saves no more. " +
		"Tell the user, then end this browser and start it again."
	browserMCPTextUnclean = "The browser did not end in order last time. Earlier sign-ins are kept; changes of about its last 30 seconds may be missing. " +
		"Nothing needs to be done unless a site asks for a sign-in."
)

// errBrowserMCPSignInsKept ends a refusal over a store that cannot be opened or read.
var errBrowserMCPSignInsKept = errors.New("the saved sign-ins were left unchanged, and the user must decide what to do")

type browserMCPCookieKey struct{ name, domain, path string }

// browserMCPCookieSeen is one cookie as the site last renewed it, and the date the store ends it.
type browserMCPCookieSeen struct {
	value    string
	end, cut time.Time
}

func browserMCPCookieKeyOf(c cef.SecureCookie) browserMCPCookieKey {
	return browserMCPCookieKey{c.Name, c.Domain, c.Path}
}

// browserMCPCookieDigest names a cookie set whatever its order.
func browserMCPCookieDigest(cookies []cef.SecureCookie) [sha256.Size]byte {
	sorted := slices.Clone(cookies)
	slices.SortFunc(sorted, func(a, b cef.SecureCookie) int {
		return strings.Compare(a.Domain+"\x00"+a.Path+"\x00"+a.Name, b.Domain+"\x00"+b.Path+"\x00"+b.Name)
	})
	raw, _ := json.Marshal(sorted) // strings, numbers and dates of this era always encode
	return sha256.Sum256(raw)
}

// browserMCPRestoreOrder puts cookies without Secure first, because the engine refuses one that would follow its Secure namesake.
func browserMCPRestoreOrder(cookies []cef.SecureCookie) {
	slices.SortStableFunc(cookies, func(a, b cef.SecureCookie) int {
		switch {
		case a.Secure == b.Secure:
			return 0
		case b.Secure:
			return -1
		}
		return 1
	})
}

// mark sets this claim's marker in the page; it goes alone, so a full store stays within the import's bound.
func (c *browserMCPProfileClaim) mark(ctx context.Context, bridge headlessCookieBridge) error {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	c.marker = hex.EncodeToString(raw)
	return bridge.ImportCookies(ctx, []cef.SecureCookie{{Name: browserMCPMarkerName, Value: c.marker,
		Domain: browserMCPMarkerDomain, Path: "/", Secure: true, HTTPOnly: true, Creation: c.now()}})
}

// remember takes the restored cookies as last renewed, each ending at its stored date or the age limit from now.
func (c *browserMCPProfileClaim) remember(cookies []cef.SecureCookie) {
	c.seen = make(map[browserMCPCookieKey]browserMCPCookieSeen, len(cookies))
	limit := c.now().Add(browserMCPProfileMaxAge).Truncate(time.Microsecond)
	for _, k := range cookies {
		end := k.Expires.Truncate(time.Microsecond)
		c.seen[browserMCPCookieKeyOf(k)] = browserMCPCookieSeen{value: k.Value, end: end, cut: slices.MinFunc([]time.Time{end, limit}, time.Time.Compare)}
	}
	c.last = browserMCPCookieDigest(cookies)
}

// aged is an export as the store may hold it: without the marker and the
// session cookies, each cookie ending no later than its age limit. marked is
// false when the export lacks this claim's marker, and then nothing is learned.
func (c *browserMCPProfileClaim) aged(cookies []cef.SecureCookie) (keep []cef.SecureCookie, marked bool) {
	now := c.now()
	seen := make(map[browserMCPCookieKey]browserMCPCookieSeen, len(cookies))
	for _, k := range cookies {
		if k.Domain == browserMCPMarkerDomain {
			marked = marked || (k.Name == browserMCPMarkerName && k.Value == c.marker)
			continue
		}
		if k.Expires.IsZero() {
			continue
		}
		// The engine's dates hold microseconds, so a finer date would read back as a renewal.
		end := k.Expires.Truncate(time.Microsecond)
		key := browserMCPCookieKeyOf(k)
		s, ok := c.seen[key]
		if !ok || s.value != k.Value || !s.end.Equal(end) {
			s = browserMCPCookieSeen{value: k.Value, end: end, cut: now.Add(browserMCPProfileMaxAge).Truncate(time.Microsecond)}
			if end.Before(s.cut) {
				s.cut = end
			}
		}
		seen[key] = s
		if s.cut.After(now) {
			k.Expires = s.cut
			keep = append(keep, k)
		}
	}
	if marked {
		c.seen = seen
	}
	return keep, marked
}

// write stages and publishes an export; onlyChanged skips a set the store already holds. The gate is held.
func (c *browserMCPProfileClaim) write(deadline time.Time, cookies []cef.SecureCookie, onlyChanged bool) string {
	keep, marked := c.aged(cookies)
	if !marked {
		return "lost"
	}
	digest := browserMCPCookieDigest(keep)
	if onlyChanged && digest == c.last {
		return "unchanged"
	}
	outcome := c.stageAndRename(deadline, keep)
	if outcome == "ok" {
		c.last = digest
	}
	return outcome
}

// settle records one save's outcome for the agent; a run of failures is told once.
func (c *browserMCPProfileClaim) settle(outcome string, count int) {
	c.mu.Lock()
	switch outcome {
	case "ok", "unchanged":
		c.failing = false
	case "lost":
		c.lost, c.lostUntold = true, true
	default:
		c.failedUntold = c.failedUntold || !c.failing
		c.failing = true
	}
	c.mu.Unlock()
	if outcome != "unchanged" {
		c.log.Info("browser MCP profile saved", "module", "browser", "receipt", true, "profile", c.name,
			"count", count, "outcome", outcome, "effect_on_failure", "previous_sealed_jar_kept")
	}
}

// free ends a save: it opens the gate and releases a lock whose close waited for it.
func (c *browserMCPProfileClaim) free() {
	c.mu.Lock()
	c.renaming = false
	release := c.closeWanted && !c.closed && !c.passkeyWriting && !c.totpWriting
	c.closed = c.closed || release
	c.mu.Unlock()
	<-c.gate
	if release {
		_ = c.holder.Close()
	}
}

// start runs the running browser's saves until the last save or the close.
func (c *browserMCPProfileClaim) start(bridge headlessCookieBridge) {
	c.mu.Lock()
	c.given = true
	c.mu.Unlock()
	go func() {
		tick := c.tick
		if tick == nil {
			ticker := time.NewTicker(browserMCPProfileSaveEvery)
			defer ticker.Stop()
			tick = ticker.C
		}
		for {
			select {
			case <-c.stop:
				return
			case <-tick:
				c.turn(bridge)
			}
		}
	}()
}

func (c *browserMCPProfileClaim) stopSaving() { c.stopOnce.Do(func() { close(c.stop) }) }

// turn is one save of the running browser; it holds the profile lock until it ends.
func (c *browserMCPProfileClaim) turn(bridge headlessCookieBridge) {
	select {
	case c.gate <- struct{}{}:
	case <-c.stop:
		return
	}
	c.mu.Lock()
	if !c.restored || c.lost || c.final || c.closed || c.closeWanted {
		c.mu.Unlock()
		<-c.gate
		return
	}
	c.renaming = true
	c.mu.Unlock()
	defer c.free()
	ctx, cancel := context.WithTimeout(context.Background(), browserMCPProfileExportTimeout)
	defer cancel()
	cookies, err := bridge.ExportCookies(ctx)
	outcome := "export_failed"
	if err == nil && ctx.Err() != nil {
		outcome = "deadline"
	} else if err == nil {
		outcome = c.write(time.Time{}, cookies, true)
	}
	c.settle(outcome, len(cookies))
}
