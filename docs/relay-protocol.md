# Relay wire protocol (v0)

The relay link lets an `irrlichd` daemon push its session events to a standalone
`irrlichtrelay` server, which fans them out to macOS and web clients. The daemon
pushes **out** to the relay, so it needs no inbound reachability (works behind
NAT). Traffic is **one-way**: session state flows daemon → relay → client, and
nothing a client sends reaches a daemon. A `control` frame ran the other way
until #1875 retired it with the rest of the remote-control path; a client's
socket is now read and discarded, and the read serves only to notice the socket
closing. (The relay still decodes every frame a *daemon* sends — that is the
telemetry stream itself.) Hub-mode inside `irrlichd` was rejected — the relay
is always its own binary. See the
[Relay-Server wiki](https://github.com/ingo-eichhorst/Irrlicht/wiki/Relay-Server).

This document covers **only what v0 builds**. Fields marked _reserved_ are named
here so the shape is stable, but they are neither sent nor honored yet.

## Topology

```
irrlichd ──(daemon role)──▶ irrlichtrelay ◀──(client role)── macOS app / web dashboard
```

- One WebSocket endpoint, `GET /api/v1/sessions/stream`, carries both roles; the
  opening `hello.role` selects the path.
- A client may connect to the local daemon **and/or** a relay at once and merges
  the sessions into one list. The daemon speaks **raw** `PushMessage` frames (no
  handshake); the relay speaks the **envelope** below.
- v0 is deliberately thin: **no session persistence, single node, one relay per
  daemon.** Auth and TLS are supported but off by default (see
  [Auth, TLS, and origins](#auth-tls-and-origins)). Relay state is in-memory
  and rebuilt from each daemon's reconnect `daemon_snapshot`. The relay does
  write a few small files — hashed tokens, the push identity/registry once
  a phone is paired ([Push endpoints](#push-endpoints-elfdans)), and hashed
  desktop enrollment codes ([Enrollment endpoints](#enrollment-endpoints-desktops))
  — but **no session content is ever at rest on the relay host.**

## Versioning

`hello.protocol_version` is the wire version (currently `1`); the relay echoes
the negotiated value in `hello_ack.accepted_version`. Bump only on a breaking
change to the frames below.

## Frames

Every frame is a JSON text message with a `type` tag.

### `hello` (peer → relay, both roles)

```jsonc
{ "type": "hello", "protocol_version": 1, "role": "daemon" | "client",
  "daemon_id": "uuid", "daemon_label": "laptop",     // daemon_* set by daemons only
  "token": "…" }                                      // both roles, when --auth is on
```

A daemon mints `daemon_id` once and persists it at
`~/.local/share/irrlicht/relay-identity.json` (relocated by `IRRLICHT_HOME`), so
the id is stable across restarts; clients dedupe by it. `daemon_label` defaults
to the hostname. The relay **refuses** a daemon `hello` with an empty
`daemon_id`. A client `hello` omits the daemon fields.

`token` carries the bearer token, sent by **both** roles. It is omitted against
a `--auth off` relay (the trusted-LAN default) and required against an
auth-enabled one (see [Auth, TLS, and origins](#auth-tls-and-origins)). The
token rides in the `hello` rather than an HTTP header because a browser cannot
set headers on a WebSocket — one channel serves daemon, macOS, and web alike.

### `hello_ack` (relay → peer)

```jsonc
{ "type": "hello_ack", "accepted_version": 1 }
```

### `daemon_snapshot` (daemon → relay, after the ack)

```jsonc
{ "type": "daemon_snapshot",
  "sessions": [ <SessionState>, ... ],   // the daemon's current sessions
  "agents":   [ <AgentInfo>, ... ] }     // its **adapter** registry (the daemon's per-agent-type integrations; /api/v1/agents shape)
```

Sent once per (re)connect to reconcile the relay's cache. The relay replaces
that daemon's cached sessions with the snapshot and reconciles connected
clients: a `session_updated` push for each session present, a `session_deleted`
for each that vanished since the prior snapshot.

### `snapshot` (relay → client, after the ack)

```jsonc
{ "type": "snapshot",
  "daemons": [ { "daemon_id": "uuid", "daemon_label": "laptop", "status": "connected" }, ... ] }
```

The identity + status list that seeds the client's connection-status tooltip.

### `daemon_status` (relay → clients, on daemon connect/disconnect)

```jsonc
{ "type": "daemon_status", "daemon_id": "uuid", "daemon_label": "laptop",
  "status": "connected" | "disconnected", "since": 1778800000 }
```

Keeps the tooltip live without a full re-`snapshot`.

### `push` (daemon → relay → client; the live channel)

```jsonc
{ "type": "push", "source": "daemon-uuid", "ts": 1778800000,
  "msg": { ...existing outbound.PushMessage, UNCHANGED... } }
```

The daemon wraps each `PushMessage` it would send on its own WebSocket. The relay
stamps `source` with the originating `daemon_id` (authoritative — it does not
trust the daemon's stamp) and re-emits to every client. **Clients read `.msg`
and process it exactly as a raw daemon frame.** Host-local frames are filtered
at the forwarder and never reach the relay: `focus_requested` (meaningless
cross-host, wiki §5.4), `permissions_updated` (consent is managed on the
daemon's own machine, #570), `orchestrator_updated` (the relay carries no
orchestrator state, #2145) and `input_requested`.

## Client behavior

A single client handler covers both source kinds: it always sends a client
`hello` (a daemon ignores unexpected frames; a relay requires it) and dispatches
by frame type — `push` unwraps `.msg`, `snapshot`/`daemon_status` feed the
tooltip, and anything else is a raw daemon frame. On WS connect the relay also
**replays its cached session state** to that client as `session_updated` pushes,
so a client that connects after a daemon hydrates over the socket alone (no
cross-origin HTTP needed).

Relay-delivered sessions are keyed by the compound `(daemon_id, session_id)`
(#537), so two *different* daemons that share a `session_id` (e.g.
`proc-<pid>`) stay separate rows; local sessions keep the bare `session_id`. A
session reached over both the local socket and a relay collapses to its local
row. Each remaining relay row carries an origin glyph whose tooltip names its
daemon (#538). On a `daemon_status` of `disconnected` the macOS app keeps that
daemon's rows, faded, until it reconnects; the web dashboard drops them (#540).

Against an auth-enabled relay a client includes its `token` in that `hello`. A
WS close with code **4401** means the token was missing, invalid, or revoked;
clients treat it as "auth failed" and stop reconnecting rather than looping.

## HTTP

The relay re-serves the daemon's read API from its cache so clients render
without an empty first paint, and serves the `platforms/web/` dashboard:

| Endpoint              | Body                                                            |
| --------------------- | -------------------------------------------------------------- |
| `GET /api/v1/sessions` | `{ "groups": [...] }` — `BuildDashboard` over the cached sessions (grouped by project; no **orchestrator** (Gas Town) state in v0). **No `daemon_errors`** — see below. |
| `GET /api/v1/agents`   | union of every connected daemon's registry, deduped by `name`. |
| `GET /api/v1/version`  | the relay's own build version.                                 |
| `GET /` (+ assets)     | the dashboard, served from disk (`IRRLICHT_UI_DIR` override, else dev/bundle lookup). |

The daemon's own `/api/v1/sessions` carries a top-level `daemon_errors` array
(#1801) reporting faults in Irrlicht's own machinery — hook entries that went
missing, hook channels that have gone silent — which the dashboard renders as a
banner. **The relay does not forward it.** It rebuilds this payload from its
session cache, and the envelope carries no daemon health at all, so a
relay-connected dashboard shows no daemon-error banner. Same for
`/api/v1/permissions`, which the relay does not re-serve, so its unapplied-grants
banner is equally absent. Both need an envelope change rather than a field.

By default a browser may open the WebSocket only from a loopback `Origin`, on
any port, so the dashboard a daemon serves on `localhost:7837` can stream from a
relay on `:7839`. A relay whose dashboard is opened under another host name
needs `serve --origin-allowlist host1,host2`. The list replaces the default: it
admits exactly the hosts it names, each with its port when the URL carries one.
Non-browser peers send no `Origin` and pass this check, with auth still
gating them.

With `--auth off` the relay also checks the `Host` header of every request, from
browsers, daemons and apps alike. It answers loopback names, the `--addr` host,
the IP address the request arrives on, the host of `--public-url` and the hosts
in `--origin-allowlist`, without comparing ports. Any other name gets `403` with
a text that names the flag, and the relay logs it. With `--auth` on there is no
such check: the token gates the session data under every name.

### Push endpoints (Elfdans)

Phone notifications add **no frames to the protocol above** — the daemon is
unchanged and needs no upgrade. Everything is relay-local REST plus outbound
HTTPS to Apple/Google, so an old daemon and a push-capable relay interoperate
exactly as before (architecture:
[`docs/mobile-notifications-arc42.md`](./mobile-notifications-arc42.md);
operator guide: [`examples/relay/DEPLOY.md`](../examples/relay/DEPLOY.md)).

| Endpoint | Credential | Body / response |
| --- | --- | --- |
| `GET /api/v1/push/info` | none | `{"enabled":false,"reason":"…"}` or `{"enabled":true,"vapid_public_key":"…","public_url":"https://…"}`. `public_url` is present only when `--public-url` is a valid HTTPS origin; otherwise `pairing_url_reason` explains why QR pairing is unavailable. Feature detection: clients render the pairing UI only where this answers `enabled:true`, so an old relay (404) and an anonymous one hide it. |
| `POST /api/v1/push/pairings` | client token | `201 {"code":"XXXX-XXXX","expires_in":600,"pairing_url":"https://…/pair/XXXX-XXXX/","pairing_qr":"data:image/png;base64,…"}` — a single-use code in **the caller's own workspace**. The URL and QR fields are omitted when no valid public URL is configured; `pairing_url_reason` then names the manual fallback. `429` past 32 outstanding codes. |
| `GET /pair/<code>/` | code in path | Install handoff page. Its manifest uses the stable app id and root scope, with this path as the start URL. The installed app carries the code into the root pairing UI and waits for the user to press **Pair this phone**. Invalid code shapes return `404`; validity and expiry are still decided only by `POST /api/v1/push/pair`. |
| `POST /api/v1/push/pair` | **the code** | `{"code":"…","label":"…"}` → `200 {"token":"…","token_id":"…","vapid_public_key":"…"}`. The device token is an ordinary `TokenRecord` in the code's workspace. `401` for unknown, expired and already-used codes alike — the endpoint is no oracle for which codes exist — and `429` once failures saturate. |
| `POST /api/v1/push/subscriptions` | device token | The browser's `PushSubscription.toJSON()` → `204`. Stored under the **authenticated** token's id, replacing any previous address (a subscription is only an address; the OS may reissue it, and re-registering is how a phone self-heals). `400` names the offending field. |
| `DELETE /api/v1/push/subscriptions` | device token | `204`, idempotent — the phone's own un-pair. |
| `GET /api/v1/push/subscriptions` | device token | `200 {"registered":…,"created":…,"endpoint_host":…,"last_delivery":{"at":…,"ok":…,"detail":…}}` — the caller's **own** delivery health, and the phone's answer to "am I still wired up?". `endpoint_host` is the host and nothing more: the endpoint's path is the subscription's capability secret (RFC 8030 §8.3) and never leaves the relay, not even to the phone that owns it. `last_delivery` is `null` when no send has been attempted since the relay started — health is in memory only, so "unknown since restart" is the honest answer rather than a stale success. |
| `POST /api/v1/push/test` | device token | Sends one diagnostic notification to the caller's **own** registered address and answers **synchronously** with what happened: `200 {"delivered":true,"endpoint_host":…,"at":…}`, or `502 {"delivered":false,"error":…}` carrying what the push service said (endpoint path redacted, as above). `409` when this device has no address registered — reopening the app re-subscribes — and `429` with `Retry-After` inside the per-device window. `subscription_gone:true` marks the 404/410 case, where the address has just been pruned. It travels the production send path (VAPID, RFC 8291, headers, padding) and bypasses the notification policy engine, so it proves delivery and says nothing about observation. |

**Push requires `--auth`.** Under `--auth off` the push service is never
constructed (no VAPID key material is generated for a mode that cannot use
it), `info` reports why, and every other push route answers `403` naming the
fix. A push-capable relay is by definition reachable, and each of these doors
is an abuse without an identity.

Workspaces carry through unchanged: the minting client's token decides the
code's workspace, the code decides the device token's, and dispatch resolves
each subscription's workspace **live** from the token store — so
`token revoke <device>` drops both stream access and the delivery address,
with no stale copy to disagree.

### Enrollment endpoints (desktops)

A desktop joins a relay the way a phone pairs: a one-time code (same
`XXXX-XXXX` shape, 10-minute TTL, single use, at most 32 outstanding, and its
own rolling redeem-failure lockout) is exchanged for an **ordinary bearer
token** in the code's workspace, so `token list` shows the enrolled desktop and
`token revoke` is the whole revocation story. Unlike pairing codes, enrollment
codes are persisted — hashed, never in plaintext — in
`<data-dir>/enroll-codes.json`, because `irrlichtrelay enroll new` mints one
with no relay running (it prints `<public-url>/enroll/<code>`, or the bare code
plus the reason when `--public-url` is unset).

| Endpoint | Credential | Body / response |
| --- | --- | --- |
| `POST /api/v1/enroll/requests` | client token | No body → `201 {"code":"XXXX-XXXX","expires_in":600,"enroll_url":"https://…/enroll/XXXX-XXXX"}` — a code in **the caller's own workspace**, minted with no label. `enroll_url` is omitted when no valid `--public-url` is configured, and `enroll_url_reason` then says why. `429` past 32 outstanding codes; `500` when the code store itself cannot be read or written. |
| `POST /api/v1/enroll/redeem` | **the code** | `{"code":"…","label":"…"}` (`label` optional) → `200 {"token":"…","token_id":"…"}`. The token's label is the request's `label`, else the one the code was minted with (`enroll new --label`), else `desktop`. `401` for unknown, expired and already-used codes alike (no oracle), `429` once failures saturate. |
| `GET /enroll/<code>` | code in path | A `text/plain` page naming the code and what to do with it, for someone who follows the URL by hand. `404` for a malformed code or when no valid `--public-url` is configured. Validity and expiry are decided only by `redeem`. |

**Enrollment requires `--auth`**, independently of push: under `--auth off`
both API routes answer `403` naming the fix, since there is no token store to
issue the desktop's token into.

```sh
irrlichtrelay enroll new --label studio-mac --public-url https://relay.example.com
curl -X POST https://relay.example.com/api/v1/enroll/redeem \
  -d '{"code":"ABCD-2345","label":"studio-mac"}'
```

## Auth, TLS, and origins

The relay is safe to expose once these are in place.

**TLS (`wss://`).** Two supported patterns:

- *Reverse-proxy termination (recommended).* Front the relay with
  Caddy/nginx/traefik terminating TLS and passing the WS upgrade through to the
  relay on loopback. The relay itself binds `127.0.0.1`.
- *Native TLS.* `irrlichtrelay serve --tls-cert cert.pem --tls-key key.pem`
  serves `wss://` directly (`ListenAndServeTLS`); both flags are required
  together. The daemon dialer already upgrades `https://`→`wss://`.

**Bearer tokens (`--auth`).** `off` (default) accepts any `hello` — the
trusted-LAN posture. `tokens-file[:PATH]` verifies the `hello`'s `token` for
both roles against a store hashed at rest (SHA-256); default path
`<data-dir>/tokens.json` (`$IRRLICHT_HOME` or `~/.local/share/irrlicht`).

```
irrlichtrelay token issue --label "ingo-laptop"             # prints the plaintext ONCE
irrlichtrelay token issue --label "acme" --workspace acme   # scoped to a tenant
irrlichtrelay token list                                    # id, created, workspace, label
irrlichtrelay token revoke <id>                             # next frame closed with 4401
```

A serving relay re-reads the tokens file when it changes, so `revoke` takes
effect without a restart: the revoked peer's next frame is closed with WS code
**4401** (`relay.CloseRevoked`), the same code that rejects a missing/invalid
token at handshake. The daemon presents its token via `IRRLICHT_RELAY_TOKEN` or
a `<data-dir>/relay-token.json` `{"token":"…"}` file (mode 0600 — a different
basename from the relay server's hashed `tokens.json` so the two never collide
under a shared `$IRRLICHT_HOME`); macOS uses the Keychain (URL/enabled stay in
UserDefaults); web keeps it in `localStorage`.

When `--auth` is on the gate also covers the read endpoints `GET
/api/v1/sessions` and `/api/v1/agents` — they carry the same session content as
the WS stream, so a token is required via `Authorization: Bearer <t>` or a
`?token=<t>` query param. `GET /api/v1/version` stays open as a health check.
`/api/v1/tokens` REST management is deferred — CLI-only for now.

**Workspaces (multi-tenant isolation).** A token may be scoped to a *workspace*
(`token issue --workspace <id>`); the workspace is stored with the token's hash
and is **server-derived at every handshake** — it is never read from the wire,
so it cannot be spoofed (the `hello` frame has no workspace field, and daemons
need no change). The relay partitions all cached state by
`(workspace, daemon_id, session_id)` and scopes both the WS fan-out and the
HTTP reads to the connection's own workspace, so a peer only ever sees its own
tenant's sessions — even if a daemon in another workspace claims a colliding
`daemon_id`. Isolation is on routing metadata only; payloads stay unread. A
token issued without `--workspace` (and every connection on a `--auth off`
relay) lives in the default workspace `""`, i.e. single-tenant — the behavior of
every relay before workspaces existed.

## Running it

```sh
irrlichd                                          # daemon on :7837 (its default)
IRRLICHT_RELAY_URL=ws://localhost:7839 irrlichd   # …also forwards to the relay
irrlichtrelay serve                               # the relay on 127.0.0.1:7839
```

> **Bind:** the relay listens on **`127.0.0.1:7839`** by default. With no
> `--auth` and no TLS it must stay loopback-only — anyone who can reach an
> exposed address can read every session and inject as a daemon, so the relay
> refuses to start there (`--allow-unauthenticated` overrides that). To expose it,
> bind a routable address *and* enable auth + TLS (or front it with a
> TLS-terminating reverse proxy), e.g. `irrlichtrelay serve --addr 0.0.0.0:7839
> --tls-cert cert.pem --tls-key key.pem --auth tokens-file --origin-allowlist
> relay.example.com:7839`. This mirrors the daemon's own loopback-by-default
> posture.

> **Port choice:** irrlicht uses three contiguous ports — `7837` (production
> daemon), `7838` (dev-daemon coexist via `IRRLICHT_DAEMON_PORT`/`BIND_ADDR`),
> and `7839` (relay default). All three sit in the `7836–7850` band, which has
> no IANA-notable service and is effectively never seen open in the wild (per
> nmap-services frequency data), so collisions are unlikely.

Then in **Settings → Sources** (macOS or web) enable **Local** and/or enter the
**Relay server URL**; both clients show the union of sessions, live, and the
connection-status tooltip lists the connected daemon(s).

## Reserved (named, not built)

- `seq` (per-source sequence numbers) and `resume` (reconnect cursor) for
  gap-free reconnection.
- `/api/v1/tokens` REST management (POST/DELETE); token management is CLI-only.
- Multiple relays per daemon; multi-node relays; session persistence.
- History re-hydration of late-joining relay clients (bars fill from live ticks;
  session state *is* replayed, history snapshots are not).
