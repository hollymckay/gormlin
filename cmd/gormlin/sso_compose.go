package main

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/browser/securesignout"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/sso"
)

// composeSSO builds the identity authority over the secure_browsing section of
// settings.json and always installs it as the secure browser's reach gate,
// before the browser starts. The gate reads a validated in-memory snapshot; saves publish immediately
// and a hand edit is read when the settings files watch sees either file
// change on disk, for the window lifetime. While
// SSO is not configured it answers (true, "sso_not_configured").
func (w *windowStartup) composeSSO(d windowDeps, browser *browserWiring) *sso.Authority {
	vault := openSSOVault(d.cfg.DataRoot)
	store := sso.NewStore(d.homes.Settings, w.log)
	stopFollowing := followSettingsFiles(store.Refresh)
	store.FollowFiles(settingsFilesCheckedAt)
	// An edit landing before the follower was registered is read here.
	store.Refresh()
	w.workers.Add(1)
	go func() { defer w.workers.Done(); <-w.ctx.Done(); stopFollowing() }()
	authority := sso.New(sso.Config{Store: store, Vault: vault,
		Lifetime: w.ctx, Log: w.log, Open: func(ctx context.Context, url string) error {
			if browser.adapter == nil {
				return errors.New("the browser engine is not available")
			}
			_, err := browser.createTabWith(ctx, url, false, tabCreateOptions{secure: true, cause: "sso_sign_in"})
			return err
		}})
	browser.secureReach = ssoReach{authority}
	// Every session end (sign-out, provider change, expiry, a refused refresh or restore) retires the secure tabs
	// and cookies it opened. The sink is in place before Start, so a refused restore at startup clears the jar.
	browser.secure.signOut = securesignout.New(secureSignOutBrowser{b: browser, dataRoot: d.cfg.DataRoot}, w.log)
	authority.SetSessionEndingHook(browser.secureSessionEnding)
	authority.SetSessionEndSink(browser.secureSessionEnded)
	log := w.log.With(seam.LogKeyModule, string(seam.ModuleSSO))
	policy, err := authority.Policy()
	switch {
	case err != nil:
		log.Warn("sso: reach gate wired; secure_browsing settings are invalid, so secure tabs reach nothing until they are fixed", "effect", "secure_tabs_reach_nothing",
			"receipt", true, "cause", sso.CauseConfigInvalid, "error", err.Error(),
			diag.PersonCan, "Fix the secure browsing settings in gormlin.json. Secure tabs cannot reach any site until then.")
	case policy.Configured():
		log.Info("sso: reach gate wired", "receipt", true, "issuer", policy.Issuer())
	default:
		log.Info("sso: reach gate wired; SSO is not configured, so secure tabs are unrestricted", "receipt", true,
			"cause", sso.CauseNotConfigured)
	}
	authority.Start()
	return authority
}

// ssoReach is the secure tab's reach gate over the identity authority.
type ssoReach struct{ authority *sso.Authority }

func (r ssoReach) AllowSecureNavigation(origin string) (bool, string) {
	d := r.authority.Decide(origin)
	return d.Allowed, d.Cause
}
