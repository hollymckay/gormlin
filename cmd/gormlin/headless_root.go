package main

// headless_root.go -- the private data root of one `--no-window --browser-mcp`
// process, `<state>/headless/<pid>-<random>`, and the sweep of roots whose
// owning process is gone.
//
//   * The process takes no single-instance claim, because an MCP client may start one
//     such process per connected location and a refused one has no browser.
//   * Boot writes the shared `<state>` only to create `<state>/headless`, sweep
//     it, and allocate this process's root; every later write goes below it.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	headlessRootsDir = "headless"
	// headlessRootSweepLimit bounds the dead roots one start removes, oldest first.
	headlessRootSweepLimit = 8
	// headlessRootSuffixBytes is the crypto/rand suffix length; the name carries it as lowercase hex.
	headlessRootSuffixBytes = 8
	// headlessRootCreateAttempts bounds the retries after a name collision with a leftover of an earlier process of this pid.
	headlessRootCreateAttempts = 4
)

// headlessRoot is one process's private root. entered records that the
// browser-MCP run started; confirmed records that it reported CEF shutdown and
// session retirement, and only then, or when the run never started, is the
// root removed.
type headlessRoot struct {
	path      string
	entered   atomic.Bool
	confirmed atomic.Bool
	once      sync.Once
}

// openHeadlessRoot sweeps `<state>/headless`, then creates this process's root
// with owner-only access (mode 0700, or a protected owner-only DACL on Windows).
// Any failure here fails boot, because a run without its own root would write the shared one.
func openHeadlessRoot(state string, log *slog.Logger) (*headlessRoot, error) {
	parent := filepath.Join(state, headlessRootsDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("headless root: create %s: %w", parent, err)
	}
	if info, err := os.Lstat(parent); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("headless root: %s is not a directory (%v)", parent, err)
	}
	if err := restrictHeadlessDir(parent); err != nil { // MkdirAll leaves an existing directory's access and applies the umask
		return nil, fmt.Errorf("headless root: restrict %s: %w", parent, err)
	}
	sweepHeadlessRoots(parent, log)
	for range headlessRootCreateAttempts {
		suffix := make([]byte, headlessRootSuffixBytes)
		if _, err := rand.Read(suffix); err != nil {
			return nil, fmt.Errorf("headless root: random suffix: %w", err)
		}
		path := filepath.Join(parent, strconv.Itoa(os.Getpid())+"-"+hex.EncodeToString(suffix))
		err := os.Mkdir(path, 0o700)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("headless root: create %s: %w", path, err)
		}
		if err := restrictHeadlessDir(path); err != nil {
			return nil, errors.Join(fmt.Errorf("headless root: restrict %s: %w", path, err), os.Remove(path))
		}
		log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "headless-root", "status", "allocated",
			"state_root", state, "data_root", path, "single_instance", "not_claimed")
		return &headlessRoot{path: path}, nil
	}
	return nil, fmt.Errorf("headless root: %d names under %s already existed", headlessRootCreateAttempts, parent)
}

// headlessACE is one entry of a root's DACL as the Windows readback reports it.
type headlessACE struct {
	allow bool
	sid   string
}

// privateDACL accepts a root only when owner owns it and its DACL is present,
// protected from inheritance and grants access to owner alone, because another
// owner keeps implicit WRITE_DAC and an inherited or extra entry lets another
// account read the browser profile.
func privateDACL(dirOwner string, present, protected bool, aces []headlessACE, owner string) error {
	switch {
	case dirOwner != owner:
		return fmt.Errorf("owned by %s, not %s: its owner can rewrite the DACL", dirOwner, owner)
	case !present:
		return errors.New("no DACL: every account has access")
	case !protected:
		return errors.New("DACL inherits its parent's entries")
	case len(aces) == 0:
		return errors.New("DACL has no entry for the owner")
	}
	for _, ace := range aces {
		if !ace.allow || ace.sid != owner {
			return fmt.Errorf("DACL entry (allow=%v, sid=%s) is not the owner's allow entry", ace.allow, ace.sid)
		}
	}
	return nil
}

// headlessRootPID reads the pid from an allocator name `<pid>-<16 lowercase hex>`; any other name is not a root.
func headlessRootPID(name string) (int, bool) {
	digits, suffix, ok := strings.Cut(name, "-")
	if !ok || len(suffix) != 2*headlessRootSuffixBytes || strings.Trim(suffix, "0123456789abcdef") != "" ||
		digits == "" || digits[0] == '0' || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	pid, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return 0, false
	}
	return int(pid), true
}

// sweepHeadlessRoots removes up to headlessRootSweepLimit roots whose pid the OS
// reports absent, oldest modification first. It reads entries with lstat, so a
// symlink, a file or a malformed name is never a root; a pid that is live or
// whose state is unknown keeps its root. A removal error is logged and skipped.
func sweepHeadlessRoots(parent string, log *slog.Logger) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		log.Warn("headless root sweep failed", "module", "cli", "receipt", true, "stage", "headless-root-sweep",
			"effect", "dead_roots_are_kept_until_a_later_start", "error_type", fmt.Sprintf("%T", err), "error", err.Error())
		return
	}
	type candidate struct {
		path     string
		pid      int
		modified time.Time
	}
	var candidates []candidate
	for _, entry := range entries {
		pid, ok := headlessRootPID(entry.Name())
		if !ok {
			continue
		}
		path := filepath.Join(parent, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsDir() {
			continue
		}
		candidates = append(candidates, candidate{path: path, pid: pid, modified: info.ModTime()})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modified.Equal(candidates[j].modified) {
			return candidates[i].modified.Before(candidates[j].modified)
		}
		return candidates[i].path < candidates[j].path
	})
	removed, attempted := 0, 0
	for _, c := range candidates {
		if attempted == headlessRootSweepLimit {
			break
		}
		if !headlessPIDGone(c.pid) {
			continue
		}
		attempted++
		if err := os.RemoveAll(c.path); err != nil {
			log.Warn("headless root sweep removal failed", "module", "cli", "receipt", true, "stage", "headless-root-sweep",
				"path", c.path, "effect", "dead_root_kept_until_a_later_start", "error_type", fmt.Sprintf("%T", err), "error", err.Error())
			continue
		}
		removed++
	}
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "headless-root-sweep",
		"roots", len(candidates), "removed", removed, "limit", headlessRootSweepLimit)
}

// awaitConfirmation marks the run started and returns the call that confirms its shutdown.
func (r *headlessRoot) awaitConfirmation() func() {
	r.entered.Store(true)
	return func() { r.confirmed.Store(true) }
}

// releaser removes the root once, after boot's writers have closed; nil gives a no-op.
// A started run without confirmation keeps the root for the sweep of a later start.
func (r *headlessRoot) releaser(log *slog.Logger) func() {
	if r == nil {
		return func() {}
	}
	return func() {
		r.once.Do(func() {
			stopCPUProfile() // the CPU profile holds a file under the root open for its whole capture
			if r.entered.Load() && !r.confirmed.Load() {
				log.Warn("headless root kept", "module", "cli", "receipt", true, "stage", "headless-root", "data_root", r.path,
					"cause", "browser_shutdown_or_session_retirement_unconfirmed", "effect", "removed_by_a_later_start_after_this_process_exits")
				return
			}
			if err := os.RemoveAll(r.path); err != nil {
				log.Warn("headless root removal failed", "module", "cli", "receipt", true, "stage", "headless-root", "data_root", r.path,
					"effect", "removed_by_a_later_start_after_this_process_exits", "error_type", fmt.Sprintf("%T", err), "error", err.Error())
				return
			}
			log.Info("shutdown receipt", "module", "cli", "receipt", true, "stage", "headless-root", "status", "removed", "data_root", r.path)
		})
	}
}
