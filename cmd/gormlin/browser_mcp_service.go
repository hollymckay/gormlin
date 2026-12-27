//go:build linux

package main

// browser_mcp_service.go covers profile service startup.

// browser_mcp_service.go -- a named profile served by an account of its own:
// the systemd unit names it, its sealed files open with the unit's credential,
// and only a peer of another account reaches it over the unit's socket.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/net/publicsuffix"

	"github.com/jeffpierce/gormlin/internal/sealedfile"
	"github.com/jeffpierce/gormlin/internal/securejar"
)

const (
	browserMCPStateEnv       = "STATE_DIRECTORY"
	browserMCPCredentialsEnv = "CREDENTIALS_DIRECTORY"
	browserMCPKeyName        = "gormlin-browser-key"
	browserMCPKeyLen         = 32
	// browserMCPProfileEntries bounds one profile folder's check.
	browserMCPProfileEntries = 256
)

func init() { browserMCPServiceProfile = browserMCPServiceBinding }

// browserMCPServiceBinding binds name under $STATE_DIRECTORY/profiles. A missing
// or unsafe directory or key refuses the claim, never falls back to memory.
func browserMCPServiceBinding(name string, textRoot *os.Root) (*browserMCPProfileBinding, error) {
	if err := browserMCPTextRootApart(textRoot); err != nil {
		return nil, err
	}
	state := os.Getenv(browserMCPStateEnv)
	// Without a state directory the binding still exists, so every call is refused rather than served from memory.
	base := state
	if !filepath.IsAbs(state) {
		base = "/nonexistent"
	}
	b, err := newBrowserMCPProfileBinding(filepath.Join(base, "profiles"), name)
	if err != nil {
		return nil, err
	}
	// Read once, before any claim, so a late save and a new claim share it without a race.
	key, keyErr := readBrowserMCPKey(os.Getenv(browserMCPCredentialsEnv))
	b.check = func() error {
		if keyErr != nil || !filepath.IsAbs(state) {
			return errors.New("no key or no state directory")
		}
		return checkBrowserMCPProfileDisk(state, b.root, uint32(os.Getuid()))
	}
	b.sealed = func(root, name string) (*sealedfile.File, error) { return sealedfile.OpenKey(root, name, key) }
	b.open = func(root string) (secureJarStore, error) {
		file, err := b.sealed(root, "cookies")
		if err != nil {
			return nil, err
		}
		return sealedJar{jar: securejar.With(file)}, nil
	}
	b.openPasskeys = func(root string) (browserMCPPasskeyStore, error) {
		file, err := b.sealed(root, browserMCPPasskeyName)
		if err != nil {
			return nil, err
		}
		return sealedPasskeys{file: file}, nil
	}
	return b, nil
}

// browserMCPForget is the user's order from a command line; it starts no engine and serves no socket.
func browserMCPForget(args []string, stdout, stderr io.Writer) int {
	values := map[string]string{}
	for _, arg := range args {
		key, value, _ := strings.Cut(arg, "=")
		values[key] = value
	}
	site := strings.ToLower(values["--browser-mcp-forget"])
	var b *browserMCPProfileBinding
	err := errors.New("usage")
	// The order is judged before the binding, which reads the key.
	if len(args) == 2 && browserMCPSiteName.MatchString(site) {
		if suffix, icann := publicsuffix.PublicSuffix(site); suffix == site && (icann || strings.Contains(suffix, ".")) && net.ParseIP(site) == nil {
			fmt.Fprintf(stderr, "gormlin: nothing was forgotten: %s is an ending that many sites share; name one site\n", site)
			return exitUsage
		}
		b, err = browserMCPServiceBinding(values["--browser-mcp-profile"], nil)
	}
	if err != nil {
		fmt.Fprintln(stderr, "gormlin: usage: gormlin --browser-mcp-profile=<name> --browser-mcp-forget=<host name, or all>")
		return exitUsage
	}
	// The serving check also wants the key, which removing the whole store does not need.
	state := os.Getenv(browserMCPStateEnv)
	b.check = func() error {
		if _, err := os.Lstat(b.root); err != nil {
			return err
		}
		return checkBrowserMCPProfileDisk(state, b.root, uint32(browserMCPForgetUID()))
	}
	return b.forgetOrder(site, stdout, stderr)
}

// readBrowserMCPKey reads the unit's credential, exactly 32 bytes; no error carries its bytes or its path.
func readBrowserMCPKey(dir string) ([]byte, error) {
	bad := errors.New("the profile key is unavailable")
	if !filepath.IsAbs(dir) {
		return nil, bad
	}
	// O_NONBLOCK keeps a FIFO in the key's place from holding the open.
	f, err := os.OpenFile(filepath.Join(dir, browserMCPKeyName), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, bad
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, bad
	}
	key, err := io.ReadAll(io.LimitReader(f, browserMCPKeyLen+1))
	if err != nil || len(key) != browserMCPKeyLen {
		return nil, bad
	}
	return key, nil
}

// checkBrowserMCPProfileDisk refuses another owner, a wider mode or a symlink on
// the state directory, the profile's chain and its files, then makes the
// profiles folder. It writes nothing when it refuses.
func checkBrowserMCPProfileDisk(state, root string, uid uint32) error {
	bad := errors.New("the profile store is not private to this account")
	private := func(path string, info fs.FileInfo) error {
		st, ok := info.Sys().(*syscall.Stat_t)
		limit := fs.FileMode(0o600)
		if info.IsDir() {
			limit = 0o700
		} else if !info.Mode().IsRegular() {
			return bad
		}
		if !ok || st.Uid != uid || info.Mode().Perm()&^limit != 0 {
			return bad
		}
		return nil
	}
	profiles := filepath.Dir(root)
	for _, dir := range []string{state, profiles, filepath.Join(profiles, browserMCPLockDir), root, filepath.Join(root, "secure")} {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) && dir != state {
			continue
		}
		if err != nil || !info.IsDir() || private(dir, info) != nil {
			return bad
		}
		if dir == state || dir == profiles {
			continue
		}
		f, err := os.Open(dir)
		if err != nil {
			return bad
		}
		entries, err := f.ReadDir(browserMCPProfileEntries + 1)
		f.Close()
		if (err != nil && !errors.Is(err, io.EOF)) || len(entries) > browserMCPProfileEntries {
			return bad
		}
		for _, e := range entries {
			// The download store checks its own folder, so an unsafe one costs the downloads alone.
			if dir == root && e.Name() == "downloads" {
				continue
			}
			info, err := e.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue // another holder's temporary file, renamed or removed meanwhile
			}
			if err != nil || private(filepath.Join(dir, e.Name()), info) != nil {
				return bad
			}
		}
	}
	if err := os.Mkdir(profiles, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return bad
	}
	return nil
}

// browserMCPTextRootApart refuses a text root that holds, or lies in, the state or
// credentials folder. It names the opened folder, so a later rename or link cannot move it.
func browserMCPTextRootApart(root *os.Root) error {
	if root == nil {
		return nil
	}
	refused := errors.New("--browser-mcp-text-root must be apart from the profile's state and credentials folders")
	f, err := root.Open(".")
	if err != nil {
		return refused
	}
	defer f.Close()
	text, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
	if err != nil {
		return refused
	}
	for _, env := range []string{browserMCPStateEnv, browserMCPCredentialsEnv} {
		dir := os.Getenv(env)
		if dir == "" {
			continue // the claim refuses without it
		}
		resolved, err := resolveExisting(dir)
		if err != nil {
			return refused
		}
		for _, pair := range [][2]string{{text, resolved}, {resolved, text}} {
			if rel, err := filepath.Rel(pair[0], pair[1]); err != nil || filepath.IsLocal(rel) {
				return refused
			}
		}
	}
	return nil
}
