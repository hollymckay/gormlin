package main

// browser_mcp_profile.go covers profile selection.

// browser_mcp_profile.go -- a browser MCP connection's persistent profile. The
// trusted composition binds the connection to one named profile; nothing the
// client sends selects or changes it. The profile's persistent cookies live in
// a sealed jar (browsersecure_jar.go#openSealedJar) under a gormlin-only root,
// are restored into the session's own page before its first call is admitted,
// and are saved while that page runs and before it is abandoned
// (browser_mcp_profile_keep.go). A connection with no binding
// opens no jar and keeps everything in memory.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/sealedfile"
)

const (
	// browserMCPProfileRestoreTimeout bounds loading the jar into a new page; a restore that misses it fails the session rather than running it without its state.
	browserMCPProfileRestoreTimeout = 2 * time.Second
	// browserMCPProfileExportTimeout bounds the disconnect export; it stays under browserMCPSettleTimeout, which runBrowserMCP gives the session's whole retirement.
	browserMCPProfileExportTimeout = 2 * time.Second
)

// The sealed jar's files under a root, as internal/sealedfile/sealedfile.go#locate lays them out for name "cookies"; update these together with that layout.
const (
	browserMCPSealedDir  = "secure"
	browserMCPSealedKey  = "cookies.key"
	browserMCPSealedData = "cookies.sealed"
	// browserMCPSealedKeyMax bounds the key file read; the key file holds one protected-key reference string.
	browserMCPSealedKeyMax = 4096
	// browserMCPStagePrefix names a save's staging root under the profile root; claim removes any one a crash or a fenced save left.
	browserMCPStagePrefix = "stage-"
	// browserMCPLockDir lies beside the profiles' roots and holds their locks; its dot keeps it from being a profile name, and it is never removed.
	browserMCPLockDir = ".locks"
)

// browserMCPProfileName is the profile name form; it is a path component, so no separator, dot or case alias reaches the filesystem.
var browserMCPProfileName = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// headlessCookieBridge is one created page's own request-context cookies; *cef.AgentCreationTicket implements it.
type headlessCookieBridge interface {
	ImportCookies(ctx context.Context, cookies []cef.SecureCookie) error
	ExportCookies(ctx context.Context) ([]cef.SecureCookie, error)
}

// browserMCPStore is a claimed profile's download store; Close's channel closes when no save runs.
type browserMCPStore interface{ Close() <-chan struct{} }

// browserMCPBook holds what a session's tabs downloaded until the agent is told.
type browserMCPBook interface {
	// sink admits tab's downloads and names the folder for them, "" for none; a nil claim is unbound.
	sink(tab string, claim *browserMCPProfileClaim) (cef.AgentDownloadSink, string)
	// unset admits none of tab's downloads and tells that its setup failed.
	unset(tab string) cef.AgentDownloadSink
	// notices is what is still to tell a reply on tab; open names the tabs that get their own replies.
	notices(tab string, open map[string]bool) []string
}

// newBrowserMCPBook and openBrowserMCPStore are nil where the store is not built.
var newBrowserMCPBook func() browserMCPBook

// openBrowserMCPStore is nil where the store is not built.
var openBrowserMCPStore func(root string, log *slog.Logger) (browserMCPStore, error)

// browserMCPStoreWait is how long a session's end waits for a running save.
var browserMCPStoreWait = 2 * time.Second

// browserMCPProfileBinding is the caller-to-profile mapping the trusted
// composition resolved for this connection. root is <profiles root>/<name>.
type browserMCPProfileBinding struct {
	name string
	root string
	// check refuses a claim before anything is written under root; nil refuses nothing.
	check func() error
	// sealed opens any sealed file of the profile by name under the caller's key; nil means the secret store holds the key in a file beside it.
	sealed func(root, name string) (*sealedfile.File, error)
	// open is the sealed jar's opener; nil is openSealedJar.
	open func(root string) (secureJarStore, error)
	// openPasskeys is the sealed passkey record's opener; nil is openBrowserMCPPasskeys.
	openPasskeys func(root string) (browserMCPPasskeyStore, error)
	// userVerification is the trusted profile policy: true lets the profile's authenticator report the user verified. Only the composition sets it; false is deny.
	userVerification bool
	// pageScripts keeps evaluate on a bound page; only the test fixture sets it, to seed and read its fake cookies.
	pageScripts bool
	// now is the clock of the restore, the saves and the age limit; nil is time.Now.
	now func() time.Time
	// tick starts one saving turn of the running browser; nil ticks every browserMCPProfileSaveEvery.
	tick <-chan time.Time
}

// newBrowserMCPProfileBinding binds name under profilesRoot, an absolute directory that only gormlin reads.
func newBrowserMCPProfileBinding(profilesRoot, name string) (*browserMCPProfileBinding, error) {
	if !browserMCPProfileName.MatchString(name) {
		return nil, fmt.Errorf("browser MCP: profile name %q must match %s", name, browserMCPProfileName)
	}
	if !filepath.IsAbs(profilesRoot) {
		return nil, errors.New("browser MCP: the profiles root must be an absolute path")
	}
	return &browserMCPProfileBinding{name: name, root: filepath.Join(filepath.Clean(profilesRoot), name)}, nil
}

// outside refuses a profile root inside the run's transient data root, which
// boot may remove once the run retires. The data root is compared with its
// symlinks resolved, and the profile root must be free of them, so no alias
// reaches the transient root.
func (b *browserMCPProfileBinding) outside(dataRoot string) error {
	refused := fmt.Errorf("browser MCP: profile %q's root must be outside the run's transient data root", b.name)
	if b.unaliased() != nil {
		return refused
	}
	data, err := resolveExisting(dataRoot)
	if err != nil {
		return refused
	}
	rel, err := filepath.Rel(data, b.root)
	if err != nil || rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return refused
	}
	return nil
}

// unaliased refuses a profile root whose existing part resolves elsewhere, so the path checked is the path locked and opened.
func (b *browserMCPProfileBinding) unaliased() error {
	resolved, err := resolveExisting(b.root)
	if err != nil || resolved != b.root {
		return errors.New("the profile root is a symlink alias")
	}
	return nil
}

// resolveExisting is path, absolute and clean, with its deepest existing ancestor's symlinks resolved; a dangling link fails.
func resolveExisting(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rest := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(dir); err == nil {
			resolved, err := filepath.EvalSymlinks(dir)
			if err != nil {
				return "", err
			}
			return filepath.Join(resolved, rest), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if filepath.Dir(dir) == dir {
			return "", errors.New("no ancestor exists")
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}
