package main

// browser_mcp_profile_keep_forget.go covers profile removal.

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/singleinstance"
)

// markOpen makes the run's mark durable before the first page is given out; one left by an earlier run stays.
func (c *browserMCPProfileClaim) markOpen() error {
	f, err := os.OpenFile(filepath.Join(c.root, browserMCPOpenMark), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	c.madeMark = true
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return syncBrowserMCPDir(c.root)
}

// unmark removes the run's mark; a removal that fails only tells the next run of a kill that did not happen.
func (c *browserMCPProfileClaim) unmark() {
	if os.Remove(filepath.Join(c.root, browserMCPOpenMark)) != nil {
		c.log.Warn("browser MCP profile run mark not removed", "module", "browser", "receipt", true, "profile", c.name)
		return
	}
	_ = syncBrowserMCPDir(c.root)
}

// syncBrowserMCPDir makes a rename or a removal in dir durable; Windows gives no handle to sync one.
func syncBrowserMCPDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// browserMCPForgetUID is the account that must own a profile it forgets; only a test replaces it.
var browserMCPForgetUID = os.Getuid

// browserMCPForgetAll is the site that means the whole store.
const browserMCPForgetAll = "all"

// browserMCPSiteName is a host name as a cookie's domain holds it.
var browserMCPSiteName = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

var (
	errBrowserMCPForgetStore   = errors.New("nothing was forgotten: the profile store is missing or is not private to this account")
	errBrowserMCPForgetHeld    = errors.New("nothing was forgotten: a browser is using this profile; end that browser first, then forget again")
	errBrowserMCPForgetUnread  = errors.New("nothing was forgotten: the saved sign-ins cannot be read and were left unchanged; forgetting all removes them")
	errBrowserMCPForgetPartial = errors.New("forgetting did not finish; run it again")
)

// browserMCPStayed is the shortest site above a forgotten one whose kept cookies still go to it, and how many such cookies stay.
type browserMCPStayed struct {
	site  string
	count int
}

// forget removes site's cookies, or the whole store, and every copy from a profile no browser holds; the count is of a site's cookies.
func (b *browserMCPProfileBinding) forget(site string, stayed *browserMCPStayed, log *slog.Logger) (int, error) {
	if b.unaliased() != nil || (b.check != nil && b.check() != nil) {
		return 0, errBrowserMCPForgetStore
	}
	// The lock is what keeps a running browser's next save from bringing a cookie back.
	holder, err := singleinstance.AcquireLock(b.root, filepath.Join(filepath.Dir(b.root), browserMCPLockDir), log)
	defer func() { _ = holder.Close() }()
	if err != nil {
		return 0, errBrowserMCPForgetStore
	}
	if !holder.Primary() {
		return 0, errBrowserMCPForgetHeld
	}
	if holder.PrepareRoot(b.root) != nil {
		return 0, errBrowserMCPForgetStore
	}
	claim := &browserMCPProfileClaim{name: b.name, root: b.root, open: b.open, keyFile: b.sealed == nil, now: time.Now, log: log}
	if claim.open == nil {
		claim.open = openSealedJar
	}
	var keep []cef.SecureCookie
	removed := 0
	if site != browserMCPForgetAll {
		jar, err := claim.open(b.root)
		if err != nil {
			return 0, errBrowserMCPForgetUnread
		}
		// The zero time loads ended cookies too, whose values are still in the file.
		cookies, err := jar.Load(time.Time{})
		if err != nil {
			return 0, errBrowserMCPForgetUnread
		}
		for _, k := range cookies {
			domain, d := strings.ToLower(k.Domain), strings.ToLower(strings.TrimPrefix(k.Domain, "."))
			if d == site || strings.HasSuffix(d, "."+site) {
				removed++
				continue
			}
			keep = append(keep, k)
			// Only a domain with a leading dot is sent to the hosts under it, and the shortest one's order covers the longer ones.
			if d != domain && strings.HasSuffix("."+site, domain) && k.Expires.After(time.Now()) {
				stayed.count++
				if stayed.site == "" || len(d) < len(stayed.site) {
					stayed.site = d
				}
			}
		}
	}
	if err := b.removeCopies(site == browserMCPForgetAll, log); err != nil {
		return 0, errBrowserMCPForgetPartial
	}
	if removed > 0 && claim.stageAndRename(time.Time{}, keep) != "ok" {
		return 0, errBrowserMCPForgetPartial
	}
	return removed, nil
}

// removeCopies removes every staged or temporary copy, and for all the store and the mark, then syncs both folders.
func (b *browserMCPProfileBinding) removeCopies(all bool, log *slog.Logger) error {
	dir := filepath.Join(b.root, browserMCPSealedDir)
	var paths []string
	for _, in := range []struct{ dir, prefix string }{{b.root, browserMCPStagePrefix}, {dir, browserMCPSealedData + ".tmp-"}} {
		entries, err := os.ReadDir(in.dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), in.prefix) {
				paths = append(paths, filepath.Join(in.dir, e.Name()))
			}
		}
	}
	if all {
		paths = append(paths, filepath.Join(dir, browserMCPSealedData), filepath.Join(b.root, browserMCPOpenMark))
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
		log.Info("browser MCP profile forget removed a file", "module", "browser", "receipt", true, "profile", b.name)
	}
	// Synced even when nothing was removed, so an earlier killed order's removals are durable before success.
	if err := syncBrowserMCPDir(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncBrowserMCPDir(b.root)
}

// forgetOrder runs the user's order and says what went, never a cookie's name or value.
func (b *browserMCPProfileBinding) forgetOrder(site string, stdout, stderr io.Writer) int {
	var stayed browserMCPStayed
	removed, err := b.forget(site, &stayed, slog.New(slog.DiscardHandler))
	if err != nil {
		fmt.Fprintf(stderr, "gormlin: %v\n", err)
		return exitFailure
	}
	if site == browserMCPForgetAll {
		fmt.Fprintln(stdout, "The saved cookie store is removed.")
	} else {
		none := ""
		if removed == 0 && stayed.count == 0 {
			none = "; none is left in the store"
		}
		fmt.Fprintf(stdout, "%d saved cookie(s) removed for %s%s.\n", removed, site, none)
	}
	if stayed.count > 0 {
		fmt.Fprintf(stdout, "%s may still be signed in: %d saved cookie(s) of %s also work there and were kept. To remove them, forget %s; that can also sign you out of its other sites.\n",
			site, stayed.count, stayed.site, stayed.site)
	}
	fmt.Fprintln(stdout, "Saved passkeys and one-time-code secrets stay. Forgetting here does not end the session at the site.")
	return exitOK
}

// notices is what the agent has not yet been told; good is a reply that succeeded.
func (c *browserMCPProfileClaim) notices(good bool) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	if c.lostUntold {
		out, c.lostUntold = append(out, browserMCPTextListLost), false
	}
	if c.failedUntold {
		out, c.failedUntold = append(out, browserMCPTextSaveFailed), false
	}
	if good && c.unclean && c.restored {
		out, c.unclean = append(out, browserMCPTextUnclean), false
	}
	return out
}

// notices is the current page's profile's; an unbound session has none.
func (s *browserMCPSession) notices(good bool) []string {
	s.mu.Lock()
	lease := s.lease
	s.mu.Unlock()
	if lease == nil || lease.profile == nil {
		return nil
	}
	return lease.profile.notices(good)
}
