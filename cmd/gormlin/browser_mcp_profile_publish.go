package main

// browser_mcp_profile_publish.go covers sealed profile publication.

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// publish hands the whole save to a background publisher and waits for it only
// until ctx's deadline, so no filesystem or key-store call runs on the
// retirement path. The publisher seals cookies into a fresh stage beside the
// jar, under the jar's own key, and renames the sealed file over the jar's
// only when, under c.mu, export has not left and the absolute deadline has not
// passed. It holds the gate and the profile lock until it ends (free).
func (c *browserMCPProfileClaim) publish(ctx context.Context, cookies []cef.SecureCookie) {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		c.settle("unbounded", len(cookies))
		c.free()
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.stageAndPublish(deadline, cookies)
	}()
	select {
	case <-done:
		return
	case <-ctx.Done():
	}
	c.mu.Lock()
	c.abandoned = true
	admitted := c.admitted
	c.mu.Unlock()
	outcome := "deadline"
	if admitted {
		outcome = "deadline_rename_admitted"
	}
	c.log.Info("browser MCP profile save left running", "module", "browser", "receipt", true, "profile", c.name, "outcome", outcome)
}

// stageAndPublish is publish's background half; a good last save ends the run in order.
func (c *browserMCPProfileClaim) stageAndPublish(deadline time.Time, cookies []cef.SecureCookie) {
	defer c.free()
	outcome := c.write(deadline, cookies, false)
	c.mu.Lock()
	late, untold := c.abandoned, c.unclean
	c.mu.Unlock()
	// The mark stays while the agent has not heard of the run before.
	if outcome == "ok" && !untold {
		c.unmark()
	}
	c.settle(outcome, len(cookies))
	if late {
		c.log.Info("browser MCP profile save settled after its deadline", "module", "browser", "receipt", true,
			"profile", c.name, "outcome", outcome, "effect_on_failure", "previous_sealed_jar_kept")
	}
}

// stageAndRename replaces the jar with cookies; a zero deadline is a running save's, which only the last save's leaving stops.
func (c *browserMCPProfileClaim) stageAndRename(deadline time.Time, cookies []cef.SecureCookie) string {
	now := c.now()
	stage, err := os.MkdirTemp(c.root, browserMCPStagePrefix)
	if err != nil {
		return "stage_failed"
	}
	defer os.RemoveAll(stage)
	if c.keyFile {
		if err := copyBrowserMCPSealedKey(c.root, stage); err != nil {
			return "stage_failed"
		}
	}
	jar, err := c.open(stage)
	if err == nil {
		err = jar.Save(cookies, now)
	}
	if err != nil {
		return "save_failed"
	}
	c.mu.Lock()
	if c.abandoned || c.closed || (!deadline.IsZero() && !time.Now().Before(deadline)) {
		c.mu.Unlock()
		return "deadline"
	}
	c.admitted = !deadline.IsZero()
	c.mu.Unlock()
	c.log.Info("browser MCP profile save admitted", "module", "browser", "receipt", true, "profile", c.name)
	dir := filepath.Join(c.root, browserMCPSealedDir)
	if err := os.Rename(filepath.Join(stage, browserMCPSealedDir, browserMCPSealedData), filepath.Join(dir, browserMCPSealedData)); err != nil {
		return "publish_failed"
	}
	if err := syncBrowserMCPDir(dir); err != nil {
		return "publish_failed"
	}
	return "ok"
}

// copyBrowserMCPSealedKey gives stage the jar's key file, a reference to the key in the OS secret store, so the staged file opens under the jar's key.
func copyBrowserMCPSealedKey(root, stage string) error {
	src, err := os.Open(filepath.Join(root, browserMCPSealedDir, browserMCPSealedKey))
	if err != nil {
		return err
	}
	defer src.Close()
	key, err := io.ReadAll(io.LimitReader(src, browserMCPSealedKeyMax+1))
	if err != nil {
		return err
	}
	if len(key) > browserMCPSealedKeyMax {
		return errors.New("the key file exceeds its bound")
	}
	dir := filepath.Join(stage, browserMCPSealedDir)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, browserMCPSealedKey), key, 0o600)
}
