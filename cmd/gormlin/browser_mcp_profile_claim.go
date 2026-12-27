package main

// browser_mcp_profile_claim.go covers exclusive profile ownership.

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/sealedfile"
	"github.com/jeffpierce/gormlin/internal/singleinstance"
)

// browserMCPProfileClaim is one session's exclusive hold on its bound profile:
// the root's ownership lock, so no second connection in any process reads or
// writes the jar while this one may, and the opened jar.
type browserMCPProfileClaim struct {
	name   string
	root   string
	open   func(root string) (secureJarStore, error)
	holder *singleinstance.Holder
	jar    secureJarStore
	log    *slog.Logger
	// store is nil when downloads are off; the lock is held until its Close channel closes.
	store browserMCPStore
	// passkeys is the profile's sealed passkey record, opened with the jar; userVerification is the binding's policy.
	passkeys         browserMCPPasskeyStore
	userVerification bool
	// keyFile is set when a stage needs the jar's key file; a caller's key has none.
	keyFile bool
	// now and tick are the binding's clock and saving turns.
	now  func() time.Time
	tick <-chan time.Time
	// gate admits one save at a time; its holder alone reads and writes seen and last.
	gate chan struct{}
	seen map[browserMCPCookieKey]browserMCPCookieSeen
	last [sha256.Size]byte
	// marker is this restore's marker value, set before the page is published.
	marker   string
	stop     chan struct{} // closed once no further saving turn may start
	stopOnce sync.Once
	madeMark bool // this claim made the run's mark; set by the restore

	mu sync.Mutex
	// passkeysRestored is set once the page holds the record's passkeys, so a save may replace the record.
	passkeysRestored bool
	// passkeyPending is the newest admitted passkey snapshot the writer has not taken; a newer save replaces it.
	passkeyPending *browserMCPPasskeySave
	// sealed is the binding's keyed opener; nil gives the claim no TOTP store.
	sealed func(root, name string) (*sealedfile.File, error)
	// totpMu orders the TOTP store's open, add and lookup, because one connection's tabs call in parallel; it guards totpStore.
	totpMu    sync.Mutex
	totpStore *browserMCPTOTPStore
	// totpWriting (under mu) is set while the TOTP store writes; close defers the lock's release to it.
	totpWriting bool
	// passkeyWriting is set while the claim's one passkey writer runs; close defers the lock's release to it.
	passkeyWriting bool
	restored       bool // the page holds the jar's state, so an export may replace it
	closed         bool
	// final is set by the last save, and given once the page is published.
	final, given bool
	// abandoned is set when export leaves at its deadline; a save that finds it set renames nothing.
	abandoned bool
	// renaming is set while a save runs; close defers the lock's release to it, so no next holder reads the jar under it.
	renaming bool
	// admitted is set once the last save's rename may run.
	admitted    bool
	closeWanted bool
	// lost ends this claim's saves; the Untold flags and unclean are notices still owed to the agent.
	lost, failing, lostUntold, failedUntold, unclean bool
}

// claim takes the profile's ownership lock and opens its jar. A profile
// another connection holds is refused, never waited for. Its logs carry a
// fixed cause, never the underlying error, which can name the store's path.
func (b *browserMCPProfileBinding) claim(log *slog.Logger) (*browserMCPProfileClaim, error) {
	refuse := func(cause string, holder *singleinstance.Holder, err error) (*browserMCPProfileClaim, error) {
		_ = holder.Close()
		log.Warn("browser MCP profile not claimed", "module", "browser", "receipt", true, "profile", b.name,
			"effect", "the session's browser calls are refused", "cause", cause)
		return nil, err
	}
	unavailable := fmt.Errorf("headless browser: profile %q's sealed store is unavailable; %w", b.name, errBrowserMCPSignInsKept)
	if b.unaliased() != nil {
		return refuse("root_aliased", nil, unavailable)
	}
	if b.check != nil && b.check() != nil {
		return refuse("profile_unsafe_or_no_key", nil, unavailable)
	}
	holder, err := singleinstance.AcquireLock(b.root, filepath.Join(filepath.Dir(b.root), browserMCPLockDir), log)
	if err != nil {
		return refuse("lock_unavailable", holder, unavailable)
	}
	if !holder.Primary() {
		return refuse("held_by_another_connection", holder,
			fmt.Errorf("headless browser: profile %q is in use by another browser MCP connection; retry after it disconnects; "+
				"a browser which just ended can hold it for up to one minute, or longer while it still saves a download", b.name))
	}
	open := b.open
	if open == nil {
		open = openSealedJar
	}
	jar, err := open(b.root)
	if err != nil {
		return refuse("sealed_store_unavailable", holder, unavailable)
	}
	openPasskeys := b.openPasskeys
	if openPasskeys == nil {
		openPasskeys = openBrowserMCPPasskeys
	}
	passkeys, err := openPasskeys(b.root)
	if err != nil {
		return refuse("sealed_passkeys_unavailable", holder, unavailable)
	}
	// A root the open has just made was not there to lock, so its own lock is taken now.
	if err := holder.PrepareRoot(b.root); err != nil {
		return refuse("lock_unavailable", holder, unavailable)
	}
	// A stage left by a crash or a fenced save is never published; removing it under the lock keeps the root bounded.
	// The root is read literally, never as a pattern, so a metacharacter in it cannot reach another root's stage.
	if entries, err := os.ReadDir(b.root); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), browserMCPStagePrefix) {
				_ = os.RemoveAll(filepath.Join(b.root, e.Name()))
			}
		}
	}
	var store browserMCPStore
	if openBrowserMCPStore != nil {
		// A store that cannot be opened switches downloads off and leaves the sign-ins.
		if opened, err := openBrowserMCPStore(b.root, log); err == nil {
			store = opened
		}
	}
	now := b.now
	if now == nil {
		now = time.Now
	}
	_, markErr := os.Lstat(filepath.Join(b.root, browserMCPOpenMark))
	return &browserMCPProfileClaim{store: store, name: b.name, root: b.root, open: open, holder: holder, jar: jar, log: log,
		passkeys: passkeys, userVerification: b.userVerification, keyFile: b.sealed == nil, sealed: b.sealed,
		now: now, tick: b.tick, gate: make(chan struct{}, 1), stop: make(chan struct{}), unclean: markErr == nil}, nil
}
