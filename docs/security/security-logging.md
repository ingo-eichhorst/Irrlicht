# Security logging

Which security-relevant events Irrlicht records, where, for how long, and what
it keeps out of its logs.

Reviewed on 2026-12-23 and updated on 2026-12-24. Paths are from the repository
root, and line numbers are those of the commit that last changed this file. The
logs stay on the user's machine. This review found no code that sends them
elsewhere, so the project cannot monitor them; that is up to the user. An
excerpt can go with a report, as [SECURITY.md](../../SECURITY.md) describes.

## Where the logs are

| Program | Place | Format |
|---|---|---|
| Daemon `irrlichd` | `~/Library/Application Support/Irrlicht/logs/events.log`, on Linux too (`core/adapters/outbound/logging/logger.go:14`). `IRRLICHT_HOME` does not move it (line 42). | One JSON object per line: time, level, event type, session id, result, message or error (`core/adapters/outbound/logging/logger.go:20`) |
| macOS app | macOS unified log, subsystem `io.irrlicht.app` (`platforms/macos/Irrlicht/Managers/UpdateManager.swift:28`) | Apple's |
| Relay `irrlichtrelay` | Standard error. With `relay.sh`, systemd collects it. | Plain text lines |

The app discards the output of a daemon it starts
(`platforms/macos/Irrlicht/Managers/DaemonManager.swift:225`), so `events.log`
is the only record of that daemon.

## Rotation and retention

- `events.log` rotates when the next line would take it past 10 MiB
  (`core/adapters/outbound/logging/logger.go:15`, line 148).
- Five older files are kept, `events.log.1` to `events.log.5`
  (`core/adapters/outbound/logging/logger.go:162`). Together that is at most
  about 60 MiB.
- Nothing is deleted by age. On a quiet machine, entries can stay for years.
- The folder is readable by its owner only (`0700`), and so are the files
  (`0600`): `TestLogger_FilePermissions`
  (`core/adapters/outbound/logging/logger_test.go:105`).
- `TestLogger_RotatesAtTenMiB` (`core/adapters/outbound/logging/logger_test.go:53`)
  and `TestLogger_KeepsFiveRotatedFiles` (line 83) pin the size and the number
  of files.
- `install.sh --uninstall` keeps the logs (`site/install.sh:361`). The Homebrew
  cask removes them with `zap` (`tools/homebrew-tap/Casks/irrlicht.rb:52`).
- The unified log and systemd have their own retention, which Irrlicht does not
  set.

## What is logged

Event types are the `event_type` field in `events.log`.

### Permissions

| Event | Logged | Where in the code |
|---|---|---|
| A person answers a permission prompt | `permissions`: `<agent>/<permission>: answered granted (was pending)`. An answer that only repeats the current state leaves no line, unless it retries an effect that failed. | `core/application/services/permission_answers.go:158` |
| A grant or revocation takes effect | `permissions`: `<agent>/<permission>: applyd` or `…: removed`. The odd spelling is what the code writes. | `core/application/services/permission_effects.go:111` |
| Its effect fails | `permissions`, as an error with the reason | `core/application/services/permission_effects.go:109` |
| Monitoring of an agent starts or stops | `permissions` | `core/application/services/permission_detection.go:40`, line 55 |
| Consent cannot be loaded or saved | `permissions`, as an error | `core/application/services/permission_service.go:333`, `core/application/services/permission_answers.go:163` |
| Consent is read again from disk | `permissions`, with the number of changes | `core/application/services/permission_answers.go:254` |
| The daemon runs in grant-all mode | `permissions`, one summary at start | `core/application/services/permission_service.go:420` |

### Numbers-only folders

| Event | Logged | Where in the code |
|---|---|---|
| The list cannot be read | `numbers-only`, as an error with the reason. `daemon_errors` in `GET /api/v1/sessions` has it too. | `core/cmd/irrlichd/startup_privacy.go:26` |
| A listed folder does not exist | `numbers-only`, as an error with the folder | `core/cmd/irrlichd/startup_privacy.go:20` |

### The record of what agents accessed

| Event | Logged | Where in the code |
|---|---|---|
| A record cannot be read, saved or deleted | `access`, as an error with the reason and the session id. No name of a file, host, database or secret is logged. | `core/application/services/access_recorder.go:155`, line 173, line 195, `core/adapters/inbound/access/handler.go:67` |
| Someone asks for the record or deletes it | **Not logged** | — |

### Hooks

| Event | Logged | Where in the code |
|---|---|---|
| A hook event is handled | Event name and session id, for example `received Stop` | `core/adapters/inbound/agents/copilot/hooks.go:312`, `core/adapters/inbound/agents/claudecode/hooks.go:275`, and the `hooks.go` of the other agents |
| A path outside the agent's directory | Error, with the rejected path and the reason | `core/adapters/inbound/agents/hookjson/confine.go:308` |
| Consent is missing at the moment a hook body would be read, for example because it was just revoked | Error | `core/adapters/inbound/agents/hookjson/decode.go:243` |
| **A hook for a permission that is denied or unanswered** | **Not logged.** The receiver drops it quietly, so that a denied agent does not fill the log. | `core/adapters/inbound/agents/hookjson/decode.go:238` |
| An unknown event name | Error the first time, then only counted | `core/adapters/inbound/agents/hookjson/unknown.go:140` |
| Hook entries were changed or lost in an agent's configuration | `hooks`, with the file and the repair | `core/application/services/hook_reverify_repair.go:180` |
| A Herdr server does not list its panes, or a pane takes no state | Once per run of failures, with the path of the server's socket and Herdr's error code. No label and no token is logged. | `core/application/services/panelabelsweep.go:113`, `core/application/services/panestatereporter.go:156` |
| The list of labels to take over cannot be used | Once, at the start, with the reason | `core/cmd/irrlichd/herdrpanes.go:18` |
| Number of hook requests per agent | Counted in memory only, lost on restart | `core/adapters/inbound/agents/hookjson/receipt.go:59` |

### Credentials and quota requests

| Event | Logged | Where in the code |
|---|---|---|
| The Muse credential cannot be read | `permissions`, with the reason | `core/cmd/irrlichd/museaccountapi_effects.go:114` |
| No current Meta, Z.ai, MiniMax, Kimi, DeepSeek or OpenRouter reading, whatever the cause | With the reason | `core/application/services/museaccountsweep.go:174`, `core/application/services/routedaccountsweep.go:306` |
| No current Mistral reading, for example a refused Keychain dialog | Once per run of failures, not on every try | `core/application/services/mistralvibesweep.go:207` |
| No current Copilot reading, for example no login in `gh`, or a plan that is not shown | Once per run of failures and per grant. A refused answer is logged even inside a run of failed requests. | `core/application/services/copilotaccountsweep.go:179` |
| No current Antigravity reading, for example `agy` is missing or not signed in | Once per run of failures and per grant, for the Gemini models and for the Claude and GPT models apart. Nothing that `agy` printed is logged. | `core/application/services/antigravityusagesweep.go:252` |
| No current weekly limits per model for a Claude account, for example no login, a Claude Code that does not know the request, or one that does not answer in time | Once per run of failures with the same reason, and per grant. The line has no account and nothing that `claude` printed. | `core/application/services/claudemodellimits.go:298` |
| The app cannot read or write its relay token | Unified log, with the Keychain status number | `platforms/macos/Irrlicht/Managers/KeychainStore.swift:152`, line 252 |
| **A credential read that succeeds** | **Not logged** | — |

### Relay

| Event | Logged | Where in the code |
|---|---|---|
| Publishing starts or stops | `relay-publish`, with the relay address, this daemon's name and id, and whether the history is shared | `core/adapters/outbound/relay/controller.go:155`, line 122 |
| The relay rejects the daemon's token | `relay-forwarder`, as an error | `core/adapters/outbound/relay/forwarder.go:220` |
| A relay without tokens refuses a host name it does not know | Relay log, with the caller's address and the name, at a limited rate. The daemon's `relay-forwarder` error carries the relay's answer. | `core/cmd/irrlichtrelay/hostcheck.go:35`, `core/adapters/outbound/relay/forwarder.go:347` |
| The switch for sharing the history cannot be read or kept, or a request to turn it on is not followed | `relay-publish`, as an error | `core/adapters/outbound/relay/history_switch.go:48`, line 97; `core/adapters/outbound/relay/controller.go:82` |
| The relay refuses a part of a daemon's history, or a history over the limit | Relay log, with the reason or the counts, without a name | `core/cmd/irrlichtrelay/usage_store.go:166`, line 185 |
| The relay starts with tokens on | Relay log, with the number of tokens | `core/cmd/irrlichtrelay/serve.go:44` |
| The relay listens beyond loopback without tokens, or refuses to | Relay log: a warning with `--allow-unauthenticated`, else the reason it did not start | `core/cmd/irrlichtrelay/serve_flags.go:136`, `core/cmd/irrlichtrelay/serve.go:163` |
| Too many connections | Relay log, with the caller's address, at a limited rate | `core/cmd/irrlichtrelay/hub_admission.go:211` |
| The relay refuses a missing, wrong or revoked token when a connection or an API request starts | Relay log: the route, the caller's address, and whether a token was sent, never the token. At most one line per second; the next such line gives the number left out. Behind a reverse proxy the address is the proxy's. | `core/cmd/irrlichtrelay/tokens.go:214`, called from `core/cmd/irrlichtrelay/bearer_auth.go:26` and `core/cmd/irrlichtrelay/hub_admission.go:125` |

### Updates and access to the daemon

| Event | Logged | Where in the code |
|---|---|---|
| The updater starts | Unified log, with whether automatic checks are on | `platforms/macos/Irrlicht/Managers/UpdateManager.swift:97` |
| **A single update check and its result** | **Not logged by Irrlicht.** Sparkle keeps the time of the last check, and Settings shows it. | `platforms/macos/Irrlicht/Views/SettingsView.swift:746` |
| The daemon starts listening | `startup`, with the address | `core/cmd/irrlichd/main.go:380` |
| The daemon announces itself with mDNS, or does not | `startup` | `core/cmd/irrlichd/startup_http.go:184`, line 176 |
| Another program asks to focus a session | `focus` | `core/application/services/focus_service.go:47` |
| **The daemon refuses a request with `403`**, because the caller is not on loopback or the `Host` name is not one it knows | **Not logged** | `core/cmd/irrlichd/hostcheck.go:40`, line 32 |
| An entry in `IRRLICHT_ALLOWED_HOSTS` cannot be read as a host name | `startup`, as an error that names the entry | `core/cmd/irrlichd/hostcheck.go:25` |

## What is never logged

This is the rule. The evidence covers the places that handle such data today; no
tool checks every log line.

- **Secrets.** A credential, cookie or decryption key prints as a placeholder if
  it is formatted by accident (`TestCookieAndKey_FormatRedacted`,
  `core/adapters/outbound/chromecookies/store_test.go:226`). Errors from quota
  requests carry neither the secret nor the response
  (`TestHTTPTransport_AuthRejectedNeverAttachesBodyOrSecret`,
  `core/adapters/outbound/accountquota/transport_test.go:160`). The relay logs
  the id of a token, not the token
  (`core/cmd/irrlichtrelay/push_dispatch.go:155`). A refused token is not
  repeated either (`TestRefusedTokenIsLoggedWithoutTheToken`,
  `core/cmd/irrlichtrelay/refusal_log_test.go:53`), and the secret part of a push
  address is left out (`TestSendFailureNeverRepeatsTheEndpointPath`,
  `core/cmd/irrlichtrelay/push_observer_test.go:797`).
- **Transcript content.** Prompts, answers and tool input are not written. Where
  a hook carries the assistant's text, only its length is logged
  (`core/adapters/inbound/agents/claudecode/hooks.go:332`,
  `core/adapters/inbound/agents/codex/hooks.go:224`). For this review, every
  `LogInfo` and `LogError` call in the daemon was listed and read. None passes
  transcript text.

## What the logs do reveal

They are still personal data. They hold session ids, process ids, project names,
project folders and other file paths
(`core/application/services/session_detector_seed.go:147`), names of tools
an agent used, the relay address and the computer's name.

The diagnostics bundle contains the newest part of the log, up to 10 MiB
(`core/application/services/diagnostics_service.go:19`). It replaces the home
folder with `~` and masks common token shapes (`TestWriteBundleRedaction`,
`core/application/services/diagnostics_service_test.go:197`). The masking knows
a few shapes only (`core/application/services/diagnostics_redact.go:8`), so read
a bundle before you share it.

Session recordings are a separate developer feature, off by default, and not
covered here. See [secure defaults](secure-defaults.md).

## Gaps

None of these is scheduled.

1. The daemon does not log refused requests.
2. Update checks leave no entry that Irrlicht controls.
3. Log files have no age limit.
