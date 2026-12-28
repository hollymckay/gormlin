# Admin: Secure browsing

**Admin > Secure browsing** controls secure tabs in the built-in browser (see [Browser](browser.md)). Secure tabs keep no history, and nothing on disk except sealed cookies when single sign-on is configured. A single sign-on (SSO) sign-in decides which sites they may open.

Gormlin supports one OpenID Connect sign-in. Microsoft Entra ID is the usual provider.

## Sign-in

The top card shows where you stand:

- Not configured: `SSO is not configured. Secure tabs open any site until an issuer and client ID are saved.`
- Settings invalid: `The saved settings are invalid, so secure tabs reach nothing until they are fixed.`
- Signed out: `Signed out. Secure tabs reach only the sign-in pages.`
- While restoring a sign-in after a restart: `Restoring the last sign-in...`
- While signing in: `Waiting for the sign-in in the secure tab...`

When you are signed in it also shows **Name**, **Username**, **Roles** (`None assigned` if there are none), **Token expires** and **Reachable sites** (`Only the sign-in pages` when your roles list no sites).

Buttons:

- **Sign in** (or **Sign in again** when signed in) opens the provider's sign-in in a secure tab. Finish it there. It is disabled until an issuer and client ID are saved, the saved settings are valid, and your edits are saved. While a sign-in is waiting, **Cancel sign-in** is offered. A sign-in has no time limit.
- **Sign out** clears the sign-in and removes the sealed copy (`Signed out. The sealed sign-in was removed.`).

Changing the issuer or client ID signs you out.

## Identity provider

- **Issuer**: the provider's issuer address exactly as its discovery document states it. For Microsoft Entra ID it looks like `https://login.microsoftonline.com/<tenant-id>/v2.0`. It must be an `https` address (plain `http` is accepted only for `127.0.0.1` or `localhost`).
- **Client ID**: the application's client ID.

Under **Register this in the identity provider** Gormlin shows what to enter at the provider, each with a **Copy** button: **Platform**, **Redirect URI**, **Manifest key (Entra: http loopback URIs go in the manifest)** and **Scopes requested**. Gormlin listens on a fresh local port for each sign-in, and the provider ignores the port of a loopback redirect, so you register the address once without a port.

## Reach

**Reach** says which sites each role may open in a secure tab.

- **Role**: an app role's **Value** from the identity provider, for example `Claims.Reader`.
- **Origins, one per line**: each is `https://host` or `https://host:port`, with no path.
- **Add role** and **Remove role** edit the list.

A signed-in person reaches the origins of every role they hold. The provider's own sign-in pages are always reachable. While SSO is configured and no role lists an origin, signed-in secure tabs reach only the sign-in pages. While SSO is not configured at all, secure tabs are unrestricted.

## Saving

**Save secure browsing settings** applies your issuer, client ID and reach lists. The next secure-tab navigation uses them, with no restart (`Secure browsing settings saved. The next secure-tab navigation uses them.`). **Discard changes** reverts to what is saved.

If the provider's discovery or sign-in fails, the card reports the cause. Refresh tokens are sealed on disk; access and ID tokens live in memory only and are gone when Gormlin stops.
