---
name: ir:test-mac
description: >
  Build and run a dev irrlicht daemon and/or macOS Swift app for local
  testing, by invoking this skill's own test-mac.sh. Two independent axes:
  MODE (replace, default — takes over production on port 7837/production
  state; separate — coexists on port 7838/isolated state) and TARGET (full,
  default — daemon + app; daemon — just rebuild+restart irrlichd, leave the
  running app to reconnect; macos — just rebuild+relaunch the Swift app
  against whatever daemon is already up).
  Use when the user says "test mac", "restart mac", "rebuild mac",
  "restart just the daemon", "rebuild the mac app only", or "/ir:test-mac".
---

# Build & Run the macOS Dev Stack

**The procedure is a script. Run it — do not reimplement it inline.**

```bash
cd "$(git rev-parse --show-toplevel)"                      # the paths below are repo-root-relative
.claude/skills/ir:test-mac/test-mac.sh [MODE] [TARGET]     # defaults: replace full
.claude/skills/ir:test-mac/test-mac.sh --help              # the full contract
```

Both arguments are optional and may be given in either order. This file says
*which* arguments to pass and what they cost; `test-mac.sh` is the only place
the steps themselves live, and `restore-prod.sh` beside it is the teardown
half of the same workflow.

Why a script and not fenced blocks to copy out (#1855): every step branches on
`MODE`/`TARGET`/`PORT`/`DEV_HOME`/`SOCK`, and each fenced block an agent copies
out runs in a **fresh shell**. A value dropped between blocks failed silently —
an empty `$PORT` made the daemon bind `127.0.0.1:` (invalid), an empty `$SOCK`
turned the socket cleanup into a no-op that reported nothing. One script is one
variable scope, and that whole class is gone.

## Picking the arguments

**Default to `replace full` — don't ask.** Change an axis only when the user
actually asked for it.

- **MODE=`separate`** only on an explicit request: `/ir:test-mac separate`,
  "alongside production", "don't touch production".
- **TARGET=`daemon`/`macos`** only when the user asked to restart one
  component: "just restart the daemon", "rebuild the mac app only".

### MODE

- **`replace`** (default) — take over from production. Kills the running
  production app + daemon (and any dev instance), then runs the freshly built
  dev binaries on the **production port 7837** with the **production state
  dir** (no `IRRLICHT_HOME` override). Because it is on 7837 it receives the
  statusline quota feed and sees the same on-disk sessions/cost data — it
  behaves like production but runs your dev code. There is one instance
  afterward, and the Swift app is installed **directly into
  `/Applications/Irrlicht.app`** rather than a separate bundle, since a human
  only ever looks at one running app. **Destructive — see Tearing down.**
- **`separate`** — a dev instance that **coexists with production**. The dev
  daemon binds port **7838** and stores its state under a worktree-local
  `IRRLICHT_HOME`; the dev app is assembled at `/tmp/IrrlichtDev.app` and
  connects to 7838 via `IRRLICHT_DAEMON_PORT`. Production stays up untouched on
  7837. Since #1449 a grant-all daemon refuses to install the Claude Code hooks
  and statusline into the shared `~/.claude/settings.json` (see Notes), so the
  dev daemon receives neither feed and production's entries keep pointing at
  7837.

### TARGET

- **`full`** (default) — rebuild and restart both the daemon and the app.
- **`daemon`** — rebuild + restart just `irrlichd`; skip the Swift
  build/install/relaunch entirely and leave whatever app is currently running
  to reconnect to the fresh daemon.
- **`macos`** — rebuild + relaunch just the Swift app, pointed at whatever
  daemon is already up (adopts it — the same adoption behaviour `full` relies
  on). Requires a daemon to already be reachable on the target port; it does
  not start one.

The axes compose: `replace daemon` tests a Go-only change against the
currently-open production-replacing app; `separate macos` iterates on Swift UI
against an already-running isolated dev daemon.

## Tearing down (replace mode) — REQUIRED to get production back

Quitting the app is **not** enough, for two independent reasons:

- **The daemon**: in replace mode the app only *adopted* the daemon the script
  started (it never owns the process — `DaemonManager.start()` returns early on
  a reachable daemon without recording it, so its `terminateProcess()` is a
  no-op), and that daemon was `nohup`'d, so it keeps running on 7837 after the
  app exits. A relaunched production app would find it reachable and **adopt
  it** — you would be running the production UI against the dev `--record`
  daemon without realising it.
- **The app itself** (after a `TARGET=macos`/`full` run): its executable +
  `Sparkle.framework` inside `/Applications/Irrlicht.app` were overwritten with
  the dev build, so relaunching that bundle launches the **dev** binary.

```bash
"$(git rev-parse --show-toplevel)/.claude/skills/ir:test-mac/restore-prod.sh"
```

It does the whole sequence: kill the app + daemon → restore the backed-up
production bundle if a dev overwrite ever happened → **gate** on 7837 actually
freeing → launch `/Applications/Irrlicht.app` → confirm production's own daemon
comes up. Running the DMG/PKG installer is **not** a substitute: it replaces the
app bundle but leaves the dev daemon on 7837, which the freshly installed app
would still adopt.

## What the script refuses to do

These gates are load-bearing and each one's failure mode is silence rather than
an error. `tools/lib/test-mac-script_test.sh` drives the script against stubs
and asserts every one of them;
`tools/lib/test-mac-script-mutations_test.sh` breaks each in turn and requires
that lock test to go red. The first runs inside `tools/preflight.sh --only
tools`, the second weekly and before a release (`docs/ci-gates.md`,
"Mutation suites").

- An unrecognised `MODE`/`TARGET` is refused, not defaulted — a typo like
  `seperate` would otherwise no-op every later step instead of erroring.
- The app is killed **before** the daemon, so a live app never observes a
  daemon-less gap and races to spawn its own replacement.
- It waits for the app process to actually exit before touching its bundle, and
  hard-aborts if it outlives the wait.
- It refuses to install a build product that is missing, stale (any `.swift`
  source newer than the built binary), or produced by a failed `swift build`.
- It refreshes the production backup whenever `/Applications/Irrlicht.app` is
  still an untouched release — Developer-ID-signed **and** carrying a
  `CFBundleShortVersionString` other than `dev` — and **refuses to proceed**
  when it is not and no backup exists. The signature alone can't tell them
  apart any more (dev builds are Developer-ID-signed too, see Signing), and an
  unreadable version counts as *not* a release. `restore-prod.sh` uses the same
  rule. The `dev` stamp is the first write into the bundle, so a run that fails
  mid-install still leaves it marked.
- It refuses an `IRRLICHT_DEV_SIGN_IDENTITY` that matches no installed signing
  identity before it kills or overwrites anything.
- It hard-aborts rather than launching the app when no daemon answers on the
  target port — a gate, not a courtesy sleep. If the app starts with nothing
  reachable on 7837 it runs `pkill -x irrlichd` and respawns a daemon **without**
  `--record`, silently defeating the run.
- If it fails **after** overwriting `/Applications/Irrlicht.app` — the
  reachability abort above is one such path — it says so and points at
  `restore-prod.sh`, rather than leaving a silently dev-ified production bundle
  behind with no hint that a teardown exists.

## Notes

- **separate mode — production keeps running.** The production Irrlicht.app (from DMG) and its bundled daemon stay on port 7837 with state under `~/.local/share/irrlicht/` + `~/Library/Application Support/Irrlicht/`. The dev instance binds port 7838 and routes its WRITTEN state — socket, recordings, history, session store, ledgers, and cost store — beneath `IRRLICHT_HOME`, so it never prunes or mutates production's session/cost data. The dev app reaches the dev daemon because `IRRLICHT_DAEMON_PORT` (via `open --env`) overrides the hardcoded default; `DaemonManager` also skips its global `pkill` when a custom port is set, so it can't take production down.
- **separate mode shares with production:** it reads the same `~/.claude` transcripts (so the dev UI shows the same live sessions) and appends to the same `~/Library/Application Support/Irrlicht/logs/events.log`. It does NOT share the on-disk session/ledger/cost stores. It does NOT receive the hook + statusline quota feed: both live in the shared `~/.claude/settings.json`, which separate mode refuses to write (#1449, next bullet).
- **separate mode does NOT install hooks, by design (#1449).** `IRRLICHT_HOME` isolates daemon state; it does not move `~/.claude/settings.json`, `~/.codex/hooks.json` or `~/.config/kitty/kitty.conf`, which follow `$HOME`. A grant-all daemon on 7838 that installed hooks would repoint your REAL config at 7838 and leave it there when the dev daemon dies — the incident #1449 was filed for, which had already happened three times. Those installs are refused with an error naming each file, and the permission shows as "granted but NOT applied" in the wizard. Everything not backed by a shared config file (transcripts, watchers, control) works normally. To test hook installation itself, back the files up (`irrlichd --print-managed-files` lists them) and add `IRRLICHT_ALLOW_SHARED_CONFIG_WRITES=1` — then restore them afterwards.
- **separate mode gets `IRRLICHT_PERMISSION_MODE=grant-all`**, because a fresh isolated state dir has no consent answers (#570) and the daemon would otherwise monitor nothing until the permission wizard is answered. Drop that variable (edit the script for the run) when the point of the session *is* the wizard. replace mode omits it, reading the user's real answers instead.
- **replace mode — single instance on production's footprint.** Runs the dev binaries on port 7837 with the production state dir (no `IRRLICHT_HOME`), so the statusline quota feed and the production session/cost/ledger stores all apply, and (for `TARGET=macos`/`full`) the Swift app is installed directly into `/Applications/Irrlicht.app`. Because the dev daemon runs with `--record`, recordings land in the production recordings dir (`~/.local/share/irrlicht/recordings/`). **⚠️ The dev daemon mutates production data.** Without `IRRLICHT_HOME` its startup sweeps (`PruneStale` / dead-proc / orphan-ledger / cost prune) run against the real `~/.local/share/irrlicht/` + `~/Library/Application Support/Irrlicht/` stores — exactly the isolation #448 added, deliberately removed here. Only use replace mode when the dev build's on-disk schema matches the installed production build; a dev branch mid-migration can prune or rewrite production sessions/ledgers/cost rows that the production binary then misreads.
- **Backup freshness.** The production backup lives at `.build/irrlicht-prod-backup/Irrlicht.app` in the **main checkout** — a stable absolute path, not a worktree-relative one, so it survives a worktree being removed. (The daemon binary at `core/bin/irrlichd` is anchored the same way, so the build and launch steps agree even when you run this from a worktree; the SOURCE compiled is still the worktree's.) It is refreshed automatically whenever `/Applications/Irrlicht.app` is still an untouched release (Developer-ID-signed and not version `dev`) — so installing a *new* production release via the DMG/PKG installer, then running replace mode again, captures the new release as the restore baseline instead of reinstalling a stale one. If the app is already a dev build (mid-test) and the backup is missing (e.g. `.build` was wiped), the script refuses rather than overwriting the last remaining copy with no safety net — reinstall via the DMG/PKG installer to recover.
- **Signing.** The app is signed with, in order: `IRRLICHT_DEV_SIGN_IDENTITY` if set (`-` forces ad-hoc), else the first `Developer ID Application:` identity in the keychain, else the self-signed `"Irrlicht Dev"` (`tools/dev-sign-setup.sh`), else ad-hoc. The run prints which one it used. Developer ID comes first because the relay token's keychain item (`ai.irrlicht.relay`) trusts the release app by *requirement* (identifier `io.irrlicht.app` + Apple Developer ID chain + team OU): only a Developer ID signature reads it without a keychain prompt. It also gives the dev build the release's designated requirement, so dev and release share TCC grants, and it puts dev builds on FocusMonitor's Developer-ID path, which used to run only in release builds. Signing uses `--timestamp=none` (dev builds need no secure timestamp and must build offline) and the dev-only entitlements file. The first Developer ID signature on a machine may show a one-time keychain prompt asking to let `codesign` use the identity's private key — choose "Always Allow".
- **TCC in replace mode.** With a Developer ID signature the dev build matches production's designated requirement, so existing Accessibility/Automation grants carry over. With `"Irrlicht Dev"` expect one re-grant the first time, kept across rebuilds; ad-hoc invalidates TCC on every rebuild.
- Daemon logs: `/tmp/irrlichd-dev.log` · Swift app logs: `/tmp/irrlicht-app-dev.log`
