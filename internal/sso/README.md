# sso: the identity authority

One OpenID Connect sign-in that other parts of Gormlin read. The secure
browser's reach gate reads it first; AI accounts and normal-browsing auto-login
will read the same `*sso.Authority` later.

## Settings (`secure_browsing` in settings.json)

```json
{"sso": {"issuer": "https://login.microsoftonline.com/<tenant-id>/v2.0", "client_id": "<application-id>"},
 "reach": [{"role": "Claims.Reader", "origins": ["https://claims.example.com", "https://portal.example.com:8443"]}]}
```

Admin (Secure browsing) edits it; a hand edit to settings.json or gormlin.json
applies at the next decision. Every read parses it at the boundary
(`ParseSettings`) into a `Policy` that cannot hold an invalid value; an invalid
section is refused with its exact cause and the reach gate fails closed with
`sso_config_invalid`.

- issuer: an absolute https URL, exactly as the provider's discovery document
  states it (compared byte for byte). http only for 127.0.0.1/localhost.
- client_id: 1-256 characters, no spaces. Both empty: SSO is not configured.
- origins: `https://host[:port]`, lower-cased, default port dropped; no path,
  query, fragment, user info, wildcard or IPv6 literal; http only for loopback.
- role: an app role's Value, 1-120 characters, no spaces, listed once.

Scopes are fixed: `openid profile offline_access`.

## Sign-in

1. Discovery: `<issuer>/.well-known/openid-configuration`, cached for an hour.
   The document's `issuer` must equal the configured issuer.
2. A loopback listener on `127.0.0.1:<ephemeral>`; redirect URI
   `http://127.0.0.1:<port>/sso/callback` (register `http://127.0.0.1/sso/callback`;
   Entra ignores the port of a loopback redirect). It accepts one callback,
   checks the Host header (DNS rebinding), answers it with a 303 to
   `/sso/result` so the code leaves the address bar and history, and closes
   after the result page is served. One sign-in may be pending. It
   waits until the callback, a cancel or shutdown; 16 stray requests end it.
3. The authorize URL (code, S256 PKCE, state, nonce, `response_mode=query`)
   opens in a secure tab, so the provider's session cookie lands in the secure
   jar.
4. The code is redeemed with the verifier; the ID token is verified
   (`verifyIDToken`): RS256 only, a key from the provider's JWKS (cached;
   refetched once on an unknown kid), then iss, aud (exactly the client ID),
   azp, exp/nbf with 5 minutes of skew, nonce, sub. No claim is read before
   the signature verifies. Roles come from the `roles` claim.

## Session

Access and ID tokens live in memory only. The refresh token is sealed through
the `Vault` (internal/sealedfile, name `sso-refresh`) with the issuer, client,
sub and the sign-in nonce, so a restart can refresh (`Start`) and check the new
ID token against the same subject. Without a vault the session lasts only while
Gormlin runs; nothing is written in plain text.

Refresh runs before the earlier of the ID and access token expiries (5 minutes,
or half the remaining time). A transient failure (no response, 5xx, 429)
retries every 30 seconds while the session is still valid; any other failure
signs out with the cause and removes the sealed state. Sign-out clears memory
and the sealed state. Changing the issuer or client ID signs out.

## Reach (`Decide`), first match wins

| # | Condition | Answer and cause | Rule |
|---|---|---|---|
| 1 | settings invalid | deny `sso_config_invalid` | config_invalid |
| 2 | SSO not configured | allow `sso_not_configured` (unrestricted) | not_configured |
| 3 | not a valid origin | deny `sso_signed_out`, or `origin_not_in_reach` when signed in | origin_invalid |
| 4 | a live sign-in listener's origin | allow `sign_in_callback` | sign_in_callback |
| 5 | the provider's origin, in every state: issuer, authorization endpoint, and `https://login.microsoftonline.com` for an Entra issuer | allow `idp_origin` | idp_origin |
| 6 | signed out, restoring, or the ID token expired | deny `sso_signed_out` | signed_out |
| 7 | in the union of the origins of the token's roles | allow `in_reach` | in_reach |
| 8 | anything else | deny `origin_not_in_reach` | not_in_reach |

cmd/gormlin always installs the gate (`browserWiring.secureReach`) before the
browser starts. It reads the section on every decision, so configuring,
editing or clearing SSO applies to the next navigation without a restart;
`sso_not_configured` is what the secure tab reports as unrestricted reach.

## Status wire

`gormlin.sso.secure_browsing.v1`, query `{"action":"read"}`, reply `Reply`
(frontend/src/bridge/generated/secureBrowsing.gen.ts; `client.secureBrowsingRead()`).
`reply.session` is the signed-in state any surface can show: `state`
(not_configured, config_invalid, signed_out, restoring, signing_in,
signed_in), `name` and `preferred_username` (display only), `roles`,
`reach_origins` (the union for those roles), `expires_at`, `cause`
and `persist_error`.

## Providers

- Microsoft Entra ID: issuer `https://login.microsoftonline.com/<tenant-id>/v2.0`;
  roles are app roles assigned to the user (the `roles` claim). Groups are not used.
- Keycloak (the local witness IdP): issuer `http://127.0.0.1:8180/realms/<realm>`.
  An http issuer is valid only on 127.0.0.1 or localhost. Keycloak sends no
  `oid` or `tid`; neither is required, and the log subject hashes `sub`. A user
  with no roles gets no `roles` claim: signed in, with nothing in reach.

Known gap: a tenant that federates sign-in to another IdP (ADFS, Okta, Ping)
redirects the main frame to that IdP's host, which is not an IdP origin here,
so the gate blocks it while signed out. There is no setting for extra IdP
origins yet.

## Observability (`--debug=sso`)

Receipts (Info or Warn, always kept): `sso.sign_in.started` (op_id, issuer,
authorization_origin, redirect_port), `sso.sign_in.completed`
(op_id, subject, roles, expires_at, exchange_ms), `sso.sign_in.failed` (op_id,
cause, detail), `sso.refresh.completed` / `sso.refresh.failed` (subject, cause,
retry, restore), `sso.sign_out` (subject, reason), `sso.settings.saved`.
Debug: `sso.reach.decision` (origin, allowed, cause, rule, signed_in,
subject), discovery timing, stray loopback requests.

Never logged: tokens, codes, state, nonce, PKCE verifier, error_description
(it can name the user), name, preferred_username. Identity in logs is
`subject=` the first 12 hex characters of sha256(oid) (of `sub:<sub>` when the
provider sends no oid). Token endpoint failures are named by HTTP status, OAuth
error code and the provider's error number (e.g. `AADSTS70008`).
