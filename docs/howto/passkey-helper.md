# Phone passkeys: the helper and scanner

On Linux, gormlin's headless browser MCP (`gormlin --no-window --browser-mcp`)
can answer a website's passkey request with the user's phone. gormlin contains
only the client side. The phone link runs in two separate host services that are
**not in this repository**: the passkey helper and the Bluetooth scanner.

The hook takes every `publicKey` request of every page, and refuses most of them:

* Without a helper installed, every request is refused.
* With a helper, a request reaches it only when its RP ID is `google.com`. A
  request for any other RP ID is refused before the helper is asked, on every site.
* In every document, the hook reports that conditional mediation and a
  user-verifying platform authenticator are unavailable, and reports no client
  capabilities.

This page describes those services, the socket API between them and gormlin,
and what to implement to provide or use them. caBLE v2 is the protocol behind
"use a phone" passkey sign-in; FIDO calls it hybrid transport.

API 1 is a contract: gormlin depends on it. APIs 2 and 3 are the design of a
working helper that gormlin has been used with; gormlin never sees them, so
another helper may differ there. API 1 has no version field, so a change to a
message must be made on both sides together.

Two parties set the bounds on this page, and each bound is marked with its owner:

* **[gormlin]**: gormlin's client keeps to it or enforces it. Every helper must
  meet it.
* **[helper]**: only the existing helper enforces it. A new client of that helper
  must meet it. A new helper may choose its own.

Every bound in APIs 2 and 3, and every time and name in steps 2 to 6 of the
sign-in below, is **[helper]**.

## The parts

```
website page
   | navigator.credentials.create / get
gormlin page hook        internal/browser/cef/agent_webauthn.{js,go}
   | WebAuthnHelper.Ceremony
gormlin helper client    internal/browser/cef/agent_webauthn_helper*.go
   | API 1: abstract Unix socket, one JSON request and one JSON reply
passkey helper --------------- API 3: QR code ----> display bridge -> user
   |        \---- TLS WebSocket to the phone vendor's relay ----> phone
   | API 2: Unix socket, 28-byte advert packets
Bluetooth scanner
   | system D-Bus
BlueZ (Bluetooth adapter)
```

| Part | Runs as | Job |
| --- | --- | --- |
| Page hook and client (in gormlin) | the account that runs gormlin | Checks the page's origin and RP ID, builds `clientDataJSON`, sends its hash to the helper, returns the answer to the page |
| Passkey helper | its own system account | Makes the QR code, matches the phone's Bluetooth advert, runs the encrypted tunnel and the CTAP2 command, checks the reply |
| Bluetooth scanner | its own system account | The only part that talks to BlueZ; passes caBLE adverts to the helper |
| Display bridge | the account that owns the display | Shows the QR code to the user, wherever they can see it |

They are separate so that the browser never holds the phone link's keys, the
process with network access cannot use Bluetooth, and the process with Bluetooth
access has no network.

## One sign-in, in order

1. The page calls `create` or `get`. The hook checks the document and sends the
   helper one request.
2. The helper validates the request, then listens on the scanner socket. The
   scanner, which retries every 2 seconds, connects, starts discovery and sends
   `armed`. The helper allows 10 seconds for this.
3. The helper makes a fresh key and secret, encodes them as a `FIDO:/` QR code,
   and offers the image to the display bridge.
4. The user scans the code. The phone sends a Bluetooth advert, which the scanner
   forwards. The helper accepts it only if this session's key authenticates it.
5. The helper connects to the relay named by the advert (`cable.ua5v.com` or
   `cable.auth.com`), completes the Noise handshake, and sends the CTAP2 command.
6. The user approves on the phone. The helper checks the reply and sends gormlin
   the answer.
7. The hook confirms that the same document is still open and settles the page's
   promise.

The QR code exists only in memory and must never be logged: anyone who can read
it while it is live can take part in the sign-in.

## API 1: browser client to helper

This is the API gormlin consumes.

### Connection

* Linux abstract Unix socket, type `SOCK_SEQPACKET`. gormlin takes the address and
  the helper's account from its environment; set both or neither:

  | Variable | Default | Meaning |
  | --- | --- | --- |
  | `GORMLIN_PASSKEY_HELPER_SOCKET` | `@gormlin-passkey-helper/hook` | The abstract name; `@` stands for the leading NUL byte |
  | `GORMLIN_PASSKEY_HELPER_USER` | `gormlin-passkey-helper` | The account the listener must run as |

  If only one is set, the socket is not an abstract name, or the account does not
  exist, every ceremony fails with `helper_unresolved`.
* Bind the abstract name with an address length that ends at the name's last
  byte. gormlin connects to the unpadded name **[gormlin]**. A listener bound
  with the full `sockaddr_un` size has a different, NUL-padded name, and gormlin
  reports `helper_unreachable`.
* Use a new connection for each ceremony: one request packet, one reply packet.
* An abstract name has no file permissions, so each side checks the other with
  `SO_PEERCRED`. gormlin confirms that the listener's uid is the helper
  account's **before sending** **[gormlin]**. The helper closes any connection
  whose uid is not its configured browser account, with no reply **[helper]**.
* gormlin connects and sends the request within 5 seconds **[gormlin]**. The
  helper waits that long for it **[helper]**.
* The helper accepts two ways to cancel **[helper]**: closing the connection (no
  reply is sent) or sending any further packet (a `cancelled` reply is sent).
  gormlin never sends a further packet. It only closes, at its deadline or when
  the page closes **[gormlin]**.
* The helper holds 4 connections, closes any further one with no reply, and runs
  one ceremony at a time **[helper]**.

### Request

One UTF-8 JSON object with exactly these six keys. gormlin sends no other shape
and no packet above 96 KiB **[gormlin]**. The helper answers `invalid` to a
larger packet, to a missing, extra or duplicate key, and to a value outside the
last column **[helper]**.

| Key | What gormlin sends | What the existing helper accepts |
| --- | --- | --- |
| `type` | `webauthn.create` or `webauthn.get` | The same |
| `rp_id` | `google.com`, the only one allowed today | The same |
| `origin` | The `https` origin of the page's root document, as the browser reports it. gormlin does not strip or refuse a port | `https://google.com` or an `https` subdomain of it, with no port. A page on a port is answered `invalid` |
| `client_data_hash` | SHA-256 of the exact `clientDataJSON` bytes the page will receive; 32 bytes as unpadded base64url | The same |
| `options` | The page's `publicKey` options in WebAuthn's JSON form, byte fields as unpadded base64url | See the limits below |
| `timeout_ms` | A JSON integer from 1000 to 600000 | The same. A number that is not an integer literal, such as `90000.0`, is `invalid` |

```json
{
  "type": "webauthn.get",
  "rp_id": "google.com",
  "origin": "https://accounts.google.com",
  "client_data_hash": "<43 base64url characters>",
  "options": {"challenge": "<base64url>", "rpId": "google.com", "userVerification": "preferred"},
  "timeout_ms": 90000
}
```

The helper caps a ceremony at 90 seconds, whatever `timeout_ms` says
**[helper]**. gormlin's deadline is the page's timeout, held between 30 and 300
seconds, and 300 seconds when the page names none **[gormlin]**. The earlier of
the two ends the ceremony.

From `options`, the helper uses only these fields and ignores the rest, including
extensions and the challenge, which is already covered by the hash **[helper]**:

* **create:** `rp.id` (if present, must equal `rp_id`), `rp.name`, `user.id`,
  `user.name`, `user.displayName`, `pubKeyCredParams`, `excludeCredentials`, and
  `residentKey`, `requireResidentKey` and `userVerification` from
  `authenticatorSelection`. Supported algorithms are ES256 (-7), EdDSA (-8) and
  RS256 (-257).
* **get:** `rpId` (if present, must equal `rp_id`), `userVerification` and
  `allowCredentials`.

The helper answers `invalid`, with no further detail, to `options` outside these
limits **[helper]**:

* `rp.name`, `user.name` and `user.displayName`: at most 256 characters each.
* `user.id`: 1 to 64 bytes.
* `pubKeyCredParams`: at most 16 entries. If none names an algorithm, the helper
  asks for ES256 and RS256. If some do and none is supported, the request is
  refused.
* `excludeCredentials` and `allowCredentials`: at most 64 entries each, and each
  credential id 1 to 1023 bytes.

### Success reply

One JSON object of at most 160 KiB **[gormlin]**:
`{"outcome":"ok","credential":{...}}`. Byte fields are unpadded base64url.

| Key | create | get |
| --- | --- | --- |
| `credential_id` | yes | yes |
| `authenticator_attachment` | `cross-platform` | `cross-platform` |
| `authenticator_data` | yes | yes |
| `transports` | array of strings | absent |
| `attestation_object` | yes | absent |
| `public_key` | DER SubjectPublicKeyInfo | absent |
| `public_key_algorithm` | integer COSE algorithm | absent |
| `signature` | absent | yes |
| `user_handle` | absent | only when the phone returns one |

The helper has checked the CTAP status, structure, RP ID hash, user-presence flag,
user-verification flag when required, credential ID against `allowCredentials`,
and, for create, the algorithm and public key. It does **not** verify the
signature; that is the website's job.

gormlin checks every success reply itself **[gormlin]**. A reply that breaks one
of these rules is recorded as `helper_reply_malformed`:

* The reply has exactly the keys `outcome` and `credential`. The credential has
  exactly the keys of its column above, with no duplicate.
* Each byte field is a JSON string of canonical unpadded base64url.
* `authenticator_attachment` is a JSON string, in both ceremonies.
* `public_key` is present as a string in create. It may be empty.
* `public_key_algorithm` is a plain integer literal, such as `-7`, with no
  fraction or exponent.
* `transports` is an array of strings.

A reply that passes those and breaks one of these is recorded as
`answer_malformed`, after the user has already approved on the phone:

* Each byte field decodes to at most 16 KiB.
* `credential_id` is 1 to 1023 bytes.
* `transports` has at most 8 entries.
* `attestation_object` is not empty (create).
* `authenticator_data` and `signature` are not empty (get).

A reply near the size bound needs a send buffer large enough for the whole
packet. The existing helper raises `SO_SNDBUF` on each connection to twice the
reply bound before it replies; a new helper should do the same.

### Failure reply

`{"outcome":"<code>","message":"<fixed text>"}`. Branch on `outcome`; the message
is for people. gormlin reads the code only from a reply with exactly these two
keys whose `message` is a string **[gormlin]**. Any other failure reply is
recorded as `helper_reply_malformed`, not as its code.

| Code | Meaning | Client action |
| --- | --- | --- |
| `invalid` | The request broke a rule above | Fix the request; do not retry |
| `not_armed` | The scanner did not start within 10 seconds, or was lost before a match | Check the scanner and Bluetooth, then retry |
| `busy` | Another ceremony or image is live | Retry after it closes |
| `cancelled` | The client cancelled, or the display dropped the QR code | Start again only if the user asks |
| `expired` | The deadline passed | Start again with a new QR code |
| `denied` | The phone returned a CTAP error | Report it |
| `failed` | The display, relay, tunnel or answer check failed | Start again; check the helper's log |

A closed connection with no reply is also a failure. Every retry is a new
ceremony with a new QR code.

### Known limits

* gormlin's `webAuthnReplyFault` does not list `not_armed`, so gormlin records
  that failure as `helper_reply_malformed`. The page sees the same
  `NotAllowedError` either way.
* gormlin discards an answer that arrives after its deadline, or after the page's
  document changed. API 1 has no acknowledgement, so a helper cannot know that
  its `ok` reached the page.

## API 2: scanner to helper

* A `SOCK_SEQPACKET` socket at a fixed path in a directory of its own. The
  helper listens and the scanner connects. The socket exists only while a ceremony
  is waiting for the scanner or using it, so its absence is normal.
* The directory belongs to the helper's user and the scanner's group, mode `2710`. The scanner refuses any other
  ownership or mode, and both sides check `SO_PEERCRED`.

| Direction | Packet | Meaning |
| --- | --- | --- |
| scanner to helper | `armed` | Discovery is running |
| scanner to helper | `not armed` | Discovery was lost; the ceremony ends |
| scanner to helper | 28 bytes | 20 bytes of service data as received, then the receipt time: `CLOCK_MONOTONIC` nanoseconds, unsigned 64-bit big-endian |
| helper to scanner | `match` | An advert matched; used only for counting |
| scanner to helper | `counts` + 16 bytes | Four big-endian uint32 values: device signals, signals with caBLE data, discovery seconds, and whether discovery was lost |

The scanner:

* uses one fixed adapter, `/org/bluez/hci0`;
* sets a discovery filter of LE transport with duplicate data on, then selects
  service data for UUID `0000fff9-0000-1000-8000-00805f9b34fb` in its own code. It
  does not ask BlueZ to filter by service UUID, because an advert can carry service
  data without listing that UUID;
* also counts the older UUID `0000fde2-0000-1000-8000-00805f9b34fb`, but does not
  forward it;
* reads BlueZ `InterfacesAdded` and `PropertiesChanged` signals, and ends the
  session if discovery stops, the adapter powers off or BlueZ restarts;
* never logs addresses, device names or payloads.

The helper ignores an advert stamped before the ceremony began, and one stamped
later than the helper's own clock reads when the packet arrives. Both processes
must therefore share one host clock.

## API 3: helper to display bridge

Any display can be used if it implements this socket. The helper is the client.

* A stream socket at a fixed path. The socket and its directory must belong to the
  bridge account, which the helper checks. The bridge must accept only the helper's
  uid and other approved producers.
* Each message is a 4-byte big-endian length followed by that many bytes of JSON.
  Requests are at most 96 KiB and replies at most 1 KiB. An exchange takes at most
  5 seconds.

1. **Offer:** `{"purpose","lifetime_s","session":true,"png_base64"}`. `purpose` is
   `Sign in at <origin>`, which the display should show so the user can see what
   they are approving. The PNG is at most 64 KiB.
2. **Reply:** `{"code":"ok","id":"<32 lowercase hex>","lifetime_s":n}`, where `n` is
   from 1 to the offered value, or `{"code":"busy","message":"..."}`. Any other
   reply ends the ceremony as `failed`. The ceremony's deadline becomes `n`
   seconds after the reply when that is earlier, so a bridge can shorten a
   ceremony but not extend it.
3. **Lease:** the offer's connection stays open. If the bridge closes it, the
   ceremony is cancelled. If the helper closes it, the bridge must remove the image.
4. **Result:** on a second connection, `{"id","outcome"}`, where `outcome` is
   `delivered`, `refused`, `expired` or `cancelled`. The reply is `{"code":"ok"}`.

The bridge must keep the image out of files, logs and stored state.

## What to implement

### A different client for the existing helper

1. Obtain the origin from the browser itself, never from page script. Refuse
   subframes, opaque origins and anything that is not `https`. Refuse an origin
   with a port too, or let the helper refuse it as gormlin does.
2. Check that the RP ID is allowed and valid for that origin.
3. Build `clientDataJSON` yourself, keep the exact bytes, and send their SHA-256.
   Return those same bytes to the page; a rebuilt copy may not match the hash.
4. Connect, prove the helper's uid, send one request and read one reply, all as in
   API 1. Keep `options` within the helper's limits. Reject truncated, oversized,
   duplicate-key or unknown-shape replies.
5. Before settling, confirm that the same document is still open.
6. Close the connection when the page aborts the request, the calling document
   is lost, the page closes or the deadline passes.
7. Run as the browser account the helper is configured to accept.

Inside gormlin, only step 4 is needed. Implement this interface and return it from
`headlessWebAuthnHelper` in `cmd/gormlin/browser_mcp_passkey.go`:

```go
type WebAuthnHelper interface {
	Ceremony(ctx context.Context, request WebAuthnRequest) (WebAuthnAnswer, error)
}
```

`Ceremony` must return when `ctx` ends. The hook allows one ceremony per page and
stays busy until the call returns.

### A different helper for gormlin

1. Listen on the API 1 socket under its own account, using the default names or
   the two environment variables in API 1. Set them only where gormlin is launched:
   whoever controls them chooses which process receives passkey requests.
2. Implement the API 1 checks, replies and cancellation. Only the bounds marked
   **[gormlin]** bind you, including every check listed under the success and
   failure replies. Expect gormlin to cancel only by closing.
3. Provide an authenticator. For a phone, that means the caBLE v2 QR code, advert
   check, tunnel, Noise handshake and CTAP2 commands. The current helper follows
   Chromium's `device/fido/cable/`. Any other authenticator works if its answers
   have the same shape.
4. Get the user's consent for each ceremony, and show them the origin.
5. For a phone, supply adverts through API 2 or your own Bluetooth code, and a
   display through API 3 or your own.

### macOS and Windows

gormlin's transport is Linux only, because it uses abstract `SOCK_SEQPACKET` sockets
and `SO_PEERCRED`. Elsewhere every ceremony fails. The account lookup runs first,
so the cause is `helper_unresolved` when the helper account does not exist, and
`helper_unreachable` only when it does. A port needs a new `roundTrip` in place
of `agent_webauthn_helper_other.go`, with an equally strong check of the peer's
identity, plus a helper for that platform.

### Another website

Google is the only site allowed, by design. Adding one means changing all of these
together, after a security review:

* `webAuthnAllowedRPs` in `internal/browser/cef/agent_webauthn_origin.go`;
* the helper's own check of `rp_id` and `origin`.

## What the host must provide

* Linux with systemd or another way to run two services under their own accounts.
* D-Bus, BlueZ and a Bluetooth LE adapter.
* Outbound DNS and TCP 443 from the helper to the two relay names.
* A display the user can see, reached through API 3 or your own equivalent.

Keep the services apart when porting. Deny the helper the system bus. Give the
scanner no network, and a D-Bus policy that lets it only set the discovery filter,
start and stop discovery, and read BlueZ objects.

## Finding a failure

gormlin reports each ceremony as `asked`, `answered`, then `delivered`, or `refused`
with a stage and a fixed cause. The most useful helper causes are:

| Cause | Look at |
| --- | --- |
| `helper_unresolved` | The helper account does not exist, which is the usual case off Linux, or the two environment variables are wrong |
| `helper_unreachable` | The helper is not running, or it bound a padded name. Off Linux, the account exists but there is no transport |
| `helper_unproven` | Another account is listening on the helper's name |
| `helper_reply_malformed` | `not_armed` (see the known limits); a connection closed with no reply, because the helper accepts a different account or already holds its limit of connections; or a reply that broke the format |
| `answer_malformed` | A success reply outside gormlin's size bounds |
| `page_aborted` | The page aborted its request. The hook cancels the helper exchange if it has started. |
| `document_lost` | The calling document was lost. The hook cancels its exchange without trying to settle the request. |
| `helper_busy` | The helper is running another ceremony. An aborted request or a lost document can still cause this until the helper sees the connection close. |
| `helper_timeout` | gormlin's deadline passed with no answer |

A helper should record how far each ceremony got, without secrets. The useful
stages, in order, are: scanner ready, QR code shown, first advert, advert matched,
relay name resolved, connected, TLS, tunnel opened, handshake, CTAP2 reply, answer
delivered. If the QR code was shown but no advert matched, count the Bluetooth
signals the scanner heard; that separates a silent adapter from a silent phone.
