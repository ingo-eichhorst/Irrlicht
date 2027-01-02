# Changelog

All notable changes to Irrlicht are documented here. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and this project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Release artifacts (DMG, PKG, universal `irrlichd` binary, checksums) are
attached to each [GitHub release](https://github.com/ingo-eichhorst/Irrlicht/releases).

For what's *coming next* (v0.5 / v0.6 / v0.7 and the platform rollout
beyond), see the [Roadmap](https://irrlicht.io/docs/roadmap.html).

## [Unreleased]

**Added**
- Numbers-only folders: for the folders you list in `privacy.json`, Irrlicht keeps state, tokens, cost and the other numbers of a session, and none of its text. The text is dropped in the daemon, so no client, relay, recording, log or diagnostics bundle gets it. Off until you list a folder (#2372)

**Changed**
- The daemon's own log no longer has the name of a task that an agent dropped from its list (#2372)

## [0.6.13] — 2027-01-01

### Kiro IDE, Antigravity and Vibe 3 sessions show the right state, and the installer checks the developer's signature

### Also in this release

**Changed: please read this before you upgrade**
- A relay without tokens no longer starts on an address that other computers can reach. Start it with `--auth tokens-file`, or, if only trusted computers can reach the address, with the new `--allow-unauthenticated`. The default address `127.0.0.1` and installations made with `relay.sh` work as before (#2335)
- The `curl` installer for macOS refuses an app that is not signed by Irrlicht's developer, and it checks before it removes the installed one. Versions up to 0.4.6 are unsigned, so `--version` no longer installs them (#2335)

**Added**
- `brew uninstall --zap --cask irrlicht` also takes Irrlicht's entries out of the settings of your coding agents (#2335)
- A Kiro IDE session shows how full its context is, and how large the context window is (#2346)

**Fixed**
- After a turn ends, the next turn shows `working` and a question shows `waiting` within a quarter of a second, instead of up to 2 seconds later (#2334, #2336)
- A question in Mistral Vibe 3 stays `waiting`. It could switch to `ready` a few seconds after the first turn and stay there (#2334, #2336)
- A session of the Antigravity CLI shows its folder and process from the start, not only after its first tool call (#2330, #2332)
- A Kiro IDE chat leaves the list when Kiro was killed before Irrlicht started. It was listed as `working` for up to 30 minutes (#2350)
- A finished Kiro IDE session is listed also when Irrlicht starts after Kiro has quit (#2346)
- The macOS app shows how full the context is for agents that report a percentage but no token count, such as Kiro (#2348)
- The hooks permission of Kiro CLI no longer reports an error only because you are logged out, and the one of GitHub Copilot is applied also when VS Code wrote the newest session (#2340, #2342)
- A damaged Gemini CLI transcript line no longer stops Irrlicht, and a plan quota with an impossible reset date is ignored (#2349)

**Security**
- The standalone macOS daemon (`install.sh --daemon-only`) is signed by the developer, and the installer checks it. For 0.6.12 and older it says that there is no signature (#2335)
- The permission texts for the plan quotas of Mistral, Meta, Z.ai and GitHub Copilot say that the provider does not document the address and may object to the read (#2335)
- The readers for transcripts, hooks, settings files and quota answers are tested every night with random input (#2335)
- The build uses GitHub Actions by commit instead of by tag, so a moved tag cannot change it (#2335)

**Website**
- irrlicht.io counts visits only with our own counter. counter.dev and its consent banner are gone, and the privacy notice has a button to stop being counted (#2357)

**Docs / Tooling**
- Kiro IDE 1.7.76 and Mistral Vibe 3.2.9 are checked against recorded sessions: the core scenarios of Kiro IDE, and eight more scenarios of Vibe 3 (#2192, #2190, #2337, #2339, #2341, #2343, #2344, #2347)
- The code was tidied up without changing what it does: large files are split by topic, and SonarQube Cloud reports no open finding (#2352, #2353, #2354, #2355, #2356, #2358)
- Slow local checks run once per push instead of twice, and the tests also pass on a computer set to German (#2351, #2360)
- Dependency update: `minimatch`, used only to build the VS Code extension (#2361)

### Technical appendix

- The first transcript event after a turn-end hook ends the open 2 s debounce window 250 ms later, so the finished turn's last records and the start of the next turn are read together, once. A session that is `working` after the hook keeps the old window. Vibe 3's hook also carries the turn's answer, and the receiver hands it on (#2334, #2336).
- The Vibe 3 parser tells the journal record that only sets a session's title from a turn end by its times, and skips it. Its tokens and model still count. When a session moves on by two segments at once, the detector also reads the ones in between (#2334, #2336).
- The folder of an Antigravity CLI conversation comes from its own store while neither a tool call nor `history.jsonl` names one. Its process is found also under its Homebrew name and in a terminal behind tmux, herdr or an SSH login. A root that holds a process keeps it against an older conversation and against one whose files show that it ended; both rules are opt-in and no other adapter declares them. A corrupt length in the protobuf reader ends the read instead of panicking (#2330, #2332).
- `kiroide` reads the context window and the fill percentage from `session.json`, and recognises a finished session by the line that names its client, because the lease goes when Kiro quits (#2346). `DiscoverPID` answers `agent.ErrOwnerGone` when a lease written on this host names a process that has ended, and the PID manager then removes the chat about 3.5 s after it was listed. Anything that cannot be read proves nothing, and the row stays (#2350).
- The Copilot adapter reads `copilotVersion` "0.0.0", the placeholder of VS Code's embedded runtime, as unknown, so the version gate probes the CLI instead of refusing. A due refresh of the Kiro CLI agent file asks `kiro-cli whoami --format json` first and is recorded as `logged_out` when nobody is logged in; a first grant while logged out still fails (#2340, #2342).
- The nightly fuzz run found both faults of #2349: a Gemini CLI line whose type is no text panicked the parser, and no quota parser refused a reset far in the future.
- The relay refuses to listen beyond loopback without tokens unless `--allow-unauthenticated` is set; it only warned before. The terms of the undocumented quota addresses are recorded in `docs/providers/catalog.md` (#2335).
- Recording and replay: multi-session recordings carry one segment layout that names each segment's session (#2337). `known_failing` covers state phases only, and promotion refuses a flagged cell whose phases all pass (#2345). The Kiro IDE driver starts a Kiro of its own and scrubs its store before grading (#2341, #2344, #2347).
- Tools: 86 `grep -q` checks that could lose a match under `pipefail` read their input with `<<<` (#2338). The nightly test hides an agent CLI instead of needing one the host lacks (#2231, #2331). SonarQube Cloud is scanned from the build host by `tools/sonar-scan.sh`, no longer by its own automatic analysis (#2354).
- **Alias sync.** No change. Upstream codeburn still re-points five canonicals, left for maintainer review: `codex-auto-review` → `gpt-5.6-luna`, and the four GLM spellings → `z-ai/glm-5.2` / `z-ai/glm-5.3`. `gpt-4.1` is skipped as a self-mapping.

## [0.6.12] — 2026-12-26

### Sessions named by what they are about, more plan quotas and balances, and stricter network defaults

### Highlights

#### Session titles instead of branch names
![The Irrlicht dashboard with sample data: four Claude Code sessions on the same branch, told apart by their titles, one of them waiting with its question shown below the row](assets/releases/v0.6.12/session-titles.png)

A Claude Code session now shows its own title in its row: the one you gave it with `/rename`, else the one Claude Code wrote itself. This works in the web dashboard, the macOS app, the VS Code extension, the Claude Code panel and in notifications. The branch and the session id moved into the tooltip. A session without a title shows its branch, as before.

**Why it matters:** several sessions on one branch no longer look the same.

(#2221, #2210)

#### Quota and balance for more providers
![The Irrlicht dashboard with sample data: quota bars for a GitHub Copilot plan and a MiniMax plan, and the prepaid balance of a DeepSeek and an OpenRouter key](assets/releases/v0.6.12/quota-providers.png)

Four providers join the quota display: the monthly allowance of a GitHub Copilot plan, the 5-hour and weekly quota of a MiniMax coding plan, and the prepaid balance of a DeepSeek or OpenRouter key, shown per key in its own currency. Each one is off until you grant its permission. So far only the Copilot Free plan was checked against a real account. The other Copilot plans, MiniMax, DeepSeek and OpenRouter are built from the providers' documentation or published source code, so please report a number that looks wrong.

**Why it matters:** you see how much is left before an agent stops in the middle of a task.

(#2009, #2010, #2011, #2314, #2316, #2320, #2322)

### Also in this release

**Changed: please read this before you upgrade**
- The daemon only answers to host names it knows. If you open its dashboard from another device by name, set `IRRLICHT_ALLOWED_HOSTS=<name>`; `localhost`, the host in `IRRLICHT_BIND_ADDR` and the computer's IP address work without it (#2302)
- Permission questions can only be answered on the computer that runs the daemon. Other devices still see them (#2302)
- A relay without tokens (`--auth off`, the default) only answers to host names it knows. If you reach it by name, through a container port or a port forward, start it with `--origin-allowlist`, for example `--origin-allowlist relay.local:7839,localhost:7839`. A relay with tokens needs the option only for browsers that open its dashboard under a name other than `localhost` (#2302, #2309)
- Clicking a session to bring its window to the front works only on the computer that runs the daemon (#2309)

**Fixed**
- A session shows `working` as soon as you reply, instead of a few seconds later (#2295)
- A Codex session ends when you quit Codex, instead of staying in the list for about a minute (#2305)
- Codex costs are no longer too high: cached input is priced at the cache rate (#2291)
- A Mistral Vibe 3 session shows `working` while it compacts its context (#2318)
- A Claude Code session no longer counts background tasks as running after you stopped them (#2245)
- A Z.ai session gets its plan quota from the start, not only after a daemon restart (#2235)
- Titles with emoji such as ✅ or ⚡ fit the Claude Code panel (#2281, #2286)
- Price Kimi Code sessions once a price is known: added 2 new aliases synced from codeburn (`k3.1-pro`, `k3.1-pro-highspeed`); both still show $0 because our price source does not list them yet

**Security**
- The daemon logs every answer to a permission question, and the relay logs refused tokens, never the token itself (#2310)
- New security documents: risk assessment, secure defaults, security logging and advisories (#2300)
- Every download now carries the licences of the third-party components in it (#2303)
- Built with Go 1.27.5, which fixes 21 known vulnerabilities in Go's standard library
- Dependency updates: `klauspost/compress`, `golang.org/x/sys`, `golang.org/x/tools`, `minimatch`, `@vscode/test-electron` and npm minor/patch groups (#2254, #2256, #2258, #2288)

**Website**
- irrlicht.io has an imprint and a privacy notice and loads nothing from third parties until you agree. It counts visits with our own collector, which stores nothing on your device and which you can decline (#2301, #2329)

**Docs / Tooling**
- Codex 0.180.0 and Pi 1.12.0 are verified against the recorded scenarios, and a nightly run on our build host checks new agent versions (#2325, #2327, #2321, #2323, #2326)
- The release build works with Xcode 27.3 (#2306)
- `tools/push-attested.sh` runs the checks locally and pushes, and CI skips the macOS jobs those checks cover (#2264, #2272, #2284, #2304, #2307, #2308)
- `pr-merge` holds only suspicious pull requests, reviews the rest, and leaves our own out of the daily pass (#2276, #2319)

### Technical appendix

- `metrics.session_title` in `GET /api/v1/sessions` carries the latest `custom-title` of a Claude Code transcript, else the latest `ai-title`; a custom title wins by kind, not by recency. The title is stored in the ledger, so it survives a daemon restart. A record that carries only a title does not change the session's state (#2221).
- The balance and quota clients share `routedkey`: a key is read only from the settings file that set the route, only while that file still names the provider, and only under a live grant. A key that exists only in the process environment is never read. A prepaid reading has `quota_scope: "api_key"` and a `quota_id` that is an HMAC of the key under a salt drawn at daemon start (#2314, #2316, #2320).
- An OpenRouter key that also spent through the user's own provider key (BYOK) shows no balance. The amount shown is the tightest known of key limit, budget and credits (#2314).
- The Copilot plan comes from `access_type_sku` and `copilot_plan` together, in a closed table; an unknown pair shows nothing. Business and Enterprise plans and any named billable owner are refused. The plan shows only on a session whose transcript proves that Copilot charged for the model in use. The login comes from `gh auth token --hostname github.com` (#2322).
- The host-name policy lives in `core/adapters/outbound/httputil` and is shared by daemon and relay. Ports are not compared, and the Unix socket is unchanged. `POST /api/v1/permissions/answer`, all hook receivers and `POST /api/v1/sessions/{id}/focus` accept local callers only; `GET /api/v1/permissions` stays readable from the network. With `--auth tokens-file` the relay's host-name check does not apply (#2302, #2309).
- The 2 s debounce window of a session that is not `working` ends 2 s after its first event, a pass that read only skipped records leaves no window open on a `waiting` session, and a pass that read a new user message leaves `waiting` at once unless a permission prompt is still open (#2295).
- `Process.ClientPIDs`, declared by codex only, ties a session in Codex's shared app-server to the terminal window that shows it. A session whose turn is still running ends on the first sweep after the turn (#2305).
- The codex parser reads the flat `cached_input_tokens` and keeps the nested field as a fallback. 46 codex goldens change, 44 of them in cost. Costs already added up for a running session are not corrected (#2291).
- A turn that had already ended when its session was first seen is recorded in the state the session settled in; it was always recorded as `ready` (#2292).
- The Vibe parser treats `/compact` as work until Vibe writes that command's receipt (#2318). `agents_killed` ends background launches (#2245, #2184). A route is captured also when a pending PID binds the session (#2235).
- Recording and replay: `of` gained `record check`, `timeline`, `ledger`, `shape`, `probe` and `explain`, and `--record` writes a per-pass decision trace (#2246, #2247, #2248, #2249, #2250, #2251, #2253). Agent versions are installed in isolation and checked nightly (#2231, #2268, #2270, #2271, #2289, #2299, #2312). New Vibe 3 recordings (#2190, #2287, #2315), and codex and pi scenarios that stay green on the latest versions (#2233, #2290, #2293, #2298, #2324).
- Local checks and CI: gates whose exact inputs already passed are skipped, mutation suites run nightly on the build host, and several timing-dependent tests now wait for the condition itself (#2236, #2257, #2262, #2263, #2265, #2266, #2269, #2274, #2279, #2280, #2282, #2283, #2285, #2294, #2296, #2297, #2311, #2313, #2317). Skill and process documents (#2244, #2275, #2277, #2278).
- `codex-auto-review`, `glm-5.2` and `glm-5.3` have new targets in codeburn's alias list. They are not taken over in this release.

## [0.6.11] — 2026-12-17

### Kiro IDE joins the watched agents, Vibe 3.x is understood, and long sessions survive rolling transcripts

### Also in this release

**Added**
- Observe Kiro IDE sessions in Kiro's V3 session store, which Kiro IDE 1.x and kiro-cli 3.x now share (#2194)
- Discover and parse Mistral Vibe 3.x unified sessions, and accept the session-folder `transcript_path` in the Vibe hook receiver (#2193, #2195)
- Follow one session across rolling transcript segments instead of losing it when the file rolls (#2191)
- Map Mistral Vibe hooks to `report-state` in the vm-pool example (#2170)
- Publish the VS Code extension to the Marketplace and Open VSX as part of the release (#2213)
- Price DeepSeek V4.1 Flash sessions correctly: added 2 new aliases synced from codeburn (`deepseek-v4.1-flash`, `deepseek/deepseek-v4.1-flash`)

**Fixed**
- Kiro IDE now reports `waiting` while it asks you to approve a tool call (#513, #2198)
- A session leaves `waiting` on the pass that reads the answer to its prompt, instead of one sweep later (#2205, #2206)
- Negated, quoted and list-item text no longer counts as a "waiting" cue (#2211, #2215)
- Running background subagents are no longer reaped as finished (#2184, #2214)
- The vm-pool example reads Apple container's run state from `.status.state` (#2183)

**Security / Dependencies**
- Bump `golang.org/x/net` to v0.64.0 for GO-2026-7051 and GO-2026-7052 (#2216)
- Routine dependency bumps: Sparkle, `modernc.org/sqlite`, `klauspost/compress`, `ws`, `@types/node` and npm minor/patch groups (#2212, #2207, #2185, #2177, #2218, #2208, #2186, #2179, #2178)

**Docs / Tooling**
- `pr-merge` merges a PR whose only red checks are advisory, and exits 0 only when a PR needs the LLM review (#2203, #2209)
- `preflight` skips the Swift test half on a Mac without XCTest but keeps the build (#2202)
- Replay: a `mistral-vibe-v3` column with a Vibe 3.x driver, the 2-1 recording, nine Vibe 3.1.5 recordings, the slash step, and sidecar replay across rolling segments (#2190, #2197, #2200, #2201, #2204)
- Onboarding factory: every onboarding run leaves a durable run bundle, `resolve_cli_version` refuses values that are not versions and releases take sources and verified versions through `of`, and the Swift mutation fixtures skip themselves on a Mac without XCTest (#2228, #2241, #2242, #2243)

### Technical appendix

- `kiroide` adapter reads Kiro's V3 store at `~/.kiro/sessions/<hash>/sess_*`; a lease with clientName `kiro-ide` identifies the IDE, and an approval wait is a `pending_interaction` row (#2194, #2198).
- The session pipeline follows a session across rolling transcript segments, and replay reconstructs sessions from rolling segments through the sidecar (#2191, #2200).
- Vibe 3.x discovery and parsing live in the vibe adapter; the hook receiver accepts the session-folder form of `transcript_path` (#2193, #2195).
- The exit lag from the #1366 dwell is fixed by #2206 (#2205); the waiting-cue veto is in the session package (#2215).
- Background-subagent reaping is fixed in the daemon (#2214). `core/pkg/capacity/aliases.go` gains two DeepSeek entries whose canonical `deepseek-flash` is present in LiteLLM's table (checked against the local capacity cache).
- Every other entry above is a dependency bump or tooling change with no runtime effect on session monitoring.

## [0.6.10] — 2026-11-24

### Irrlicht in three new places: a VS Code extension, a panel inside Claude Code, and a Herdr.app mod

### Highlights

#### Agent state in VS Code
![VS Code with the Irrlicht dashboard in the side bar, an Agent Terminals list, and an orange frame around the terminal of an agent that waits for an answer](assets/releases/v0.6.10/vscode-extension.png)

A new VS Code extension hosts the Irrlicht dashboard in a panel, counts sessions by state in the status bar, and frames the terminal of each agent in its state colour: purple while it works, orange while it waits for you, green when it is done. The Agent Terminals view lists every terminal that runs an agent, and a click brings that terminal to the front. Install it from this release's `irrlicht-vscode-0.6.10.vsix` with `code --install-extension`.

**Why it matters:** you see which agent needs you, and in which terminal, without leaving the editor.

(#2169, #350, #2175)

#### An Irrlicht panel inside Claude Code
![Illustration, not a screenshot: the Irrlicht panel beside a Claude Code chat, drawn with the sample data from the panel's README — Claude Max quota bars, sessions grouped by project with "← here" on the current one, and the trailing 24-hour spend](assets/releases/v0.6.10/claude-code-panel.png)

A read-only Claude Code mod shows Irrlicht's view beside the chat: the quota of the account this session bills against, every session from every agent grouped by project with `← here` on your own, and the spend of the last 24 hours. Press a session for its state, cost and the question it waits on. Install it with `/plugin install irrlicht-panel --marketplace ingo-eichhorst/Irrlicht` and open it with `/irrlicht`.

**Why it matters:** in a full-screen terminal or over SSH, where the menu bar is out of sight, you still see what your other agents are doing.

(#2144, #2139)

#### Context load in Herdr.app
![The Irrlicht mod in Herdr.app: agents grouped by project, each with its state icon, model and a context bar](assets/releases/v0.6.10/herdr-mod.png)

A Herdr.app mod lists Herdr's agents grouped by their Irrlicht project, each with its state icon, model and a context bar in Irrlicht's pressure colours. A click focuses the agent's pane. Irrlicht also answers Herdr's `usage` plugin action with the pane's tokens and cost, and leaves a number empty, with the reason, when it cannot vouch for it rather than reporting zero.

**Why it matters:** Herdr users see which agent is close to its context limit, and Herdr's usage view gets Irrlicht's per-session numbers.

(#2159, #2146, #2160, #2061)

### Also in this release

**Added**
- Worker-list orchestrators: a worker pool described by one JSON status file shows next to Gas Town in the dashboard and the menu bar app, with a group per pool and team, every free and busy worker, and stale and failed tags (#2152, #2148).
- Orchestrator workers without a session show as muted rows, and session rows show the worker's name and work item (#2150, #2140).
- A worker can report that its agent waits for a person: the row turns orange and you get the same notification as for a waiting session (#2164, #2145).
- A Claude Code session that runs in a container and reaches you through a relay shows in its worker's row instead of a separate project group (#2153, #2149).
- `examples/vm-pool`: a reference kit that runs one agent per container or micro-VM and shows them through the worker list, with no transcript leaving the guest (#2168, #2145).
- Z.ai GLM Coding Plan quota on Claude Code sessions routed to `api.z.ai`, behind a new "Read Z.ai coding plan quota" permission. Irrlicht now reads `ANTHROPIC_BASE_URL` from Claude Code's settings files, not only from the process environment (#2161, #2010).
- Mistral Vibe plan usage in the quota chip, read from your Chrome session on macOS behind a new permission that grant-all mode never grants on your behalf (#2162, #2012).
- Settings: choose which quota accounts are shown, in the macOS app and the web dashboard. A hidden account is still monitored (#2172, #2163).

**Fixed**
- Claude Code: a session whose turn has finished now stays ready. Before, it turned to waiting about a minute later, when Claude Code sent its idle notification (#2180, #2176).
- Mistral Vibe 2.21.0 and later: Irrlicht installs the `post_agent` hook and removes the experimental-hooks flag those versions no longer need. Vibe 3.x keeps sessions in a new layout that Irrlicht does not read yet (#2173, #2171).
- macOS: far fewer keychain prompts for the relay token. Opening Settings no longer rewrites the token and reconnects the relay (#2167).
- Daemon: two sessions that have no PID yet are no longer treated as duplicates of each other, so neither gets deleted (#2158, #2157).
- Web dashboard and onboarding viewer: a failed background request is now logged to the console instead of being dropped silently (#2151, #2147).

**Security**
- The WebSocket library (`gorilla/websocket`) now makes its frame mask keys with a cryptographic random generator. v1.5.3 used `math/rand` (GO-2026-6278) (#2181).
- Release binaries are built with Go 1.26.11. `govulncheck` finds no Go standard-library advisory in `core` with it, against 48 with Go 1.26.0.

**Changed / Docs / Distribution**
- Releases now ship the VS Code extension as `irrlicht-vscode-<version>.vsix`, listed in `checksums.sha256` (#2169).
- Docs: a new Worker List page, the Mistral Vibe consent row on the adapters page, and the hidden-accounts setting under tips and tricks (#2152, #2164, #2162, #2172). The Claude support page now records that the Claude Code adapter already picks up Cowork's local desktop sessions (#971).
- Dependencies: jsdom 31.0.x and vitest in the four web suites; klauspost/compress, golang.org/x/sys, modernc.org/sqlite and golang.org/x/tools in `core` (#2141, #2142, #2143, #2154, #2155, #2156, #2165).

**Contributor tooling**
- `/ir:test-mac` signs dev builds with the Developer ID identity, so a dev build reads the relay token without a prompt and shares TCC grants with the release (#2166).
- macOS tests run against an in-memory keychain and never reach the running daemon (#2167).
- Swift CI and preflight resolve packages with `--force-resolved-versions` (#2151).

### Technical appendix

- **VS Code extension (#2169, closes #350, fixes #2175).** `platforms/vscode/` hosts the dashboard in a webview panel and an activity-bar view, shows per-state counts in the status bar (error only when non-zero) and reconnects when the daemon goes away. The terminal frame writes colour keys into `workbench.colorCustomizations` in the workspace settings, as Peacock does, because the extension API cannot colour one terminal. The panel and the editor area are framed independently; within one area the most urgent state wins (error > waiting > working > ready, `URGENCY` in `terminalFrame.ts`), since VS Code exposes no split or visibility information for panel terminals. With two or more editor groups only the tab top edges are coloured (`tab.activeBorderTop` / `tab.unfocusedActiveBorderTop`), with an `editor.border` fallback on the modern layout before 1.147. `src/terminalLocator.ts` places same-named terminals by identity (tab activation, tab and terminal appearing together, an editor moved between groups). The user's values for the touched keys are restored when no area shows an agent terminal or `irrlicht.terminalFrame` is `off`. Pairing a terminal with a session needs the daemon's Terminal focus → Capture terminal identity permission. `tools/build-release.sh` builds the `.vsix` from a staged copy (`npm ci --ignore-scripts`, version stamped from `version.json`) and adds it to `checksums.sha256`; `--vsix-only` builds just the extension. The vitest suite is in `web-test.yml`; `npm run test:e2e` is a local smoke test only.
- **Claude Code panel (#2144, closes #2139).** A Claude Code mod in `platforms/claude-code/`, listed in a repo-root `.claude-plugin/marketplace.json`. It polls `GET /api/v1/sessions` every 3 s only while the pane is shown, with at most one request outstanding, and resolves the daemon address like `daemonaddr.ClientURL` (`IRRLICHT_BIND_ADDR`, the addr file, then `:7837`). The quota bucket rule and bar colours are ported from the dashboard and checked by `lib/quota.parity.test.js` against `platforms/web/quotaChips.js`. `← here` is drawn only on an exact session-id match. The pane opens by itself only where it docks as a sidebar; the `autoOpen` option turns that off, and `/irrlicht` opens it anywhere. New preflight gate `web: Claude Code panel`, also triggered by `platforms/web/*.js` because of the parity test.
- **Herdr.app mod (#2159, closes #2146).** `platforms/herdr/mods/irrlicht/` is read-only: one `GET /api/v1/sessions` every 3 s, redrawing only when something drawn changed. `lib/` holds every decision and imports nothing from Herdr; `main.js` only reads Herdr, runs the timer and draws. 250 vitest tests, wired into `web-test.yml`, preflight (`web: Herdr mod`), dependabot and `security-scan.sh`. `herdr-app check` validates `main.js` locally (not in CI).
- **Herdr usage action and cost provenance (#2160, closes #2061).** `SessionMetrics` gains `pricing_source` (`litellm@<table date>`, `provider-reported`, or both), `unpriced_models`, `tokens_unobserved` (persisted in the ledger as `provider_cost_seen`, no schema bump) and `usage_coverage`, declared beside each parser on `agent.Agent.Usage` (claudecode, pi, aider, junie, opencode 2.x store path; every other adapter is undeclared and reads null). No existing value changes. `irrlicht-ls --herdr-usage` answers herdr's `usage` action for `HERDR_PANE_ID` with a schema-1 document: one entry per root session, subagents under `subagents[]` (removed ones from `?include=finished_subagents`), and every number Irrlicht cannot vouch for set to `null` with its path under `unavailable`. Any failure gives a non-zero exit, one stderr line and empty stdout. The plugin package is `platforms/herdr/irrlicht-usage/` (herdr ≥ 0.8.0, macOS). Known gap, seen in QA: a daemon restart can drop the last Claude Code request from a session's totals.
- **Worker-list orchestrator (#2152, closes #2148).** New `core/adapters/inbound/orchestrators/workerlist`: schema v1 decode and validation, fsnotify on the file's directory plus a 30 s re-read, and keep-last-good marked `unreadable` on a bad document. New `workerlist/state` observe permission; the file location is `IRRLICHT_WORKERLIST_FILE`. `BuildDashboard` takes several orchestrators and builds one top-level group per running one; a session goes to the first that claims it. Stale (a busy slot whose heartbeat or team update is older than three heartbeat intervals) and `failed · exit N` (the last completed run exited non-zero) tags on worker rows in both clients. Committed mutation fixture `tools/lib/workerlist-mutations_test.sh`.
- **Free workers (#2150, closes #2140).** `AgentGroup.unattached_workers` lists named codebase workers no session is attached to, with `role`, `icon`, `description`, `worker_name`, `worker_id` and `worker_state`. They never enter `agents`, so an older macOS app still decodes the payload. A rig with only free workers keeps its sub-group, and a running Gas Town whose polecats are all free now returns its group. Crew workers qualify too (a deviation from triage, pinned by `TestBuildDashboard_UnattachedStaleCrewFollowsTheRule`). Web session rows show worker name and work item beside the role badge.
- **Waiting workers (#2164, closes #2145).** A worker-list slot gains an optional `state`, whose only legal value is `"waiting"` and which requires `busy: true`; anything else makes the document unreadable. `OrchestratorMonitor` now broadcasts a payload-less `orchestrator_updated` when a snapshot changes what the dashboard shows; the relay forwarder drops it. Web and macOS notify on each edge into waiting ("Worker waiting for input", `team · worker`), silently on first sighting and for a worker joined by a relayed session. Phone push is excluded. On macOS every hydrate installs groups through `installLocalGroups`, and a late older response is dropped.
- **Relayed session in its worker's row (#2153, closes #2149).** Both clients join a relayed container session to the orchestrator worker named by the forwarding daemon's label. Web: `joinRelayWorkers` in `relayRows.js` builds the displayed tree without writing it back; `adoptLocalTree` keeps relay rows across local-tree replacement; `dropSourceRows` removes a closed relay's rows. macOS: `relayWorkerJoins()` and `placingRelayJoins` in `recomposeApiGroups`.
- **vm-pool example (#2168, part of #2145).** `examples/vm-pool/pool.sh` (bash 3.2: `run`, `answer`, `supervise`, `status`, `rm`, `down`) turns four one-line files per task into a worker-list v1 document; `guest/` carries `report-state`, `entrypoint`, a `stub-agent` that runs without credentials, and Claude Code hook settings that map permission prompts to waiting. Docker backend tested by `tools/lib/vm-pool_test.sh` through the daemon's own worker-list parser; Apple's `container` backend has not been run against the real CLI.
- **Z.ai GLM Coding Plan (#2161, part of #2010).** `processlifecycle.ObserveClaudeCodeRoute` resolves `ANTHROPIC_BASE_URL` for claude-code sessions from Claude Code's settings layers (managed, `--settings` on argv, local, project, user honouring the session's `CLAUDE_CONFIG_DIR`, then the process env); an unreadable layer stops the walk and makes the route `unreadable`. `RouteObservation` records `Source` (`settings:<layer>`) and `SettingsFile`. `zaiaccountapi` calls `GET https://api.z.ai/api/monitor/usage/quota/limit` through the `accountquota` transport with an allowlist decode (5h and 1w windows; no `level` means no coding plan). `ZaiAccountSweeper` binds only sessions whose route host is exactly `api.z.ai`, reads the key only from that settings file (`ANTHROPIC_AUTH_TOKEN`, else `ANTHROPIC_API_KEY`) behind the new `zai-account-api` permission, and keys the poll by an HMAC of the key under a per-daemon salt. New `ProviderZai`; `replaydata/providers/zai/` with live-verified `billing_mode` and `quota_windows`.
- **Mistral Vibe plan usage (#2162, part of #2012).** New `core/adapters/outbound/chromecookies/` (Google Chrome on macOS only: resolves the last-used profile from `Local State`, opens `Cookies` read-only through `sqlitero`, selects only the named hosts and cookies) and `core/adapters/outbound/mistralvibe/` (CodexBar's `billing.vibeUsage` URL, `csrftoken` + `ory_session_*`, three-field allowlist parser). `AuthMethod.CompanionHeader` lets a credential carry a second secret under a reviewed header (`X-CSRFToken`). New `ProviderMistral`. The `mistral-vibe-browser-session` permission sets the new `RequiresExplicitGrant`, so `IRRLICHT_PERMISSION_MODE=grant-all` leaves it pending. Mistral names no account in its answer, so the account link is recorded as user-asserted (`AttributionEvidence: "user-asserted"`). The maintainer's live acceptance against a real Chrome profile has not run yet.
- **Hidden quota accounts (#2172, closes #2163).** One key, `hiddenQuotaAccounts`, in macOS `UserDefaults` and web `localStorage`: a JSON object mapping each hidden bucket key (`<provider>|<ref>` or `<provider>|unconfirmed`) to the tier label shown when it was hidden. The filter runs after bucketing and, in the menu bar, before Auto picks a provider (`HiddenQuotaAccounts.visible`; web `visibleChips`). A provider whose accounts are all hidden draws no chip and no menu-bar slot. With nothing stored, both clients behave as before.
- **Vibe 2.21.0+ hooks (#2173, refs #2171).** Two `agent.HookVariant`s on the existing managed file: legacy `[2.19.1, 2.21.0)` writes `post_agent_turn` plus `enable_experimental_hooks = true` as before; current `[2.21.0, ∞)` writes `type = "post_agent"` and deletes a top-level `enable_experimental_hooks` line. The installed version is read from the uv tool's `mistral_vibe-<v>.dist-info` folder name, running nothing. `hooktoml` gains `DeleteTopLevelKeyIfPresent` and `HasTopLevelKey`. The receiver dispatches `post_agent` like `post_agent_turn`. Live-fire: 2.21.0 delivered end to end. 3.1.4 fires the hook, but its `transcript_path` points at `logs/session/unified/<uuid>`, which the receiver rejects (`wrong_suffix`) and the transcript source cannot see; `TestPostAgentHook_A3xSessionDirectoryIsRefusedNotDispatched` locks that until #2171 lands.
- **Keychain prompts (#2167).** `KeychainStore` forwards to a `KeychainSecrets` store on a `KeychainBackend`; under XCTest (`AppHome.isRunningTests`) it is an in-memory backend that never calls Security. Settings commits the token through `commitRelayToken`, which writes only when the trimmed draft differs from the stored token; before, loading the token into the field counted as an edit, so every open rewrote the item, reconnected the relay and re-PUT the daemon config. Under XCTest `ActivationClient.endpoint` is nil, so a Settings render test cannot reach a daemon either. The coordinator's log evidence showed every prompt that day came from `xctest`, which also PUT publish settings to the production daemon and could `pkill irrlichd` from `DaemonManager.start()`.
- **test-mac signing (#2166).** `test-mac.sh` resolves the signing identity before touching anything: `IRRLICHT_DEV_SIGN_IDENTITY`, the first `Developer ID Application:` identity, `"Irrlicht Dev"`, then ad-hoc, with `--timestamp=none`. A bundle counts as an untouched release only with a Developer ID signature and a `CFBundleShortVersionString` other than `dev`; the `dev` stamp is now the first write into the bundle.
- **PID-0 dedupe (#2158, closes #2157).** `isDedupDeleteCandidate` returns false for `pid <= 0`, so the periodic same-PID sweep (#1993) no longer deletes all but one of several root sessions still at PID 0. The other two same-PID paths already returned early for `pid <= 0`. Both tests were seen red on the unfixed code.
- **Sonar (#2151, refs #2147).** Clears the 40 in-scope BUG/VULNERABILITY findings: 36 × `javascript:S9383` (every fire-and-forget promise ends in a labelled `.catch`), 1 × `githubactions:S7694` (`--force-resolved-versions` on the Swift build and test steps, mirrored in preflight) and 3 × `shell:S5332` (`# NOSONAR` on loopback fixtures).
- **idle_prompt (#2180, closes #2176).** The `idle_prompt` rule in `stateRules` now also requires `m.IsWaitingForUserInput()`. Claude Code fires `Notification/idle_prompt` about 60 s after every turn end, so #1173's ready → waiting promotion made every idle session read waiting. The hook now only adds hook-tier provenance (`decided_by_rule: idle_prompt`) to a turn that already reads waiting; the hold, its timeout and the `hasPendingIdlePrompt` skip are unchanged. Seen red first: `TestClassify_IdlePromptDoesNotPromoteStatementTurnToWaiting` and `TestSessionDetector_IdlePromptHook_KeepsFinishedStatementTurnReady`.
- **gorilla/websocket (#2181).** Pinned to upstream `d67f41855da4` (`v1.5.4-0.20240701034025-d67f41855da4`) in `core`, `tools/wsload` and `tools/elfdans-drive`: no tagged release carries the fix, and GHSA-w67g-5rqw-f597 lists 1.5.3 as patched although its `newMaskKey` calls `rand.Uint32()` from `math/rand`. Also picked up from upstream: `Upgrader` answers a request without `Upgrade: websocket` with 426 instead of 400 and hijacks through `http.NewResponseController`; subprotocols are chosen in client order (Irrlicht sets none); SOCKS proxies go through `golang.org/x/net/proxy`. `tools/elfdans-drive` and `tools/wsload` move to `go 1.26.0` because `golang.org/x/net` v0.63.0 requires it.
- **Go toolchain.** The release is built with `GOTOOLCHAIN=go1.26.11`; `go.mod` still declares `go 1.26.0`. `govulncheck -format json ./...` in `core` reports 0 standard-library findings with go1.26.11 and 48 with go1.26.0.
- **Alias sync.** No change. Upstream codeburn still re-points five canonicals, left for maintainer review: `codex-auto-review` → `gpt-5.6-luna`, and the four GLM spellings → `z-ai/glm-5.2` / `z-ai/glm-5.3`.

## [0.6.9] — 2026-11-10

### One quota chip per subscription again

### Also in this release

**Fixed**
- Quota chips: sessions whose account is not confirmed share one chip per provider again. In v0.6.8, every such session got a chip of its own, so several Claude Code sessions on one subscription showed several Anthropic chips with slightly different numbers, and N Muse sessions showed N identical Meta chips. Confirmed accounts keep their own chips. For one chip per Claude Code account, grant Settings → Review agent permissions → "Claude Code account" (#2136, #2137).

**Changed / Docs / Distribution**
- Docs: a full documentation sweep, which corrected these pages. The OpenCode 2.x adapter is now listed as `stable`, the stage it earned in v0.6.8 (#2130); 1.x stays `alpha`.
  - The state-machine and event references: three turn-end signals, how ESC ends a turn, and when `presession_removed` fires.
  - The API reference: the dashboard and history fields, task-estimate risk and confidence, and the relay publish status.
  - The LAN recipe in the configuration page.
  - Copilot's hooks permission.
  - `irrlicht-ls` after a Homebrew or DMG install.
  - `SECURITY.md`, which now says that relay publishing sends session state, including short transcript excerpts, to the relay you run.
- Releases build unattended on the factory build host. The release keychain is unlocked from a mode-600 password file and locked again afterwards, and the Swift release build uses its own scratch directory (#2135).

**Contributor tooling**
- Tests: the two child-sweep tests no longer flake on a parent reaped early (#2134).

### Technical appendix

- **Quota buckets (#2136, PR #2137).** Both clients key a chip by `<provider>|<account ref>`. An unconfirmed snapshot now keys as `<provider>|unconfirmed` instead of `<provider>|session:<id>`: `bucketChips` in `platforms/web/quotaChips.js` and `RateLimitInfo.accountBucketKey(adapter:)` in the macOS app (popover and menu bar). Inside the bucket the existing precedence picks the reading: subscription beats usage, fresh beats stale, newest `sampled_at` wins. This revises #2095's D3 for unconfirmed snapshots only; a confirmed account never merges with the unconfirmed bucket or with another account. With two accounts and no consent, the unconfirmed chip can alternate between them, as every chip did before #2095.
  - Claude Code sessions are unconfirmed while the `claude-code-account` consent is pending, which a newly declared permission is after an upgrade. They are also unconfirmed when they were already running when the daemon first observed the account.
  - Muse snapshots carry no account ref by design.
  - The tests were committed first and seen red on main: 4 web tests (local and CI) and 4 Swift tests (CI run 42720840632).
- **Unattended release (PR #2135).** `tools/release-keychain.sh` reads the lock state with `SecKeychainGetStatus`, not `security show-keychain-info`, which can wait on an unlock dialog in a UI session. It runs `security unlock-keychain` in a forked, `setsid` child with the password file as stdin, because with a controlling terminal `security` reads the terminal and ignores stdin. The file is refused if it is a symlink, owned by another user, or readable by group or others. `tools/build-release.sh` unlocks before the build when `RELEASE_KEYCHAIN_PASSWORD_FILE` is set, and relocks on exit only if it unlocked. Every `swift build` uses `--scratch-path .build/swift`. `tools/lib/release-keychain_test.sh` runs 14 cases on a throwaway keychain, including a terminal case and a naive-unlock control, under a 180 s watchdog.
- **Test flake (PR #2134).** `UpdatedAt` is truncated to whole seconds, and the tests' ready TTL was 1 s, so the sweep could reap a parent before the test looked at it. The tests now use a one-minute TTL and poll to a deadline instead of sleeping.
- **Alias sync.** No change. Upstream codeburn still re-points five canonicals, left for maintainer review: `codex-auto-review` → `gpt-5.6-luna`, and the four GLM spellings → `z-ai/glm-5.2` / `z-ai/glm-5.3`.

## [0.6.8] — 2026-11-09

### OpenCode 2.x sessions show up, and quota chips split by account

### Also in this release

**Added**
- OpenCode 2.x support. Sessions from the 2.x terminal client show up, and so do sessions from the 2.x service's API, desktop app and web app, which have no client process. With hooks granted, Irrlicht installs a 2.x plugin, so waiting and turn end are detected. Upgrading to 2.x with `brew upgrade` no longer leaves a broken 1.x plugin or a ghost row (#2104; #2105–#2108 in PRs #2112, #2113, #2114, #2115).
- One quota chip per account. Claude Code and Codex sessions are now bound to the account they were confirmed against. The web dashboard, the macOS popover and the menu bar show one chip per account, instead of one chip per provider that alternated between accounts (#2095, #2097).

**Fixed**
- A turn that a hook ended no longer flips back to working for a moment when the agent's own turn-end record arrives (#2120).
- Settings → Review agent permissions can always be closed, even when one permission keeps failing to apply. Hermes' stock `config.yaml` is accepted (#2123, #2124). Thanks @dernerl.
- Linux: while a permission is pending, the consent wizard's detection walks `/proc` once per pass instead of once per adapter (#2119). Thanks @arnepluhar.
- macOS: a folder created while the daemon runs is always watched; a kqueue race could leave it unwatched (#2098, #2101).

**Security**
- `golang.org/x/net` 0.62.0, which fixes two HTML-parser advisories, GO-2026-6860 and GO-2026-6866 (#2132).

**Changed / Docs / Distribution**
- Docs: OpenCode 2.x in the monitoring-surface reference and on the adapters page (#2116); `/ir:agent-releases` tracks OpenCode 2.x releases (#2111).
- Releases can be built on a Mac with only the Command Line Tools (#2131).
- Dependencies: `modernc.org/sqlite`, `undici`, and the Go and npm minor/patch groups (#2091, #2102, #2121, #2122, #2074, #2103, #2126).

**Contributor tooling**
- `/ir:pr-merge`: a gated review-and-merge pass over open PRs, built on a read-only classifier, `tools/pr-merge-candidates.sh` (#2128, #2129).
- Gate scripts find tools installed with `go install` when `GOBIN` is not on `PATH` (#2099, #2100).
- Tests: fake agent processes outlive their start on ubuntu-26.04 runners (#2125).

### Technical appendix

- **2.x upgrade is harmless (#2105, PR #2112).** `agent.VersionGate` gains an exclusive ceiling `Max`. opencode's 1.x hook declares `[1.14.50, 2.0.0)`. On a version at or above the ceiling, the permission's own sentinel-checked `Uninstall` removes the 1.x plugin an earlier install left. The 1.x store reader checks `sqlite_master` for `session_v2` before every scan and stands down on a 2.x store. `Process.SessionHostArgv: IsServiceArgv` keeps the `opencode serve --service` process from minting a ghost row.
- **2.x store reader (#2106, PR #2113).** `StorePath()` resolves the store as 2.1.4 does: `$OPENCODE_DB`, then `$XDG_DATA_HOME/opencode/opencode.db`, then `~/.local/share/opencode/opencode.db`. Each scan picks its reader by schema. The 2.x reader follows `session_v2` and `session_message` with a `(time_updated, id)` cursor. An `idle` row ends the turn, `failed` adds a `SessionError`, and `parent_id` becomes `ParentSessionID`.
- **Sessions no client runs (#2107, PR #2114).** API, desktop and web sessions live inside the one service process. They are admitted on live activity while a service is up and no client owns the directory, and they bind to the service through `SharedPIDOwner`, only while their `session_v2` row is live. An idle hosted session ends on the ready TTL, and a service-bound root captures no launcher.
- **2.x hook plugin (#2108, PR #2115).** `ManagedUserFile.Variants` declares one artifact per upstream major, and the installed version selects it. The 1.x variant `[1.14.50, 2.0.0)` is the old `plugin.js`, byte for byte. The 2.x variant `[2.1.4, 3.0.0)` is `plugin_v2.js`, which forwards `permission.asked`, `permission.replied` and `session.execution.{succeeded,failed,interrupted}` through the same address-free beacon. The repair loop rewrites a 1.x file under a 2.x opencode in place within one pass.
- **Hook-ended turn tail (#2109 P5-0, PR #2120).** `forceReadyToWorkingIfActive` skips the forced ready → working when `IsHookTurnTail` holds: a hook's turn-done verdict decided the current ready, no user turn has started since (`SessionMetrics.UserTurns`), and the metrics still read done with no background process. The replay sidecar calls the same predicate. The marker is in memory only, so after a restart the force runs as before.
- **OpenCode 2.x onboarding (#2109; PRs #2117, #2127, #2130).** The `opencode-v2` replay column has 30 recorded cells, 2 blocked, 4 unobservable, 3 n/a and 2 unknown. `of status --summary` shows claimed `stable` = earned `stable`, core 12/12. The 2.x reader now folds `todowrite` tool calls into the session's task list.
- **Accounts (#2095, PR #2097).** `AccountBinding` binds a session only if its home's account was observed unchanged at or before the session's start, and a change while it runs clears the binding for good. `AccountBinder` stamps `metrics.rate_limit.confirmed_account_ref`. Claude Code reads only `oauthAccount.accountUuid` and `organizationType` from `.claude.json`, behind its own `claude-code-account` consent row. Codex reads `tokens.account_id` from the session's own `auth.json`, only in `chatgpt` mode. Clients bucket chips by `<provider>|<ref>`, and every unconfirmed session gets its own chip. The menu bar shows the most constrained account for the selected provider. The pi/opencode `auth.json` reads behind quota inheritance now require that adapter's observe consent.
- **Review wizard (#2123, PR #2124).** The wizard closes even when an effect keeps failing. `hookyaml` accepts block sequences at column 0, as Hermes writes them under `toolsets:`.
- **Linux detection pass (PR #2119).** One `/proc` walk per detection pass is shared by every `HasLiveProcess` call, instead of one walk per call.
- **fswatcher (#2098, PR #2101).** A directory created at runtime is re-armed after 100 ms against the kqueue `Add` downgrade race (fsnotify#783), which could drop its `NOTE_WRITE` for good.
- **Release tooling (PR #2131).** Where Xcode's XCBuild is missing, `tools/build-release.sh` builds the Swift app once per arch and joins the two with `lipo`, then drops the toolchain rpath. It checks the Swift build's exit status: before, main's script exited 0 on a Command-Line-Tools host and shipped an x86_64-only app. It asserts the app and Sparkle are universal and fresh. A signing preflight signs a probe before the build, and `NOTARYTOOL_KEYCHAIN` names the keychain that holds the notarytool profile. This release was built that way, on the factory build host.
- **Security gate (PR #2132).** `tools/security-scan.sh` failed on two counts. First, govulncheck found GO-2026-6860 and GO-2026-6866 in `golang.org/x/net` v0.61.0, which `core` calls; `core/go.mod` now requires v0.62.0. Second, gosec v2.30.0 adds taint-analysis rules and flagged 14 G703 sites and 1 G704 site in files unchanged since v0.6.7. Each site was read: its path comes from operator flags, the environment, the executable's location, `$HOME` or the repo root, and the one HTTP call goes to the local daemon. Each is annotated `#nosec <rule> -- <reason>`.
- **Alias sync.** No change. Upstream codeburn still re-points five canonicals, left for maintainer review: `codex-auto-review` → `gpt-5.6-luna` and the four GLM spellings → `z-ai/glm-5.2` / `z-ai/glm-5.3`. `kimi-code` and `kimi-for-coding` keep their LOCAL_OVERRIDE (upstream: `kimi-k2.7-code`, not in the LiteLLM snapshot). `gpt-4.1` is skipped as a self-mapping.

## [0.6.7] — 2026-10-11

### Every codex session on codex's shared background process shows up, and a chip flags agents that sound unsure

### Highlights

#### Every codex session shows up
![Before: one codex row in ai-developer-cards; after: all three](assets/releases/v0.6.7/codex-shared-daemon-sessions.png)

Since version 0.162, codex runs all of its terminal sessions inside one shared background process. Irrlicht treated them as duplicates and kept only the newest one. Now each one gets its own row, a session idle when Irrlicht restarts appears right away, and codex's background processes no longer show up as placeholder rows.

**Why it matters:** three codex agents working in one project show as three rows, not one.

(#2077, #2078, #2087, #2088, #2089, #2090)

#### A chip for agents that sound unsure
![Two sessions; the second shows an amber "? 31" chip after its context bar](assets/releases/v0.6.7/execution-confidence-chip.png)

When an agent's recent messages are full of hedging ("I think", "might", "not sure"), its row shows a small "? 31" chip next to the context bar, in the menu bar app and the web dashboard. Hover it for the score and what it measures. Confident sessions show nothing.

**Why it matters:** a session that sounds unsure about its own work is worth checking before you trust its output.

(#737, #2072, #2075, #2076)

#### Join a relay by pasting one URL
![The enrollment URL field with a Join button in Settings](assets/releases/v0.6.7/relay-enrollment-url.png)

Settings → Advanced Settings → Sources has a new enrollment field. Paste the `https://<relay>/enroll/XXXX-XXXX` link that `irrlichtrelay enroll new` prints and press Join. Irrlicht redeems the one-time code, stores the token in the Keychain and starts publishing to that relay.

**Why it matters:** connecting a Mac to a relay no longer means copying a token and a URL by hand.

(#1965, #2071)

### Also in this release

**Added**
- DeepSeek prepaid-balance parsing and the rule for when a credits balance covers a session. These ship as rules and fixtures only, with no live balance poll yet (#2009, #2070)

**Fixed**
- Codex: closing a codex TUI ends its row one to two minutes later, once codex unloads the thread, instead of leaving it until codex's background process exits (#2080, #2087)
- Codex: a long thread that continues in a new rollout file keeps its session and metrics (#2080, #2087)
- Codex: click-to-focus goes to the session's own terminal when it is the only codex TUI in that folder. Several TUIs in one folder keep the previous behaviour (#2083, #2090)
- Muse: concurrent sessions hosted by one `muse serve` process no longer replace each other (#2084, #2085)
- The shared-process ownership check asks about one process instead of scanning every process on the machine (#2079, #2086)
- Pricing: three new model aliases synced from codeburn: Codex Luna Reserve, GPT-5.3 Spark and Kimi Code HighSpeed

**Security**
- Dependencies: `golang.org/x/net` 0.60.0 and the test-only `source-map-js` 1.2.2, clearing five HTTP/2 advisories and one high npm advisory (#2092)

**Changed / Docs**
- codex and pi are now listed at beta maturity (#2068)
- Docs: a Troubleshooting entry for hook POSTs answered with HTTP 403 when Claude Code's sandbox is enabled (#2051, #2069)

### Technical appendix

- **Shared app-server daemon (#2077, PR #2078).** codex ≥0.162 runs every TUI's threads inside one managed app-server daemon, which holds every live rollout open for writing. The transcript-writer probe therefore resolved every codex root to the daemon's PID, and the #169 same-PID supersession deleted all but the newest. codex now declares `codex.OwnsSharedPID` as its `Process.SharedPIDOwner`, the #1989 opt-in dsh already used: an older root keeps the shared PID while the daemon still holds its rollout open. `PIDManager` consults it on the assignment, startup-seed and periodic same-PID paths, behind the consent gate. A root left behind by `/new` is now retired by the periodic sweep after codex unloads the thread, instead of within milliseconds. The unload delay is 60 s by default, read in codex source at rust-v0.162.1 and not observed live.
- **Muse on one `muse serve` (#2084, PR #2085).** `muse serve` holds the `.session.lock` of every session it hosts, so the same supersession hit concurrent Muse roots. `muse.OwnsSharedPID` keeps an older root while `DiscoverPID` still answers that PID for it. A root whose lock is released is retired and recorded as `transcript_removed`.
- **Per-PID writer probe (#2079, PR #2086).** `ProcessObserver.HoldsForWriting(pid, path)` returns held, not held, or could-not-ask, and the three answers stay distinct. On darwin it runs `lsof -a -p <pid> -- <path>`, counted as the `lsof.holds_for_writing` probe kind. `TestMeasureProbeCosts` measured it at a 24.2 ms minimum, against 133.9 ms for the system-wide `lsof.writer` in the same run. On linux it reads `/proc/<pid>/fd` plus fdinfo flags. On other platforms it is always an error, never a false. The codex, dsh and muse `SharedPIDOwner` probes use it, and an lsof that prints no row is classified rather than read as "not held". Mutation fixture: `tools/lib/holds-for-writing-mutations_test.sh`.
- **Released roots end (#2080, PR #2087).** A daemon-hosted root carries the daemon's PID and never sees `process_exited`. The new optional `agent.Process.ReleasedPID` returns true only on a definitive `(false, nil)` from `HoldsForWriting`. `PIDManager.CheckPIDLiveness` asks it once per sweep for every root with a transcript and a live PID. After two consecutive "released" answers it ends the root with its children, recorded as `transcript_removed`; any other answer resets the streak. **Segment rollover:** a paginated codex thread continues in `rollout-<ts>-<thread>_<segment>.jsonl`. For adapters declaring `ReleasedPID`, the detector now follows the session to the newer segment and drops the old tailer, so no probe asks about a segment the daemon released. A unit test proves the release path with a helper process; it was not observed against a live codex TUI. Live, 26 release probes against a live root never ended it. Mutation fixture: `tools/lib/codex-released-root-mutations_test.sh`.
- **App-server placeholders (#2082, PR #2088).** codex declares `Process.ExcludeArgv = IsAppServerArgv`, so the process scanner mints no `proc-<pid>` row for the managed daemon, its pid-update-loop supervisor, or the VS Code extension's app-server. `app-server` given as the value of a value-taking option (`--cd app-server`, `-c app-server`, …) does not match. `isBoundToInfra` exempts adapters declaring `ReleasedPID`, so the #727 infra reaper leaves idle hosted roots alone. Within one cwd, a root bound to an excluded host retires the oldest placeholder first seen before it, or up to 6 s after it, at most one per root. Mutation fixture: `tools/lib/codex-appserver-placeholder-mutations_test.sh`.
- **Idle roots after a restart (#2081, PR #2089).** At daemon start, an idle codex rollout older than two minutes was skipped as an orphan transcript. The #576 stale-transcript rescue reads a cwd from the transcript's last 32 KB, and a codex rollout keeps its cwd only in `session_meta`/`turn_context`. Admission now first asks the adapter's writer probe, behind observe consent and only for adapters declaring a `SharedPIDOwner` (codex, dsh, muse), whether a live process holds the stale transcript open. A held subagent transcript is not admitted. Live A/B under an isolated daemon: idle roots visible after a restart went from 0 on main to 4 with the PR. Mutation fixture: `tools/lib/codex-held-rollout-admission-mutations_test.sh`.
- **Launcher from the lone TUI (#2083, PR #2090).** The new `agent.Process.LauncherPID` hook names the process whose env and tty feed a session's launcher; the session's PID is untouched. `codex.LauncherPID` returns a TUI only when two conditions hold. The bound PID must be a socket-listening codex app-server (`--listen` other than `stdio://` or `off`). And exactly one other codex process must run in the root's cwd with a readable argv. Otherwise it returns 0. On startup backfill, a unique answer replaces a launcher read from a different terminal; an undecided answer keeps what is stored. `IsAppServerArgv` gained the short value options (`-C -m -p -s -i -a`). A thread↔client mapping over the app-server socket was investigated and ruled out: the protocol at rust-v0.162.1 has no method that names a thread's subscribers. Mutation fixture: `tools/lib/codex-tui-launcher-mutations_test.sh`.
- **Execution confidence (#737; PRs #2072, #2075, #2076).** `core/domain/session/execution_confidence.go` is a lexical, deterministic scorer with one tunable lexicon and per-category weights. Asking phrases weigh 0 because they already drive `waiting`. It scores each assistant message's full text at the adapters' existing full-text call sites (`ParsedEvent.Hedge`). The tailer folds samples into a recency-weighted accumulator: half-life of 5 assistant messages, reset on rotation or rewrite, and a keyed re-emitted message counted once (`ParsedEvent.HedgeKey`). The accumulator is persisted in `LedgerState`, which bumps the ledger schema from 7 to 8. `SessionMetrics` gains `execution_confidence` (0–100), `execution_confidence_low` (below 50) and a daemon-composed `execution_confidence_tooltip`. The web and macOS rows render the low verdict as a `? <score>` chip after the context bar, with the tooltip verbatim. On macOS the bar column gives up the chip's width, so the model label keeps its width at 350 pt. Mutation fixture: `tools/lib/execution-confidence-swift-mutations_test.sh`.
- **Relay enrollment field (#1965, PR #2071).** `RelayEnrollmentField` / `RelayEnrollmentClient` redeem a pasted `https://<relay>/enroll/XXXX-XXXX` via `POST /api/v1/enroll/redeem` (#1963). They store the token under the existing `relayToken` Keychain account, set `relayServerURL` to the origin, turn on `publishToRelay` and reconfigure the running daemon live. A bare `XXXX-XXXX` code is redeemed against the configured relay when that is https/wss. A refused Keychain write throws before any setting changes. A redeem is never cancelled when the panel hides, because the relay may already have spent the code. `site/docs/elfdans.html` now leads with enrollment.
- **DeepSeek balance (#2009, PR #2070).** `core/adapters/outbound/deepseekaccountapi` is a reviewed destination (`GET https://api.deepseek.com/user/balance`) with an allowlist parser and redactor. The parser keeps the currency, the total/granted/topped-up amounts and an observed zero. It refuses multi-currency, unlabeled, missing or non-numeric amounts. `session.BalanceCovers` never lets a credits balance cover a BYOK request, an unestablished arrangement, a different provider, or another key or account. It ships with fixtures under `replaydata/providers/deepseek/` and five mutation fixtures. It has no credential resolver, permission or poller yet.
- **Alias sync.** Added three codeburn aliases:
  - `gpt-reserve` → `gpt-5.6-luna`, which is priced;
  - `gpt-5.3-spark` → `gpt-5.3-codex-spark`, not in the LiteLLM snapshot;
  - `kimi-for-coding-highspeed` → `kimi-k2.7-code-highspeed`, not in the LiteLLM snapshot.

  The two unpriced aliases resolve to a zero-value capacity and log on miss. Upstream changed five canonicals that are left for maintainer review: `codex-auto-review` → `gpt-5.6-luna`, which codeburn prices by timestamp, and the four GLM spellings → `z-ai/glm-5.2` / `z-ai/glm-5.3`. Neither GLM target is in the snapshot. Upstream also re-pointed `kimi-code`/`kimi-for-coding` → `kimi-k2.7-code`, which is not in the snapshot, so their LOCAL_OVERRIDEs stay. `gpt-4.1` is skipped as a self-mapping.
- **Onboarding maturity (PR #2068).** codex and pi claim beta: both earn stable on the core-12 floor (`of status --summary`).
- **Sandbox 403 (#2051, PR #2069).** With `sandbox.enabled`, Claude Code routes HTTP hooks through its sandbox network proxy, whose allowlist starts empty, so every hook POST is answered 403 before it reaches `irrlichd`. A new Troubleshooting section documents the `allowedDomains` workaround.
- **Dependency advisories (PR #2092).** The release security gate blocked on `golang.org/x/net` v0.59.0, indirect via `grandcat/zeroconf` in `adapters/outbound/mdns` (GO-2026-6603, -6610, -6611, -6612, -6617; fixed in v0.60.0), and on the dev-only `source-map-js` 1.2.1 in both web trees (GHSA-68fv-2mgg-jv7q; fixed in 1.2.2). The lockfiles were edited by hand because `npm audit fix` on macOS pruned the optional platform bindings that Linux CI's `npm ci` needs.

## [0.6.6] — 2026-09-27

### Your Meta (Muse) subscription joins the quota header, and sessions stop getting stuck in the wrong state

### Highlights

#### Meta quota in the header
![Anthropic and Meta quota chips side by side in the header](assets/releases/v0.6.6/meta-quota-chip.png)

A running Muse session now shows your Meta subscription's 5-hour and 7-day usage as its own chip, next to Anthropic and OpenAI. Up to five subscriptions share the header width instead of pushing each other off the edge.

**Why it matters:** you see every subscription you are burning through in one place, without opening Muse.

Turn it on under Settings → Permissions → "Muse account quota". Granting it reads the Muse credential once, which may show one Keychain prompt; choose "Allow", not "Always Allow".

(#2057, #2058, #2062, #2064, #2063, #2065)

### Also in this release

**Fixed**
- The Muse credential is read once per grant instead of on every quota poll, so macOS no longer shows a Keychain prompt every minute (#2062, #2064)
- A header with three to five subscriptions gives every chip a share of the width; with six or more it shows four chips and a "+N more" pill (#2063, #2065)
- Claude Code: a turn that calls the advisor tool no longer doubles the context size or raises a false pressure alert, and the advisor's tokens now count toward cost (#2052, #2054)
- Claude Code: a session right after `/clear` no longer shows `working` with no activity behind it (#2034, #2037)
- Claude Code: a new session no longer takes over the PID of another live session, a resumed session inherits the PID of the process that resumed it, and a session deleted by mistake comes back on its next hook (#2042, #2044, #2056, #2059, #2060)
- macOS 27: a second click on the menu bar icon closes the panel instead of flashing it closed and open again (#2038, #2040)
- Pricing: 11 new model aliases synced from codeburn (Copilot's Claude 3.5/3.7/Opus 4.1 spellings and the Grok bot and Cursor Grok tiers), and Cursor's Claude 4 Sonnet/Opus aliases priced again after LiteLLM dropped the key they pointed at

**Changed / Docs / Distribution**
- Replay data: a provider domain for the `of` CLI with a manifest and redacted fixtures per billing provider under `replaydata/providers/` (#2008, #2035)
- Billing attribution rules that tell a gateway, an upstream biller and a local runtime apart, with fixtures only and no cloud integration (#2013, #2039)
- Maintainer tooling: `tools/lib/pr-exists.sh` names pushed branches that never got a PR, `ir:fleet` orders tickets by dependency and resolves an absolute repo root, and `ir:exec` bounds its review delegation (#2029, #2043, #2031, #2045, #2046, #2041)
- Tests: the git adapter tests prime the `xcrun` stub first, and `desktopdriver` pins that a missed Stop postcondition still counts as sent (#2048, #2049, #2050)
- `.irrlicht-cowork-probe/` is ignored at every depth (#2053, #2055)

### Technical appendix

- **Meta quota chip (#2057, PR #2058).** `MuseAccountSweeper` (`core/application/services/museaccountsweep.go`) runs a 60-second level-triggered sweep over live Muse sessions, polls Meta's account API through the daemon-wide `AccountPoller` under a session-scoped key, and writes the reading onto the session with `SessionDetector.SetProviderRateLimit`, which only replaces a snapshot stamped with the same provider and skips a reading that differs only in its timestamps. It clears the Meta snapshot while the `muse-account-api/account-api` permission is not granted. A failed poll after an earlier success keeps the last reading stamped with `RetrievalFailure`, so it never passes for current. Cache entries of ended sessions are forgotten. The Meta icon and label are wired into `platforms/web/quotaChips.js` and the macOS `ProviderIconRegistry`.
- **One Keychain read per grant (#2062, PR #2064).** Muse stores its token in the macOS Keychain (`auth.json` `providers.meta.storage: "keychain"`), and every `security find-generic-password` call can raise a dialog. `GrantCredentialCache` (`core/application/services/grantcredential.go`) resolves the credential once per grant, keeps a Keychain failure (`ErrKeychainRead`) until the next grant or restart instead of retrying it every poll, and re-reads once on a 401/403.
- **Header density tiers (#2063, PR #2065).** `QuotaChipLayout.swift` and the web `quotaChipLayout` / `applyStripDensity` pick a tier from the number of providers: 1 regular, 2 compact, 3 tight (flexible bars 24–60 pt), 4–5 dense (bars 6–60 pt, no 5h/7d labels), more than 5 shows four chips plus a fixed-size "+N more" pill. Mutation fixtures live in `tools/lib/quotachiplayout-mutations_test.sh`.
- **Advisor iterations (#2052, PR #2054).** When `usage.iterations` is present, context comes from the last `message` iteration and cost sums every iteration, including the advisor's.
- **No working without evidence (#2034, PR #2037).** `ClassifyStateOnEvidence` discards a `transcript_activity` verdict when the metrics hold no substantive event, which is the shape after `/clear` when the delayed `idle_prompt` hook runs a synthetic pass over zero lines.
- **PID ownership (#2042, #2059; PRs #2044, #2056, #2060).** `isClaimedByOther` no longer discards a stale-mtime metadata entry that names a live, tracked session with `updatedAt`; a retired pre-session hands its live PID to the session that replaced it when discovery finds none; and `cleanupStalePIDHolders` reports the session it replaced, so a hook for that session revives it instead of waiting for a main-transcript write.
- **Status item click (#2038, PR #2040).** On macOS 27 the global mouse-down dismiss monitor also receives clicks on our own `NSStatusItem`; `globalClickShouldDismiss(at:statusButtonRect:)` skips those.
- **Alias sync.** Added 11 codeburn aliases whose canonicals (`claude-3-5-sonnet`, `claude-3-7-sonnet`, `claude-opus-4-1`, `grok-4.6`) are not in the LiteLLM snapshot yet, so they resolve to zero-value capacity and log on miss. The `claude-4-sonnet*` and `claude-4-opus` LOCAL_OVERRIDEs now point at `anthropic.claude-sonnet-4-20250514-v1:0` and `anthropic.claude-opus-4-20250514-v1:0`, because the bare dated keys are gone from the snapshot and the Bedrock keys carry the same list price ($3/$15 and $15/$75 per MTok). Upstream changed its four GLM canonicals to `z-ai/glm-5.2` / `z-ai/glm-5.3`; neither the old nor the new targets are priced, so they are left for maintainer review, and `gpt-4.1` is skipped as a self-mapping.

## [0.6.5] — 2026-09-22

### Quota shows one row per subscription again, DeepSeek Harness joins the supported agents, and a relay you can install with one command

### Also in this release

**Added**
- DeepSeek Harness is a supported agent: its compressed transcripts are read as sessions, with lifecycle replay evidence behind the core states (#1983, #1991, #2000, #2026)
- Relay enrollment codes: `irrlichtrelay enroll new --label <name> --public-url <url>` mints a one-time `/enroll/<code>` link and redeems it through `POST /api/v1/enroll/redeem`. This is the relay side only: the desktop app has no field to paste the link into yet (#1963, #2014)
- A one-command relay installer for Linux with systemd: `curl -fsSL https://irrlicht.io/relay.sh | sh -s -- --domain relay.example.com` (or `--tailscale`, or loopback) verifies the release checksum, writes a hardened unit and issues the first token (#1964, #1990)
- Muse subscription quota read from Meta's account API, behind its own `account-api` consent permission and a reviewed credential, egress and polling contract (#2003, #2019, #2007, #2025)
- Pi keeps the provider it reports on a model change, instead of discarding it (#2017)

**Fixed**
- One subscription no longer shows as two quota providers ("Claude" and "Claude-Code") after an upgrade, and a menu bar quota slot saved under an old key no longer renders empty (#2030, #2032)
- Billing identity comes from session evidence, never from the adapter name, and both clients read identity, units and freshness from the daemon: a Copilot Pro session no longer brands as Anthropic (#1994, #1997, #1995, #1998)
- Unattributed spend stays in the cost totals, and cost rows written before attribution existed no longer read as confirmed (#1996, #1999)
- Claude Code: a Bash call the harness moves to the background after 120 s, and a Monitor task, now count as open background work instead of letting the session read as idle (#2028, #2033, #1984)
- Muse no longer shows `waiting` while its own LLM judge reviews a tool approval, and its subscription capability matches the scenario evidence (#1978, #1981, #2015)
- Sessions that share one OS process: `process_exited` reaches every session bound to the PID, and duplicate PID holders are retired on the periodic sweep, not only at startup (#1962, #1979, #1992, #1993)
- DeepSeek Harness: concurrent web sessions that share a PID stay separate, and its own one-shot provider processes no longer show as sessions (#2001, #2024)
- Price one more non-Anthropic frontend correctly: added the `grokbot-auto` alias synced from codeburn

**Changed / Docs / Distribution**
- Process-environment reads are scoped to the key set of the permission that asked for them, and endpoint routes are observed (#2018)
- A billing-product catalog under `docs/providers/`, built from six pinned open-source provider lists (#2016)
- Maintainer tooling: the `ir:fleet` orchestrator runs several `ir:exec` tickets at once and checks each hand-back with a checker (#2022, #2023)
- Replay data: DeepSeek Harness's two open-question traits are pinned explicitly, so `of validate` passes on main (#2027)
- Dependency bumps: `modernc.org/sqlite` 1.59.0, and vitest 5.0.1 plus jsdom in both web trees (#2020, #2021)
- Docs: DeepSeek Harness and Muse added to every agent list; relay enrollment, three environment variables, five WebSocket message types and the per-adapter hook routes documented; stale state-machine, light-system and session-detection descriptions corrected

### Technical appendix

- **Quota providers after the attribution change (#2030, PR #2032).** The filesystem session repository drops a restored `rate_limit` snapshot whose `attribution_quality` is empty (`RateLimitSnapshot.IsUnattributed`), the shape a pre-#1994 daemon persisted; `MergeMetrics` used to carry it forward until the next live sample, and every client keyed it as `unknown:claude-code`. The drop runs on the disk-decode path only (`Load`, `ListAll`). The macOS app migrates saved slot keys once (`unknown:claude-code` → `anthropic`, `unknown:codex` → `openai`, with the per-provider display mode moved along), and Settings marks a selected slot with no live data as "— no data". A relay or remote daemon older than this release still strips the attribution fields when it decodes and re-encodes a session, so update the relay host as well.
- **Billing identity from evidence (#1994, #1995; PRs #1997 and #1998).** `ProviderForSession` no longer maps an adapter name to a provider; a snapshot names its provider only when an adapter observed native evidence (`claude_code_statusline`, the Codex rate-limit event, Pi's own provider field) and stamps `attribution_quality: confirmed`. The macOS and web clients read the provider, units and freshness from that field instead of inferring them from the plan type, which several providers reuse.
- **Cost totals (#1996, PR #1999).** The per-provider cost breakdown keeps the empty-provider bucket so it sums to the project total, and a legacy cost row that names a provider without an `attribution_quality` reads as guessed, never as confirmed.
- **Account-quota contract and Muse (#2003, #2007; PRs #2019 and #2025).** `core/ports/outbound/accountquota.go` declares a credential resolver and transport with a fixed destination allowlist; the HTTP transport refuses redirects, bounds the read to 1 MiB and keeps credentials and response bodies out of errors. Muse's endpoint needs a POST with a fixed body, so it ships as its own adapter (`museaccountapi`) behind the shared `account-api` permission, polled by the daemon-wide account poller.
- **Relay enrollment and installer (#1963, #1964; PRs #2014 and #1990).** The pairing-code algorithm moved into `core/pkg/onetimecode`; desktop codes persist as SHA-256 hashes in `<data-dir>/enroll-codes.json` (mode 0600) and are redeemed through `POST /api/v1/enroll/redeem`. `site/relay.sh` selects the amd64 or arm64 `irrlichtrelay-linux-*.tar.gz` asset, verifies it against `checksums.sha256`, and supports Caddy (`--domain`), `tailscale serve` (`--tailscale`) and loopback.
- **Background work in Claude Code (#2028, #1984; PRs #2033 and #1984).** `backgroundSpawnRe` now also matches the launch text of a Bash call the harness auto-backgrounds after its 120 s timeout, and Monitor tasks register in the #445 background-process ledger, so both hold the session in `working` while they run.
- **Shared-PID sessions (#1962, #1992; PRs #1979 and #1993).** `process_exited` is delivered to every session bound to the exiting PID (a Muse parent and its in-process reminder subagents share one), and `dedupeByPID` also runs on the periodic sweep, so a duplicate root minted after startup is retired.
- **DeepSeek Harness (#1980; PRs #1983, #1991, #2000, #2001, #2024, #2026, #2027).** A compressed-transcript adapter under `core/adapters/inbound/agents/dsh`, onboarded in the replay matrix (core and non-core columns plus lifecycle evidence). Concurrent web sessions sharing one PID stay distinct, and owned one-shot provider processes are suppressed.
- **Release tooling note.** The alias sync found 4 changed GLM canonicals upstream (`glm-5.2`/`GLM-5.2` → `z-ai/glm-5.2`, `glm-5.3`/`GLM-5.3` → `z-ai/glm-5.3`). Neither the old nor the new targets are in the LiteLLM snapshot, so they are left unchanged for maintainer review; `gpt-4.1 → gpt-4.1` was skipped as a self-mapping.

## [0.6.4] — 2026-09-15

### A menu bar icon you can budget, Muse joins the supported agents, and a relay link that survives standby

### Highlights

#### The menu bar icon becomes a budget, not a toggle
![The macOS menu bar showing the Irrlicht icon with three project dot-groups, an overflow ellipsis for the rest, and two stacked quota bars for two separate subscriptions](assets/releases/v0.6.4/menu-bar-slots.png)

The compact on/off switch is gone. You now pick how the icon groups sessions — one bucket per project, one per machine, or everything collapsed into a single dot — and how many slots the whole icon may spend before the rest fold into one `…`. A second setting lists which subscriptions get their own quota bar, and in which order they are drawn.

**Why it matters:** the icon stops growing without limit, and you decide what its width is spent on instead of accepting one hardcoded number.

(#1955, #1958, #1959)

### Also in this release

**Added**
- Muse — Meta's `muse` CLI, 1.2.1 and later — is a supported agent: sessions, nested subagents, turn boundaries, approval waits, token accounting and context-window usage (#1960, #1961)
- `of validate` now fails a recorded onboarding cell whose driver pillar still claims a gap, instead of silently under-counting the driver column (#1968, #1975)
- A new onboarding cell's recipe timing is diffed against its sibling recipes, so an outlier is visible when it is written rather than after a recording run (#1974)

**Fixed**
- The relay link recovers after the Mac wakes from standby. A half-open WebSocket used to leave relay rows frozen behind a green dot, with no banner and no fault, until you toggled the Sources setting (#1953, #1957)
- Every rendered project group is reorderable, including a project served by a second daemon. The last local group's down-chevron no longer renders enabled and does nothing (#1948, #1949)
- Project group order is remembered as a superset, so a project that leaves one refresh keeps its slot instead of being appended last when it returns (#1954, #1956)
- Claude Code sessions no longer print an Irrlicht marker comment into the assistant text you read in the terminal (#1944, #1947)
- A `known_failing` onboarding cell can promote its own sub-100% recording again, without a manual trim-and-restore (#1967, #1973)
- The corpus lock stopped reporting failure on its own success (#1971)
- The Homebrew cask no longer prints a deprecation warning on every `brew` invocation that loads it (#1966)

**Changed / Docs / Distribution**
- Building from source now needs **Go 1.26** — the module's `go` directive moved with a dependency bump while four prerequisite lists still said 1.25 (#1952)
- Replay complexity triage: four findings acted on, eight left in place with cited reasons (#1970, #1972)
- Dev dependency bumps: vitest 5.0.0 in `platforms/web`, plus the viewer tree's own vitest (#1950, #1951)
- Muse was added to every documentation surface that enumerates agents — README's stage table and prose, the site's supported-agent list, the adapter and session-detection references, the state-machine and API adapter enums, quickstart, story and CLI tools

### Technical appendix


- **Menu bar slot budget, grouping, and per-subscription quota slots (#1955, PRs #1958 and #1959).** `MenuBarGrouping` (`project` | `location` | `combined`) and `MenuBarMaxProjects` (1–10, default 5) replace the `menuBarCompact` Bool; compact IS `combined` grouping with a one-slot budget, so it became a point in the new space rather than a control beside it. Density is derived — `aggregatesSessionDots` and `usesNarrowQuotaBars`'s `.usage` arm both ask the grouping — which keeps narrow quota bars reachable on the Usage style. The budget applies to the BUILT group list, after `orderedProjectGroups` skips misses, which is what keeps the icon correct once `projectGroupOrder` became a remembered superset. `MenuBarStatusRenderer.maxGroups` is clamped at the renderer as well as at construction: removing the clamp and running `MenuBarStatusRendererTests` showed a budget of `0` renders every project away and leaves a lone `…` as the whole icon, and a negative budget traps outright in `prefix(budget)`. Phase 2 added `buildLocationStatusSVG` as a second entry point that takes no `projectGroupOrder` — that absence is the design, since a daemon name written into a never-pruned superset would pad the `count - 1` reorder bound forever. The daemon names surface through the icon's `accessibilityDescription`; review found that plumbing was dead in the shipped app, because an explicit `setAccessibilityLabel` on an `NSStatusBarButton` overrides its image's description, so `applyIcon` now re-applies the label on every repaint. Phase 3 replaced the single `menuBarQuotaProvider` with an ordered, comma-delimited `menuBarQuotaProviders`, one slot per entry; an empty list keeps the previous Auto behaviour. Both migrations are non-destructive and guarded on whether the new key has been written. The one defect this change shipped into its own UI — a slot-budget stepper whose number was invisible, because the value was the `Stepper`'s label and the call site carried `.labelsHidden()` — was caught in review and is pinned by `MenuBarSlotBudgetStepperTests`, the only test here seen RED before its fix existed (20.0pt broken versus 33.0/39.0pt fixed, measured through `PinnedSnapshotHost`).
- **Muse adapter (#1960, PR #1961).** Watches `session.jsonl` under `~/.local/share/muse/sessions/<YYYY>/<MM>/<DD>/<session-id>/`. The filename is a constant, so the session ID comes from the parent directory; subagents write their own `session.jsonl` under `subagent/<child-id>/`, so parent linkage falls out of directory nesting with no file read. PID binding reads each session's `.session.lock` stamp, and process discovery matches the `muse-bin-` command-line prefix because the OS process name embeds version and build (`muse-bin-1.2.1-R2847.1`) and the `muse` launcher `exec`s that pinned binary before a session begins. Records are `payload_type`-discriminated envelopes; some lines are instead a `retained_frame` batching several independently re-encoded inner records, and each child is routed through the same dispatcher a top-level line uses, then merged into the single verdict the one-event-per-line parser contract requires. A `kind:"run"` terminal event is the explicit turn boundary and a `kind:"approval"` request routes to `waiting`. Token usage is read from `model_completed` only — `goal_usage_attribution` re-emits the same usage with ownership metadata and would double-count. The context-window limit comes from muse's cached `model-catalog/` files, because the transcript never carries it, and the `session-index.db` sidecar is deliberately never read after it measured out of sync with the live session set. Onboarding stands at 41/50 cells observed and 12/12 core.
- **Relay link recovery after standby (#1953, PR #1957).** A standby/wake cycle can leave a WebSocket half-open — the peer is gone, but no FIN and no error arrive, so `receive()` waits forever and the backoff reconnect behind it never runs. The relay was the visible casualty because the local link self-heals through `+Hydration.swift`'s 30s `projectCostsTimer` REST refetch, while `relaySessionMap` is fed only by the relay socket. It was silent because `relayConnect()` set `.connected` one line after `resume()`, before any frame, so `aggregateConnectionState` stayed `.connected` and `DaemonHealth.faults` returned `[]`. `ConnectionLiveness.isStale(lastFrameAt:now:deadline:)` is a pure static predicate testable without a socket; both inbound handlers stamp a last-frame time before decoding, and a pong stamps and confirms too, since an idle link produces no other evidence and a relay URL may point at a bare `irrlichd` that sends nothing when it tracks no sessions. One repeating tick pings every live link and cancels a socket past the deadline so the existing reconnect machinery runs. Ping 20s and stale 60s straddle `irrlichtrelay`'s own 30s/45s ping/pong, so the client never declares death before the server would. `handleSystemDidWake()` does the same immediately rather than waiting out the deadline, and `.connected` now means the same on both links: a frame or a pong arrived.
- **Reorderable project groups, including relay rows (#1948, PR #1949).** The reorder chevrons took their index and disabled-bounds from `apiGroups`, while the handlers acted on `projectGroupOrder`; `orderedGroups` applied only to local groups and `recomposeApiGroups` appended relay groups after it, so a relay row padded the count the view measured against. `recomposeApiGroups` now orders the whole rendered list, local and relay together, and `reorderMoves(for:)` is the single question the chevrons ask. Two hardenings alongside it: `SessionManager.init` reads the persisted order synchronously rather than inside its deferred `Task`, closing a window where a hydration meeting an empty order would save the daemon's order over the user's; and duplicate names are dropped where they can enter, with the sort index built by hand rather than with `Dictionary(uniqueKeysWithValues:)`, which traps on a repeated key.
- **Remembered project group order (#1954, PR #1956).** `orderedGroups` pruned `projectGroupOrder` down to the names in each payload, so a project that left one recompose lost its slot; the worst case was a recompose before the first hydration pruning everything and saving `[]` over the whole order. The array is now a superset that only ever grows by appending a first-seen name, an empty payload writes nothing, and the rendered reorderable domain is that array narrowed to what `apiGroups` shows. Same UserDefaults key and `[String]` shape, so no migration.
- **No Irrlicht marker in rendered assistant text (#1944, PR #1947).** The premise the question marker rode on — that Claude Code hides a bare HTML comment in assistant text the way it strips one from CLAUDE.md at injection time — was probed in a real TUI (claude 2.1.263) and is false: the comment rendered both inline and after a blank line. The change installs one invariant: no Irrlicht marker may be instructed into text the user reads, and the only carrier a managed block may name is a tool input the surface does not render as prose. `managedTaskQuestionBlock` is retired — its sentinel pair moved to `retiredInstructionBlocks`, so the next granted daemon start uninstalls it from `~/.claude/CLAUDE.md`. No parser changed, so a live session on a pre-fix CLAUDE.md and every frozen replaydata transcript parse as before. The guard and its fixtures live in their own `instructionmarkercarrier_test.go`, because they test a property of the block inventory rather than the file-patching machinery.
- **Onboarding gates (#1967, #1968; PRs #1973 and #1975).** `atomic-promote.sh` refused every sub-100% candidate, including a cell whose own `expected.jsonl` declares `known_failing:true`, which contradicted the documented behaviour and forced a manual trim/promote/restore hit six or more times across the muse sweep. Separately, `matrix.ValidateDriverRecordedConsistency` now fails `of validate` when a cell is `recorded:true` while its `driver_capability` still says `gap:<primitive>` on either the metadata or the `details.assessment` tier — a provably stale state, since a recording proves the driver drove that scenario. The check is scoped to the driver axis only: a `known_failing` cell may legitimately be recorded while `daemon_capability` is `bug` or `incapable`. QA then found the first cut returned exit 0 for a recorded cell whose `details.assessment` omits `driver_capability` or sets it to JSON null, because both decode to Go's zero value; the field is now decoded as `*string`, so absent-or-null is its own loud finding. That inversion is the rule the check exists to uphold — a validator that cannot parse its input checks MORE, never less.
- **Release tooling note.** `tools/security-scan.sh` reported `govulncheck: loading packages` failures across every module during this release. The cause was a locally installed `govulncheck` built with Go 1.25 against a tree whose `go` directive is now 1.26, not a vulnerability; reinstalling the scanner cleared it and the gate passed.

## [0.6.3] — 2026-09-11

### Autonomy metrics, phone notifications, and a documented answer for every Claude surface

### Highlights

#### Autonomy — how long your sessions ran without needing you
![The Irrlicht History tab with the Autonomy chart selected, showing a 30-day percentile band, a per-project longest-run panel, and a side panel reading 2m42s median run across 2240 runs and 12 projects](assets/releases/v0.6.3/autonomy.png)

History gains an Autonomy section that measures one thing: how long a session kept working before it needed a human. It shows the typical run, the usual spread, the longest run in each bucket, and how many sessions were working at once. Pick one project to see its own longest-run line and its concurrency bars underneath.

**Why it matters:** "my agent runs unattended" stops being a feeling and becomes a number you can watch move.

(#1905, #1912, #1914, #1915, #1916, #1918, #1919, #1921, #1924)

#### Your phone tells you when a session needs you
![The Irrlicht settings panel showing the notification toggles and an Irrlicht Elfdans section with a Pair a phone button, a line reading push registered via fcm.googleapis.com with a successful last delivery, and Send a test notification and Unpair buttons](assets/releases/v0.6.3/phone-notifications.png)

Irrlicht can now push a notification to your phone when a session finishes a turn, asks you a question, or approaches its context limit. Pairing mints a one-time code that expires in ten minutes and works once; from v0.6.3 you can also scan a QR code instead of typing it. The phone side is a small installable web app, so there is nothing to fetch from an app store.

**Why it matters:** you can leave the desk and still be the thing your agent is waiting on for seconds rather than hours.

(#1847, #1939)

#### Every Claude surface, with the evidence behind each answer
![The new Claude Surfaces and Support documentation page, explaining that a Claude product mode has two separate properties — the interface surface where you read and send messages, and the execution place where the agent loop and transcript actually run](assets/releases/v0.6.3/claude-surfaces.png)

"Does Irrlicht support Claude Desktop?" was not answerable, because it mixes two separate questions: where you type, and where the agent loop actually runs. A new documentation page splits them and answers one row per product mode — Claude Code, Cowork and Chat, across desktop, web, mobile and cloud — with the evidence each answer rests on and the date it was last checked.

**Why it matters:** you can tell before you install whether Irrlicht sees the way you actually work, instead of finding out afterwards.

(#1894, #1943)

### Also in this release

**Added**

- **Claude Desktop Local is now a driven, recorded execution profile** (#1887, #1908, #1911, #1927, #1933) — Irrlicht's onboarding rig drives a real Claude Desktop session, applies per-cell settings, and runs slash commands that were measured first rather than assumed.
- **The per-session history strip shows errors in red.** The strip could not carry `error` at all: it packed each bucket into 2 bits whose four codes were already spent on ready/working/waiting/no-data. Since #1807 stopped an unencodable state painting green, an errored session instead blanked its whole strip within one ring while the row icon beside it stayed red. The wire format is now **one byte per bucket** (60 bytes, 80 base64 characters, replacing 60 x 2 bits = 15 bytes = 20 characters), `error` takes code 3 on top of the priority ladder — so one error paints the whole bucket — and the no-data sentinel moves to 255, leaving codes 4-254 free for a fifth state to extend the ladder in order. Errors already recorded in `history.json` paint red immediately after the upgrade rather than ageing in, because #1807 preserved their verbatim state names on disk; the file format itself is unchanged. Dropping the bit-packing also removes the hand-written packer outright and reduces each of the two client decoders to a single indexed lookup. (#1805)
- **`of status --verdicts` reports the Desktop campaign's verdicts** (#1942) — the census counts what was decided, and names where that disagrees with the display state.
- **Two permission-dialog scenario rows, assessed across all 12 agents** (#1881).
- **A pi session reports its own herdr pane** (#1936, #1937).
- **A Claude Desktop accessibility helper and per-profile execution evidence** (#1896, #1898, #1904).

**Fixed**

- **Waiting now surfaces for every permission prompt, not just nine named tools** (#1867) — a session paused on any tool gate reads `waiting` instead of looking busy.
- **Claude Code background completions keep working** (#1902).
- **The quota strip gets its own header row** (#1907) — it no longer overlaps the controls beside it.
- **herdr resolves a pane for agents that hide their own environment** (#1934, #1935).
- **A Desktop front-end verdict is tied to the build it was measured on** (#1940, #1941) — and the evidence set is the two notes that exist, not the one filename the first version keyed on.
- **Operator content is redacted from the committed Desktop trees** (#1938).
- **`session_birth` is graded per execution profile** (#1925), and the rig no longer waits on a recorded `ready` that is still being written (#1923).
- **`state-vocabulary-lint` sees past an embedded NUL byte** (#1837, #1883).
- **A workflow step's header read no longer races its writer** (#1909).
- **The release copy-list tripwire reads upper-case tags** (CodeQL `js/bad-tag-filter`, alert 63) — `parseHtmlEntries` matched `<script>` and `<link>` case-sensitively while `attrValue` already used `/i`, so a `<SCRIPT SRC=…>` in `index.html` would have dropped its file out of the release requirement without tripping a guard. Test-only code; it never shipped to a user.

**Changed**

- **The three history WebSocket messages are renamed to `history_snapshot_v2`, `history_tick_v2` and `history_upgrade_v2`,** and the rename is the compatibility mechanism rather than cosmetic. Wire code 3 means *no-data* to a pre-#1805 daemon and *error* to this one, so a new client reading an old daemon would have painted a red bucket for a failure that never happened — and an old daemon emits 3 continuously for every unfilled bucket. Assigning `error` a different code only moves the breakage: an older dashboard masked incoming codes with `& 0x3`, so code 4 arrived as 0 = ready = green, the bug #1807 removed. Both clients ignore an unknown message type, so a mismatched pair now renders a blank strip instead of inventing a colour. **What this costs:** a dashboard tab left open across a daemon upgrade keeps its already-loaded script, reconnects, and shows a blank strip until you reload it. The blank otherwise self-heals within one ring — 60 seconds at 1s granularity, one hour at 60s. The live state badge, the menu bar dot and the row state are unaffected throughout. (#1805)
- **Every macOS notice draws on one wash token** (#1814, #1931).
- **Load-bearing comments now carry the evidence for what they assert** (#1822, #1930).
- **`ir:triage` and `ir:exec` are simpler** (#1873), and the recording rig names its slot flag for ownership and refuses a double run (#1828, #1917).

**Removed**

- **The backchannel is gone — Irrlicht observes your agents and no longer types into them.** The write-back path that let the daemon send input, interrupts and event→action rules into a discovered session's terminal (tmux, kitty, herdr) is removed in full, along with its master toggle, the per-agent `control` permission, the relay's remote-control frames, the macOS Backchannel Rules editor, and the `POST /api/v1/sessions/{id}/input` and `/interrupt` endpoints. Two onboarding scenarios (`backchannel-control`, `backchannel-observe`) leave the fixture matrix with them: 13 cells are retired outright and mistral-vibe's two recorded cells move to `replaydata/agents/mistral-vibe/regressions/1846-retired-terminal-*`, where their three replay goldens keep exercising the transcript tailer with no live cell behind them. **What this gives up:** the folder-trust prompt at launch — Claude Code's "Do you trust the files in this folder?" — was visible only by reading the rendered terminal back, and it blocks before any hook event exists, so a session held at it now reads `ready` instead of `waiting`. The per-tool half of that signal is unaffected: `Notification/permission_prompt` became authoritative in #1861, and the lost path was already default-off and additionally gated on `control` consent plus a tmux or kitty backend. **What is unchanged:** click-to-focus and the whole Launcher stack, herdr host resolution, `irrlicht-focus`, relay telemetry and the relay token model, and every read-only observation Irrlicht makes. (#1846, phases #1874/#1875/#1876)

**Docs / Distribution**

- **`site/` finally has a CI gate** (#1894) — `tools/site-lint.sh` checks dead local links, unbalanced block tags, a missing `<title>` or canonical, and both directions of `sitemap.xml`.
- **A release test asserts the routes serve the staged web tree**, not just the copy list (#1900, #1906).
- **Dependency bump:** `modernc.org/sqlite` (#1913).

### Technical appendix

- **Autonomy data model.** A run is the span a session stayed productive without a human turn. #1916 separates a top-level run from a subagent's so a parent counts as working while its children run; #1918 records the runs that were being dropped and always counts subagents. #1914 back-fills history from existing records and marks every reconstructed point as reconstructed, so the panel states `1921 in view reconstructed` rather than presenting derived data as measured. The client fans `chart=autonomy` out into two requests — `autonomy_duration` for the aggregate percentile band and `autonomy_projects` for the per-project panels — and #1921 settled on exactly one project panel at a time after five at once proved unreadable (#1919).
- **Sparse-bucket honesty.** Buckets holding fewer than 20 runs draw fainter, and the panel says so in words: at that size p95 and p5 are just the longest and shortest run, not percentiles. A still-running run is labelled "length so far".
- **Phone push.** #1847 adds a relay-side push engine plus a Web Push PWA served by the relay, not by the daemon; pairing mints a single-use code with a ten-minute expiry, and #1939 adds a QR encoding of that same code. Push registration state and last-delivery outcome are shown in settings, so a silently dead subscription is visible rather than inferred.
- **Permission-prompt waiting.** #1867 replaces a nine-tool allowlist with the `Notification/permission_prompt` path, which fires for every gate. The two dialog classes are documented in the scenario matrix by #1881; class 2 (sandbox, automode, MCP) never emits `PermissionRequest`, so the notification path is the only one that covers both.
- **Desktop evidence classes.** A Desktop verdict is discriminated by the evidence note it cites. Only the front-end class can go stale while nobody touches the repository, so only it carries `measured_desktop_version`. #1940 shipped that rule keyed on a single filename, which exempted the four verdicts citing `slash-commands.md`; #1941 replaced the constant with `desktopresults.FrontendEvidenceFiles()` and added a coverage test that derives the set from the notes themselves, failing when a note declaring a build is not declared in the set. The recorded build lives in a recording's `manifest.json` as `desktop_app_version` — not in `desktop-environment.json`, which carries no version at all.
- **Site gate.** `tools/site-lint.sh` refuses loudly rather than quietly: a missing or HTML-less directory exits 2, every optional `grep` is guarded so a no-match cannot kill the script under `set -euo pipefail`, and the success line states how many files it read so the test can assert the check actually looked. Its mutation corpus stages deliberately-broken fixtures from `.in` files, because a broken `.html` committed as `.html` is read by SonarCloud as a production page.
- **Release staging test.** #1906 asserts the daemon's routes actually serve the staged web tree. The previous test checked the copy list, which passes even when the entry module's ten static imports are absent — the shape of the v0.4.4 defect where the dashboard shipped unreachable.

## [0.6.2] — 2026-09-03

### Compact menu bar controls keep crowded screens usable, with early Junie support and stricter error recovery

### Highlights

#### Compact control for every menu bar style
![The macOS Menu Bar Icon settings with Lights, Usage, and Combined styles and the Compact toggle enabled](assets/releases/v0.6.2/compact-menu-bar.png)

The new Compact toggle works with Lights, Usage, and Combined. It collapses project dots and narrows Usage quota bars, so the icon stops growing with the project count while the selected style keeps the same content.

Irrlicht also gives the status item a stable macOS identity. A Cmd-drag position now survives app restarts, and existing positions migrate without a jump.

**Why it matters:** Irrlicht stays visible and clickable on a crowded or notched menu bar.

(#1845, #1849, #1852, #1853)

### Also in this release

**Added**
- **Initial Junie adapter support** (#1851) — Irrlicht can discover Junie processes and parse Junie session data; the published maturity stays `planned` until replay recordings establish the claimed behavior.

**Fixed**
- **Claude Code usage-limit errors clear when the agent resumes** (#1858, #1859) — an automatic resume now removes the terminal error at the resume event instead of leaving the session red through later completed turns.
- **Terminal errors stay red through an idle prompt** (#1871, #1872) — `idle_prompt` is not treated as recovery from an HTTP 429 or another terminal provider failure.
- **Exited processes no longer leave false crash rows** (#1860, #1865) — a process exit deletes the row because Irrlicht cannot distinguish a crash from a deliberate quit without an exit status.
- **Usage style stays quota-only when a session errors** (#1862, #1863, #1866) — an error no longer restores every project dot and widens the icon; the no-quota fallback still shows dots so active work does not look idle.
- **The Settings panel keeps its margin when Notifications expands** (#1854, #1856) — notification labels can compress when a legacy scroll bar reduces the available width.

**Changed / Docs / Distribution**
- **`ir:triage` reports agent time and human gates separately** (#1850).
- **`ir:test-mac` now runs through one executable script** (#1855, #1857) — its ports and socket paths stay in one shell scope, and mutation checks cover the release-signing seams.
- **Agent guidance now requires maintainer approval before a new issue is filed** (#1868).
- **Long inline code references now wrap on narrow documentation pages**, so the changelog stays inside a 360-pixel mobile viewport.

### Technical appendix

- **Compact menu bar foundation.** `MenuBarAppearance` controls the aggregate-dot and narrow-quota render paths, while `MenuBarStatusItemIdentity` migrates AppKit's generated position key to a stable `IrrlichtStatusItem` key. Measured widths come from `MenuBarImageBuilder.iconImage`, the same composition the app ships. (#1845, #1849)
- **Compact becomes a modifier.** The first implementation used a fourth menu bar style. It is now an orthogonal toggle across the three existing styles, so density never changes which content the selected style shows. The compact-off render remains byte-identical for existing users. (#1852, #1853)
- **Triage estimates.** `ir:triage` adds an `Estimate` field with an agent-active range plus separately named human gates. The readiness verdict remains independent from elapsed calendar time. (#1850)
- **Terminal error recovery.** Claude Code `isMeta` resume events now set `ParsedEvent.IsAgentResume`; the tailer clears only a standing terminal error and marks that skipped metadata event substantive so classification changes at the resume timestamp. Two contiguous live recordings move from permanent red to recovery at the recorded prompts. (#1858, #1859)
- **One macOS test driver.** `.claude/skills/ir:test-mac/test-mac.sh` replaces nine separate shell blocks. Its focused mutation cases fail on stale anchors, vacuous stubs, dropped variables, unsafe signature matching, and incomplete restore coverage. (#1855, #1857)
- **Settings width.** `NotificationEventRow` opts into a compressible `LeadingToggle` label. The fix keeps the 16-point panel inset when a legacy AppKit scroller removes 15–17 points from the content box, while all other toggles keep their fixed labels. (#1854, #1856)
- **Junie adapter.** The new inbound adapter adds process discovery, sidecar CWD resolution, JSONL parsing, state and metric extraction, icons, Git metadata wiring, site entries, and contract coverage. Its Linux PID fixture polls through the fork-to-`execve` window instead of assuming `cmd.Start()` means `/proc/<pid>/cmdline` is ready. (#1851)
- **Usage style error behavior.** `shouldShowDotsInUsageStyle` now answers only whether a quota image exists. A session error does not override the chosen content style and restore the whole dot bank. (#1862, #1863)
- **Usage style locks.** Tests cross both compact densities and separately pin the no-renderable-quota fallback. These are behavior locks, and distinct mutations prove each check fails when its protected branch changes. (#1866)
- **Issue creation policy.** `AGENTS.md` states that filing an issue is an outward action. Findings stay in the current final answer, pull request, or issue comment unless the maintainer asks for a new ticket. (#1868)
- **Classifier priority.** The `idle_prompt` rule excludes a standing terminal `SessionError`, so the higher-priority `session_error` rule remains active until a real recovery event arrives. The rule uses the cross-adapter terminal phase rather than a Claude-specific error class. (#1871, #1872)
- **Process exits.** The process-death inference, its 12-hour retention path, the replay event, and the reaper exemptions are removed. Every process exit records `process_exited` and deletes the row. A real crash can now disappear silently, but an ESC interrupt or denied tool prompt can no longer leave a false red row. Transcript-derived failures for a still-running process remain red and survive daemon restart. (#1860, #1865; withdraws #1800, #1815, #1817)
- **Mobile documentation width.** The shared documentation stylesheet permits long inline code identifiers and other unbroken tokens to wrap, while preformatted blocks keep their own horizontal scrolling. The measured changelog width at a 360-pixel viewport fell from 819 pixels to 360 pixels.

## [0.6.1] — 2026-08-26

### A session that fails now reads red — `error` is the fourth session state, and it reaches the menu bar, the dashboard and the wire

### Highlights

#### A failed session turns red instead of green
![A macOS session row and three web dashboard rows, each showing a red error state with the provider's own message](assets/releases/v0.6.1/error-state.png)

Until now a session whose provider call failed, whose credentials were rejected, or whose process died mid-turn kept reading `ready` — green, finished, nothing to see. Irrlicht now carries a fourth state, `error`, and shows the agent's own failure text under the session: the HTTP status, the provider's message, and where the retry ladder stands.

**Why it matters:** the one session you most need to look at was the one Irrlicht told you to ignore. A red row and a verbatim provider message tell you whether to wait for the retry or go fix a credential.

(#1796, #1798, #1799, #1800, #1801, #1802)

#### Irrlicht now reports its own faults
![The macOS panel with a red banner reading "Irrlicht has a problem — the Irrlicht daemon is not responding"](assets/releases/v0.6.1/daemon-error-banner.png)

A fault in Irrlicht's own machinery has no session to attach to, so it used to be visible only inside a `--diagnose` tarball. Two diagnoses the daemon already computed — hook entries that went missing, and a hook channel that is installed but receiving nothing — now surface as a banner in the macOS panel and the web dashboard.

**Why it matters:** a silently degraded daemon and a genuinely quiet machine used to look identical. The banner says plainly when Irrlicht cannot vouch for what it is showing.

(#1801, #1802, #1372, #1368)

### Also in this release

**Added**
- **The `error` domain state and its detail payload** (#1798, #1809) — phase (retrying / terminal / unknown), class, message, HTTP status and the three retry counters, every number optional because the recorded payloads disagree about which ones exist.
- **claude-code and GitHub Copilot report their API and session errors** (#1799, #1811) — the retry ladder and the give-up message for claude-code, both recorded `session.error` shapes for Copilot, driven entirely off recordings already in the corpus.
- **gemini-cli, opencode, codex, pi and aider report errors too** (#1800, #1813) — five real defects, one per adapter; pi's errored turn used to stick in `working` for the rest of the session's life.
- **Process death is detected as an error, not as a clean finish** (#1800, #1813) — an agent that dies mid-turn is kept and turned red instead of being deleted or left `waiting` forever on an open tool call.
- **`error` on the wire** (#1801, #1812) — `errorCount` on `/state` and the diagnostics bundle, an `error` bucket in the subagent summary, and `by_state` derived from the canonical vocabulary instead of a three-key literal typed in three places.
- **The macOS Activity Matrix carries the error series** (#1821, #1831) — the chart, tooltip, accessibility text and CSV export all gained the fourth column; the other three segments were being normalized against a total that excluded it.
- **Four onboarding-factory error scenarios** (#1803, #1819) — provider-overloaded-retry, provider-overloaded-terminal, auth-credentials-rejected and agent-process-crash-midturn, so a declaration replaces a hand-written cell in 40 of 44 adapter/scenario pairs.
- **Model alias sync**: three new frontend model IDs from codeburn (`orcarouter/fusion`, `orcarouter/fusion-flash`, `orcarouter/fusion-mini`), and `claude-4-sonnet-thinking` repointed to the generation its slug actually names — so those sessions stop pricing as the wrong model.

**Fixed**
- **An errored session stays red across a daemon restart** (#1815, #1833) — a release, a reboot or a rebuild used to reset it to green, or delete the row outright. Five separate reapers could take an errored row; a static tripwire now fails any new one that does not consult the exemption.
- **Upgrading to this release heals a session that failed under v0.6.0** (#1843) — the ledger schema version is bumped, so the transcript is re-scanned and the failure re-derived instead of the session sitting green over bytes the daemon will never re-read.
- **The history strip no longer paints an unknown state green — or overwrites it on disk** (#1807, #1832) — an unencodable state used to be coerced to `ready` and written back to `history.json` every 60 ticks, destroying the original value.
- **An unrecognized session state is tolerated rather than deleted or painted green** (#1797, #1806).
- **claude-code's terminal API error carries its real HTTP status and class** (#1818, #1834) — 2.1.245 writes both as structured fields; the adapter read neither, hardcoding a generic bucket and a nil status.
- **Replay reconstructs a mid-turn process death instead of replaying it green** (#1817, #1835) and the crash fixture was re-recorded so it stops asserting the old behaviour (#1836, #1842).
- **A SIGTERM landing right after the daemon publishes its address file no longer leaves a stale file behind** (#1808, #1830) — the root cause of an intermittent Linux CI failure.
- **Recording drivers observe teardown instead of asserting it** (#1825, #1827) — every `exit_clean` run used to leak a live agent process and its tmux session; nine leaked `claude` processes in one morning showed up as real sessions in the menu bar.

**Changed / Docs**
- **The "three states only" claim is retired repo-wide, with a tripwire** (#1804, #1820) — a static check now flags any line naming three-or-more-but-not-all of the canonical states, so the fifth state does not have to be found by review one defect at a time.
- **`tools/mutate.sh` names the confirmed cause of a byte-parity refusal** instead of guessing between two (#1816, #1838).
- **Three verification steps that could silently not run now fail loudly** (#1823, #1839) — plus full `go vet` (and therefore `copylocks`) as two new preflight gates.
- **`ir:exec` spells out the checkpoint-and-restore idiom** (#1824, #1840) — four agents had each independently discarded uncommitted work restoring a mutation against ambient `HEAD`.
- **`ir:exec` ticks the parent epic's checklist on close, and `ir:triage` derives milestones from `version.json`** rather than from the latest published tag, which could not express a patch release inside the current cycle (#1841).

**Known limitation**
- The history strip stays three-state: its wire format is 2 bits per bucket and all four codes are taken, so an errored bucket renders blank rather than red. Tracked in #1805.

### Technical appendix


- **The state.** `StateError` plus `CanonicalStates()` as the single declaration of the vocabulary; `IsCanonicalState` and the filesystem repository's unrecognized-state warning both derive from it instead of carrying a hand-typed three-way format string. (#1798, #1809)
- **The detail type.** `session.SessionError` carries Phase, Class, Message and four optional numeric fields. Terminal-ness is the adapter's verdict and never `Attempt == MaxAttempts` — across all 16 recorded `api_error` events the counter runs 1..6 of 10 and never reaches the ceiling. `RetryIn` serializes as `retry_in_ms`, a fractional number, rather than as bare unlabelled nanoseconds. (#1798, #1809)
- **The pipe.** The fold lives in `applyMetadata`, the one function both of the tailer's mutually exclusive routing paths call, so a `Skip=true` `api_error` and an ordinary `session.error` are both seen. Surfaced from `surfaceSporadicMetrics` above `computeMetrics`' early return, since a transcript of only skipped error events has an empty message history. Added to `newMergedMetrics`' allowlist and deliberately not to any carry-forward helper, which would make the error unclearable. (#1798, #1809)
- **The rule.** `SignalSessionError` sits at `TierTranscript` with its own policy row and ceiling, immediately above `agent_done`, because a terminal failure leaves a transcript tail that reads as a finished turn. `SignalProcessDeath` gets its own `SignalKind` and its own row above the transcript-tier waiting rules — a dead process leaves an open tool call open forever, so those rules keep firing and keep painting a dead session `waiting`; placement, not the tier value, was the hard part. (#1798, #1800, #1809, #1813)
- **A Stop hook ends a turn, it does not succeed it.** Both producers emit their failure inside a turn that then ends normally — claude-code writes `system`/`turn_duration` on the next line, Copilot writes `assistant.turn_end` about 6ms **before** `session.error`. So the clearing rule is one shared predicate, `SessionError.ClearedByTurnBoundary`, applied identically by the hook arm and the transcript arm; and a `SessionError` still standing when `classifyAgentDone` runs routes to `StateError`. `ErrorPhaseUnknown` clears like terminal, not like retrying: an absence of information about a further attempt is not evidence of recovery. (#1799, #1811)
- **`isApiErrorMessage` is matched on the flag's value, never its presence.** claude-code writes the field on assistant messages whether or not anything failed — 4 of the 6 occurrences in `replaydata` are `false`, all user interrupts. The committed ESC fixture is the defect test and goes red against a presence-matching implementation. (#1799, #1811)
- **`IsError` is never a session error.** That channel means a tool result failed and must not turn a session red; gemini-cli was the one site in the tree conflating the two. (#1798, #1800, #1813)
- **The is-active partition, settled.** Seven sites re-derived "is this session active" inline while asking two genuinely different questions. `SessionState.HasWorkInFlight` ("is more work coming?", where an errored-but-retrying session counts) is now distinct from `concurrencyActive` ("does this occupy a slot?", where it never does). Only `hasActiveChildren` changed behaviour, and it was the site whose answer was wrong: a child mid-retry answered "not active" and released its parent to green while the subagent sat red. The web client's two inline copies collapsed into `hasWorkInFlight`, with a test that reads the Go source and asserts both rules name the same states. (#1801, #1812)
- **Colour is defined three times, and the light value is not a copy.** The dark `#FF3B30` measures 3.01:1 against its own wash on white; `#CC0C00` is the same hue at L=40%, 4.69:1, the same band as `--ready`. Figures come from `platforms/web/snapshots/contrast.mjs` and are re-asserted in the suite rather than typed into a comment once. The macOS and web reds are pinned to each other by a test that extracts `IrrHex.error` from `Tokens.swift`. (#1801, #1802, #1810, #1812)
- **The error line is keyed off the payload, not off `state === 'error'`** — the daemon clears the payload on recovery while the state has already moved on — and every numeric field is checked for `null` rather than falsiness, so a transcript that said nothing never renders "attempt 0 of 0". (#1801, #1812)
- **The banner is `role="alert"`, deliberately unlike the unapplied-grants banner's `role="status"`.** One reports a standing condition while the sessions around it are still correct; this one says the dashboard cannot vouch for what it is showing. `TurnsSinceReceipt` was removed from the fault payload because it climbed on every turn boundary, changing the banner key and re-announcing to a screen reader roughly every 30 seconds forever. Known gap, stated in the struct doc: `irrlichtrelay` rebuilds the payload from its own cache and carries no daemon health, so a relay-connected dashboard does not see these. (#1801, #1802, #1810, #1812)
- **macOS decoded the error from a key the daemon does not emit.** `SessionError` read a top-level `error`; the daemon writes `metrics.session_error`. Every error would have rendered the bare "The session failed" fallback, silently, forever, while looking like working code. `SessionState.error` is now a passthrough to `metrics.sessionError`, and `testDaemonGoldenPayloadDecodes` decodes the daemon's own committed golden payload rather than hand-written JSON. (#1802, #1810)
- **Restart survival needed four mechanisms plus a fifth found by `/simplify`.** `LedgerState.SessionError` persists the sticky failure; `retainedErrorAcrossRestart` exempts an errored row from three startup deleters; `seedRetainRestoredError` re-registers a retention entry so the row also survives the periodic liveness sweep, which the startup exemptions cannot reach; `seedRestoreErrorVerdict` re-places the process-death hold. The fifth deleter — `sweepStaleSnapshot`'s `pid == 0` branch, firing after the 30-minute ready TTL, well inside the 12 hours an errored row is promised — was found by execution, and the fix is structural: `PIDManager.retainsError` is the one predicate every reaper consults, and `TestEveryReaperConsultsTheErrorExemption` walks the AST and fails any deleting function that neither consults it nor sits on a documented exempt list. Both the deletion relation and the delegation relation are derived from the source to a fixed point, not typed. (#1815, #1833)
- **Retention was behind the consent gate.** The seeding ran only for rows whose adapter's observe permission was granted — which on a fresh `IRRLICHT_HOME` is no adapter at all, so the user most likely to hit it was the one who had not finished onboarding. Replaced by a seed-level pass over every persisted row, using the same predicate as the startup exemption. (#1815, #1833)
- **The ledger schema bump, and the rule that decides one.** Additive is not the discriminator — versions 4 and 5 were both additive `omitempty` fields and both bumped. The test, now written on the constant, is whether the current parser would read bytes an existing ledger has already consumed differently than the parser that wrote them. `TestLedgerState_FieldSetChangeRequiresASchemaDecision` pins the field set and the literal version, so the question is asked rather than skipped. (#1843)
- **`history.json`'s coercion.** `statePriority()`'s default arm mapped every state without a 2-bit code onto `statePriorityReady`, so the bucket painted green and `save()` rewrote the file with the coerced value. Unencodable states now carry a negative in-memory sentinel encoding to the existing no-data wire code, and the verbatim string is kept so `snapshot()` writes back exactly what was read. The wire format is untouched: still 60 buckets × 2 bits = 15 bytes = 20 base64 characters. (#1807, #1832)
- **Replay.** `case timelineProcessExit` hard-codes ready but is unreachable for a mid-turn death, so the crash recording carried no process event at all. Routing that branch through the predicate was measured and rejected: it left the crash fixture untouched and made other goldens fabricate a `working→error` their own daemon never produced. The observation gets its own `lifecycle.KindProcessDiedMidTurn`, gated on a test-and-set of the verdict registry because the two exit paths race. Both hold-release edges are mirrored; without the teardown one, a recording carrying death-then-teardown pinned the **next** lifetime to `error`. (#1817, #1835)
- **The re-record.** A recording is frozen, so only a new one clears a golden. The new claude-code 2-25 recording was captured on a daemon built at/after the fix, coexisting on 127.0.0.1:7842 under its own `/tmp` `IRRLICHT_HOME`; its golden now reads 2 recorded transitions, 2 replayed, 2 ordered matches, no mismatches and no missing kinds. Census moved by exactly one figure: recordings +1. (#1836, #1842)
- **Driver teardown.** Claude Code answers one Ctrl-D with "press Ctrl-D again" and lets the confirmation expire, so `step_exit_clean`'s single press plus a one-second sleep observed nothing. Death is now an observation at four levels: a strict `require_tmux_session_gone`, an unconditional `trap … EXIT` per driver, a post-driver assertion in `run-cell.sh` built on the gone/survived/could-not-look contract, and a Go tripwire grading four invariants over every driver enumerated from disk. A guard was added against the false success the fix would otherwise create: a trap writing the exit reason unconditionally would turn "never formed a verdict" into `ok`. (#1825, #1827)
- **Verification that cannot run must not look like verification that found nothing.** `/simplify`'s four review angles must be confirmed considered; the preflight chunk list was missing `swift` and `bash`, so an agent following only the skill skipped the whole macOS gate on a `platforms/macos/` change; and `go test` runs only vet's small high-confidence subset, which excludes `copylocks`. Each is a check this change **adds**, so each carries a committed mutation fixture that breaks the thing it protects and confirms the check goes red. (#1823, #1839)
- **`mutate.sh`'s NUL refusal.** The byte-parity guard reads the whole file as one awk record; macOS's system awk represents that record as a NUL-terminated C string, so `length()` stops at the first embedded NUL — confirmed against `platforms/web/irrlicht.js` (117644 bytes, one NUL at offset 67966; the guard measured exactly 67966) and ruled out as a buffer ceiling. The guard now reads the stopping byte via `dd`/`od`, never through awk, and names the confirmed cause with its offset. (#1816, #1838)

## [0.6.0] — 2026-08-24

### The hooks epic closes: every adapter that can observe an approval prompt or a turn boundary now does, live — kiro-cli, gemini-cli, mistral-vibe, opencode, pi, hermes, antigravity and copilot's http tier all shipped this cycle, on top of months of safety hardening to the channel underneath them

Epic #1355 set out to make hooks the tier-1 state channel wherever an agent has one, and to make adding a new adapter a declaration rather than a rewrite. Both halves are done. The safety half — permission-gated installs, mandatory transcript-path confinement, per-adapter version floors, a liveness watchdog, wall-clock ceilings on hook-asserted holds, entry re-verification, registry-driven uninstall, consent folded into the decode path so a receiver cannot forget it — shipped first and gated everything after it. The rollout half then closed adapter by adapter: eight more CLIs now push state instead of irrlicht guessing it from transcript prose, across four different delivery shapes (JSON config splice, comment-preserving TOML, an installed plugin/extension, and a shared shell-store). `aider` was audited and deliberately left unchanged — its notifier signal doesn't fire on ~30% of real turns and never in headless mode, so it can't replace the existing heuristic; that's a recorded negative result, not a gap. `gemini-cli` is scheduled for deprecation in v0.7 as no longer independently verifiable, so its hooks are the tier it ships with, not the start of further investment.

### Also in this release

**Added**
- **kiro-cli** now uses hook-based state detection — `postToolUse` and `stop` events, beacon delivery, a flat entry shape (no matcher-group wrapper) — the cheapest real test of whether the hook machinery generalizes past the first three adapters. (#1716, #1732)
- **gemini-cli** now uses hook-based state detection (`Notification`/`AfterTool`/`AfterAgent`, beacon delivery) — the strongest pilot on the evidence, since upstream ships its own Claude-Code-to-Gemini hook migration command. (#1717, #1724)
- **mistral-vibe** now uses hook-based turn-done detection (`post_agent_turn`) — the first non-JSON hook format, needing a new comment-preserving TOML writer (`hooktoml`) so installing a hook doesn't destroy the user's config layout. (#1718, #1733, #1734)
- **opencode** now observes turn state through a plugin irrlicht installs, since opencode removed its config-file hook path upstream between versions — a shipped-artifact route rather than a config write. (#1719, #1763)
- **pi** now observes turn and tool events (`turn_start`/`turn_end`, `agent_settled`, `tool_execution_*`) through its own first-class extension system — the epic's earlier "permanent tier-5, no approval prompt exists" verdict had stopped one layer short of this. (#1721, #1758)
- **hermes** now observes an approval state its own shared SQLite store cannot express, through its own shell hooks. (#1722, #1765)
- **antigravity** now observes turn end through a hook merged into a config file irrlicht does not own — the shape most different from every prior adapter's config-splice or installed-artifact route. (#1723, #1775)
- **GitHub Copilot CLI** now has a hook-authoritative live-state tier via its native http hooks, on top of the transcript-based detection v0.5.10 shipped. (#1378, #1436)
- **kiro-cli's copied default agent now refreshes on CLI version change** — the grant-time snapshot no longer silently drifts from `kiro_default` across upgrades. (#1736, #1749)
- **`irrlichd` gained a hook-post beacon** that reads the daemon's port from its own address file at fire time instead of a port baked in at install — the delivery mechanism command-only agents (gemini-cli, mistral-vibe) need, and structurally immune to the #1178 stale-port class of bug. (#1373, #1412)
- **Installed hook entries are now re-verified and repaired behind consent**, closing the gap where an agent's own settings UI could silently delete or mangle what irrlicht installed. (#1372, #1422)
- **A permission that is granted but not actually in force is now visible without opening Settings** — a status strip (macOS) and banner (dashboard) reading "N permissions are granted but not applied", with every cause named. (#1385)
- **Click-to-focus works for sessions running in a [herdr](https://herdr.dev/) pane.** (#1350)
- **`of status --summary` and `of coverage --hooks`** give a one-line onboarding-maturity read per adapter instead of hand-inspecting `replaydata/`. (#1374)
- **A "core-12" scenario tier, alpha maturity level, and derived-unobservable cell state** for the onboarding matrix. (#1414)
- **`tools/mutate.sh`**, a shared mutation-testing harness — three separate issues had each independently reinvented the same anchor-count-and-replace shape before it existed as one committed tool. (#1750)
- **Model alias sync**: 4 new frontend model IDs synced from codeburn (`codex-auto-review`, `mimo-v2.5-pro`, `mimo-v2.5`, `GLM-5.3`/`glm-5.3`) — sessions on those models price correctly instead of at $0.

**Fixed** — hook-channel safety hardening
- Hook-asserted persistent holds now have a wall-clock ceiling, so a missed release can no longer pin a session at `waiting` forever. (#1360, #1376)
- A per-adapter hook-liveness watchdog now detects "granted, installed, but nothing arriving" instead of the daemon staying silently blind. (#1368, #1413)
- An unrecognized hook event is now counted and reported instead of an `Info` log nobody reads. (#1364, #1403)
- Every hook adapter now declares a minimum upstream CLI version, refusing to install hooks a too-old CLI can't parse safely. (#1365, #1393)
- Every hook receiver now confines a caller-supplied `transcript_path`, made structurally unskippable via `DecodeConfined` plus an architecture rule rather than a convention someone could forget. (#1361, #1380, #1465)
- Consent is now folded into the decode chokepoint itself, so a hook receiver cannot dispatch without naming the permission that gates it. (#1488)
- `AssertPermissionGated` is now key-aware — a receiver gated on the wrong permission no longer passes the same contract test a correctly-gated one does. (#1475, #1489)
- A failed consent-effect apply is now surfaced and retried instead of silently recorded as "granted" while nothing actually happened. (#1362, #1379)
- A `grant-all` dev/test daemon can no longer rewrite your real agent configs outside its own `IRRLICHT_HOME`. (#1449, #1460)
- `hookjson` installs now preserve comments, key order, and `&&` in command strings — a read-modify-write previously reordered a hand-organized config and HTML-escaped shell operators on first install. (#1371, #1381)
- `--uninstall-hooks`, the recording rig, and install/uninstall now drive their adapter lists off the agent registry instead of a hardcoded two-adapter list guaranteed to miss adapter #3. (#1357, #1375)
- `site/install.sh --uninstall` and `irrlichd --uninstall-task-eta` now actually remove hook entries and CLAUDE.md blocks and signal a running daemon immediately, instead of leaving stale entries that silently reappear on next start. (#1416, #1421, #1425, #1437, #1458)
- claudecode's disclosed hook-consent count is now derived from `installedHookEvents` rather than hand-typed, so it cannot drift from what's actually installed again. (#1356, #1370, #1409)
- A mistyped `irrlichd` flag (e.g. `--recrod`) now fails loudly instead of silently starting a daemon with recording off. (#1417)
- A codex hook-receiver bug and three separate hook-recording blockers are fixed, unblocking real hook-bearing recordings for that adapter. (#1443)

**Fixed** — other
- The macOS `.popover` now reparents as a child window of its host panel, fixing a class of focus/ordering bugs. (#1745)
- Ghostty tab selection now matches by working directory instead of guessing the frontmost tab. (#1470)
- Session detection no longer births a session `working` on metrics that observed nothing. (#1464)
- Every `SessionDetector` and `PermissionService` construction now routes through a single allocator, closing two classes of construction-order bugs. (#1444, #1459)
- Consent is reloaded from the store when another process changes it, instead of a stale in-memory read winning. (#1429)
- Mistral-vibe's hook install no longer fails against a config the CLI itself wrote — `hooktoml` now models multi-line TOML arrays. (#1753, #1755)

**Changed / Docs / Distribution / Security**
- `AGENTS.md` split into a lean index plus topic-scoped `docs/*.md` files, keeping the force-injected root file under its own 400-line budget. (#1744)
- `gemini-cli` is scheduled for deprecation in v0.7 — the adapter can no longer be independently verified on this account tier. (#1725)
- CI badge publishing (ARS score, star-history chart) moved to gist-backed jobs instead of pushes `main`'s branch-protection rule can never accept. (#1654, #1602)
- Dependencies: `golang.org/x/tools`, `modernc.org/sqlite` (twice), `actions/upload-artifact` bumped; no open Critical/High Dependabot or CodeQL alerts at release time.
- A long tail of CI-gate, replay-fixture, and macOS Swift-test reliability hardening landed this cycle without a user-visible change: bounded git/tmux/herdr shellouts, deterministic snapshot fixtures (locale, timezone, scale, `@AppStorage`), hardened workflow badge/gist publishing, and the mutation/registry-tripwire test infrastructure (`tools/mutate.sh`, real-config-fixture registry, adapter-registry-derived completeness checks) that the adapter rollout above leaned on. Full list: #1130–#1712 touch this area; see `docs/ci-gates.md`, `docs/testing-contracts.md`, and `docs/swift-testing.md` for the standing write-ups.

### Technical appendix

- **`core/pkg/atomicfile`** replaces 11 independent hand-rolled `atomicWriteFile`/`AtomicWriteFile` copies (9 adapters plus 2 exported package functions) with one implementation, migrated to the strictest behavior found across all 11 (`os.CreateTemp` over a fixed temp name, 0o600/0o700 modes). (#1761)
- **A shared single-file-artifact installer** (`core/adapters/inbound/agents/hookartifact`) replaces pi's and opencode's ~250-line near-duplicate installers, carrying both adapters' existing mutation tests forward as locks, including opencode's foreign-file-clobber-on-uninstall protection. (#1764)
- **Six adapters' hand-written hook-version-gate tests** were deleted where the shared `contracttesting.AssertHookVersionGate` contract strictly dominates them, proven per-adapter by a floor-weakening mutation rather than by inspection. (#1762)
- **A registry tripwire** now requires every hooks-installing adapter to declare a real captured config fixture, closing the blind spot where every adapter graded its own install against a config its own tests wrote — the exact gap that let mistral-vibe's #1753 regression through undetected. (#1756)
- **`hookcov`** now attributes `hook_received` events by cross-referencing sibling events for the same session, fixing miscounted coverage for adapters whose turn-done hook name collides with another adapter's canonical wire name. (#1768)
- **The recording rig** gained a promote-time hook-free check, a spawn-path `unapplied_grants` poll (closing a race where the daemon's socket accepts connections before its permission-apply pass completes), and corrected coexist-mode adapter docs. (#1754)
- **The rig's agent-home Source-variant tripwire** is now existence-checked via an AST scan of `core/domain/agent`, instead of fataling only when some future adapter happens to exercise an unhandled variant. (#1767)
- **kiro-cli's own SQLite store** is now declared as an `Advisory` write — a third permission-declaration category for paths an adapter's `Apply` writes to that irrlicht doesn't own and can't safely back up/restore. (#1748)

Found in #1355. Prior related work: #1129 (superseded), #1719–#1723 (per-adapter rollout issues, closed).

## [0.5.10] — 2026-08-09

### Two more agents monitored — GitHub Copilot CLI and Hermes — herdr joins tmux and kitty as a controllable terminal, and live state now comes from the agent's own hooks instead of prose heuristics

Three things grew this cycle. The adapter roster went from nine to eleven: **GitHub Copilot CLI** and **Hermes Agent** are both monitored now, and neither was a copy of an existing adapter — Copilot writes explicit turn boundaries into a uniformly-enveloped `events.jsonl`, and Hermes writes no transcript files at all, keeping every session in one shared SQLite store. **herdr** joins tmux and kitty as a terminal backend you can type into, interrupt, and read back from the daemon, headless and over the relay. And the state machine stopped guessing: Claude Code's `Stop` and `Notification/idle_prompt` hooks and Codex's `PermissionRequest`/`Stop` hooks are now authoritative live signals, so "an approval prompt is on screen" and "the turn is over" are observed facts rather than inferences from the tail of an assistant message.

Underneath that, the signal machinery got a shared spine — explicit tiers, one ordered policy table, a clock, and an arming predicate — so a signal now declares how far it can be trusted in one place instead of each classifier rule restating it. Four separate `fswatcher` fixes close the class of bug where a session was simply never observed and nothing said so: a dropped kqueue creation event is now caught by a periodic reconcile sweep, a watch registration that fails mid-scan is reported instead of swallowed, and the reporting is capped so an FD-exhaustion storm doesn't rotate its own first lines out of the log.

The rest is correctness and hygiene: a slow-but-executing edit is no longer mislabelled as a stalled prompt, a timed-out `lsof` probe no longer permanently kills a live background process, the macOS menu-bar panel stopped burning ~10% CPU while closed, and the master "Enable notifications" toggle actually silences everything including the spoken alerts. Security-wise, 4 CodeQL alerts and 89 SonarQube findings were cleared, `golang.org/x/net` was bumped twice, and every ecosystem in the repo now gets scheduled dependency updates rather than waiting for an alert.

### Also in this release

**Added**
- **GitHub Copilot CLI is now a monitored agent** — the tenth adapter. Sessions are discovered from `~/.copilot/session-state/<session-id>/events.jsonl` (relocatable via `$COPILOT_HOME`), with the session id taken from the containing directory rather than the filename, which is constant. Copilot writes explicit turn boundaries, so `working`/`ready` ride on real records instead of a quiet-tail heuristic; permission prompts route to `waiting` from the transcript itself, with no hook installation required; and tokens and cost are live per assistant message rather than flat-zero until the agent exits. In-process subagents (`task`/`explore`) are counted on the parent, which is where Copilot records them — it creates no child session directories. Verified against CLI 1.0.77–1.0.78. (#1256, #1332)
- **Hermes Agent is now a monitored agent** — the eleventh adapter, and the first one onboarded whose sessions have no files of their own: every session lives in one shared SQLite store at `$HERMES_HOME/state.db`. A row appears while the session is still live, and `finish_reason` is an explicit turn boundary, so no idle-flush heuristic is needed. Verified against Hermes Agent v0.19.0 on macOS. (#1325, #1327)
- **[herdr](https://herdr.dev/) is now a supported terminal backend**, alongside tmux and kitty. A session running in a herdr pane can be typed into, interrupted and read back from the daemon — headless, with no macOS automation prompt, and reachable over the relay — by scripting `herdr pane send-text` / `send-keys` / `read` against the pane recorded in `$HERDR_PANE_ID`. Verified end to end against herdr 0.8.0 driving a real Claude Code TUI. (#1348, #1349)
- **Codex has a hook-authoritative live-state tier.** The daemon installs `PermissionRequest`, `PostToolUse` and `Stop` hooks into `~/.codex/hooks.json`, so an approval overlay flips the session to `waiting` the moment it appears rather than when prose matching happens to notice it, and turn-end arrives as a push instead of an inference. (#1171, #1174)
- **Claude Code's `Stop` hook is now the authoritative `ready` signal**, replacing the transcript-tail `IsAgentDone` heuristic and its codex carve-out at true turn end. (#1161, #1170)
- **Claude Code's `Notification/idle_prompt` hook now routes to `waiting`** — the false-negative the prose heuristic structurally cannot reach: a turn that ends idle with no trailing question or cue, which used to show `ready`. (#1173, #1175)
- **Signals now declare an explicit tier and reconcile through one shared mechanism**, so a hook-fed fact and a transcript-derived guess are no longer weighed by ad-hoc precedence scattered across classifier rules. (#1288, #1295)
- **A waiting session's headline says what the question is about.** Every pending question is now shaped `<3–5 word topic>: <question>` — "DB migration: drops users.legacy_id — run it or keep the column?" instead of a context-free "Should I proceed?". (#1142, #1146, #1186, #1193)
- **A Tips & Tricks page on the docs site**, collecting the easy-to-miss ways to get more out of Irrlicht — starting with keeping the menu bar always visible, which was previously buried inside macOS Setup. (#1317)
- **`.claude/skills/**/*.md` is linted as its own preflight and CI gate.** Skill files decide how agents triage, plan, implement and review, and until now nothing mechanical read them. (#1209, #1280, #1290)
- **`/ir:triage` emits an effective complexity level 1–10 plus the run plan `/ir:exec` should spend**, moving the budget decision to where the reading has already happened. (#1204)
- **A red-first test gate and an evidence bar for dismissals.** A test asserting a defect must be seen failing before the fix exists, and any claim whose function is "you don't need to look here" now carries the same evidence bar as the claim it supports. (#1126, #1201)
- **`/ir:code-review` is a repo-owned, agent-invocable reviewer.** `ir:exec`'s review gate pointed at the built-in `/code-review`, which is `disable-model-invocation` and unreachable — so every run silently degraded into an improvised pass. (#1205, #1217)

**Fixed**
- A session is no longer invisible for the daemon's whole lifetime because macOS dropped a file-creation event. fsnotify's kqueue backend discovers new files by diffing a directory listing, so a creation can be missed outright; a periodic reconcile sweep now re-walks the tree and reports what fsnotify didn't. (#1248, #1286)
- A watch registration that fails during the tree scan — FD exhaustion, a permissions change, Linux's inotify limit — is now reported instead of discarded. The watcher previously signalled "ready" over a subtree it was not watching, and every session under it was simply never observed, with nothing logged. (#1255, #1279)
- Watch-failure reporting is capped and skips vanished directories, so an EMFILE storm reports the first failures individually plus one summary total rather than tens of thousands of lines that rotate the informative ones out of the log. (#1289)
- A timed-out `lsof` probe is no longer read as "this background process is dead". The caller responds to a dead verdict by purging the process and persisting that to the ledger, so one slow probe could permanently drop a still-running background process and flip a live session to `ready` with no way back — and `lsof` is slowest exactly when the machine is busiest. (#1307)
- A slow-but-executing edit is no longer flagged as stalled. The threshold was the 5s poll cadence, which sits inside the observed duration tail for legitimately-running edits, so a 14–16s edit flickered `working` → `waiting` → `working`. It is now a named 30s threshold set past that tail; a genuinely held prompt still trips it. (#1130, #1132)
- The macOS menu-bar panel no longer burns ~10% CPU while closed. `orderOut()` left the SwiftUI session list window-attached, so the working-dot animation and every coalesced WebSocket flush kept re-laying-out the full list off screen. (#690, #1134)
- The macOS master "Enable notifications" toggle is authoritative. It was wired only to the Settings UI, so turning it off collapsed the section but left the per-event keys `true` behind it — banners kept posting and the Speak-aloud voice kept talking. (#1183, #1202)
- A waiting cue or question sitting before the trailing 200 runes of a long final message now flips the session to `waiting`. The prose heuristics only ever saw the display-truncated tail. Fixed for the shared path and then for Codex, which never set the flag at all. (#1150, #1155, #1159, #1163)
- A turn that ends with an `irrlicht-question` marker routes to `waiting`. The marker fed only the display headline, so the headline showed a pending question while the state contradicted it. (#1138, #1145)
- `irrlicht-focus` resolves the daemon's port instead of hardcoding `:7837`, so focusing a session monitored by a dev daemon on an alternate port no longer sends the request to production. (#1215, #1241)
- The agent hooks the daemon installs now POST to the port the daemon actually binds. A daemon on an alternate port installed hooks that delivered to whatever owned `:7837`, so its own hook-authoritative tier silently received nothing; existing `:7837` entries are recognized as ours and repointed in place rather than orphaned beside a duplicate. (#1178, #1207)
- The task ETA converges as a task progresses instead of staying anchored to one unrepresentative round. Measured over 398 transcripts / 116 episodes: MAE 241.6m → 195.5m, median absolute error 25.9m → 21.7m, jitter 2.4m → 59s. (#977, #1211)
- Replay pairs each recording with its sibling `events.jsonl` sidecar. The resolver only probed a legacy filename, so `os.Stat` always failed and all ~380 recordings replayed transcript-only — the sidecar path had no fixture coverage at all, which is how the hook→signal drift in #1320 could sit undetected and why "no goldens moved" was vacuous evidence on the PR that fixed it. (#1341)
- The hook-name → `SignalKind` mapping is one shared table. It was written twice, and the two had drifted: the daemon held a permission signal on `PreToolUse`, the replay harness fell through and returned. The paths agreed by luck. (#1320, #1323)
- `npm test` self-heals in a fresh worktree. `node_modules/` is gitignored, so a new `git worktree add` died with `vitest: command not found` — which reads as "no web tests here" rather than "deps missing". A `pretest` script now runs `npm ci --ignore-scripts` only when dependencies are absent, never rewriting the lockfile. (#1229)
- The nightly star-history chart builds again. GitHub now blocks the REST stargazers listing for personal access tokens; the fetch is ported to the GraphQL stargazers connection. (#1187)
- 11 SonarQube security findings resolved, including a BLOCKER path injection where Codex's hook receiver passed `transcript_path` straight from an HTTP body to `os.Open`. The path is now confined to a `.jsonl` rollout resolving inside `$CODEX_HOME/sessions`, with symlinks resolved before the containment check. (#1196)
- The 4 open CodeQL code-scanning alerts are closed — three workflows without a `permissions:` block, and one `go/path-injection` sink that now carries a local guard CodeQL recognizes. (#1259, #1260)
- 78 of the 80 open SonarQube findings cleared across the shell, Go and web analyzers, plus the earlier shell-rule sweep in `tools/lib/`. (#1250, #1262)
- `golang.org/x/net` bumped to v0.56.0 (GO-2026-5942 / CVE-2026-46600, reachable in called code and therefore failing every pre-push hook for a diff touching `core/`), and the `go` directive floor raised to 1.25.12 so Go's toolchain switching clears 38 stdlib advisories per module automatically. (#1247, #1252, #1253, #1296)
- `tools/security-scan.sh` gained `--changed` scoping, so a pure-Go push no longer pays for an `npm audit` of both web trees and gets rejected by a pre-existing advisory it could not have caused — the failure mode that forces `--no-verify`, which disables every other gate too. (#1213, #1231, #1242)
- A network-failed `npm audit` is no longer reported as a fabricated advisory. npm exits non-zero both when it finds advisories and when the audit cannot run; the report's shape now decides which. (#1140)
- The pre-push preflight scopes every gate to the packages and web trees the push actually touches, so a typical push finishes in seconds instead of blowing past an automated caller's command timeout and being killed after the commit had already landed. (#1151, #1154)
- The security scanner derives its module list from `go.work` instead of a hardcoded copy, so a seventh module cannot be added and silently never scanned. (#1293)
- The roundtrip testbed image installs `@anthropic-ai/claude-code` with `--ignore-scripts` and then runs only the one named install step it actually needs, instead of letting every package in the tree run install hooks. (#1274)
- A session running inside a herdr pane no longer takes on a stranger's terminal identity. herdr's server owns each pane's pty, outlives any attached client and is reparented to init, so every terminal variable a pane inherits — `$TERM_PROGRAM`, `$TMUX`, `$TMUX_PANE`, `$KITTY_*`, `$VSCODE_PID` — describes whatever environment the *server* happened to start in. Irrlicht captured those verbatim, so a click-to-focus jumped to an unrelated application, and a server started from inside tmux made the backchannel resolve to tmux and type into a foreign pane in a different window. (#1348)
- Every newly discovered session is now classified against its own metrics, not just child sessions. A top-level session was birthed flat `ready` and only re-classified when it had a `ParentSessionID`, which is invisible for an agent whose transcript file is created empty and filled in later — but very visible for one that writes the file only when the first prompt is sent, so the open turn is already on disk at discovery. Such a session reported idle while the agent was demonstrably generating. Found while onboarding GitHub Copilot; the fix is adapter-agnostic. (#1256)
- `MergeMetrics` now carries `TranscriptPermissionPending`, so a transcript-tier permission prompt actually routes the session to `waiting` on the live path. The merge is an explicit field allowlist and the field was missing from it, so the flag was computed correctly, survived replay through a separate converter, and was then dropped on the only path that matters. (#1256)
- `exit_plan_mode` and `ask_user` are now recognized as user-blocking tools. Both hold a persisted tool call open while the user decides, so without an entry the session sat in `working` while it was really waiting. (#1256)
- Open subagents are now counted from the parser that actually read the transcript. `agents.SubagentCounters` built one parser at wiring time and closed over it, while the metrics adapter builds a separate parser per transcript path — so any adapter keeping its count in parser state reported zero forever. (#1256)
- `nanoid` bumped to 3.3.18 in both web trees, clearing [GHSA-2v37-7h3g-55p8](https://github.com/advisories/GHSA-2v37-7h3g-55p8) (high, custom generators can loop indefinitely when size is zero). Dev-only — it reaches the trees as a transitive dependency of the vitest toolchain and ships in no artifact — but it failed this release's own security gate, and the lockfiles were bumped with a newer npm than the local default so the `libc` fields on the `@rolldown/binding-linux-*` entries survived the write.
- Model alias map re-synced against codeburn upstream: 4 new aliases added (`quickdesk-auto`, `k2d6-agent`, `k3`, `k3-agent`).

**Changed / Docs / Distribution**
- The release playbook tags the exact squash-merge commit of the release PR rather than `HEAD`, and asserts the tagged tree's `version.json` before pushing — v0.5.9 nearly shipped its tag on a star-history bump. (#1135, #1139)
- The Claude Code and Codex hook installers share one `hookjson` installer and one waiting-cue rule, instead of two adapters maintaining a near-verbatim copy of the same logic. (#1179, #1206)
- "The installed hook endpoint follows the daemon's bind address" is now a shared contract assertion (`contracttesting.AssertHookEndpointFollowsBindAddr`) that each hook-installing adapter wires with one call, so a future adapter cannot quietly ship a hardcoded port. (#1216, #1240)
- `signalPolicies` gained a clock and an arming predicate, `PreCompact` and the stalled-edit-tool overlay moved onto the shared `SignalHolds` mechanism, and the policy map plus order slice folded into one ordered table — so a policy that is added but not ordered is now unrepresentable rather than test-caught. (#1306, #1318, #1324)
- The onboarding factory has one owner for the record-daemon lifecycle, and its guards prove *freshness* rather than presence — seventeen findings from the Copilot and Hermes runs shared the shape "confirms something exists where it means it came from this run", three of which composed into a fully-green path to committing another run's data. (#1214, #1239, #1333, #1337)
- `ir:exec` gained a commit step, a stale-playbook check, a duplicate-work guard, base re-fetch before opening the PR, WIP markers while a run is still pushing, needs-info surfacing in every mode, and review depth scaled to the diff. (#1153, #1160, #1162, #1220, #1221, #1225, #1227, #1277, #1278, #1287, #1328)
- Both web trees moved to Node 24 + jsdom 30, and dependency updates are now scheduled weekly for every ecosystem in the repo (Go modules, both npm trees, GitHub Actions) rather than arriving only when a security alert fires. (#1225, #1253, #1304)
- `AGENTS.md` gained a Process Rules heading and improvement-suggestion guidance. (#1136)
- `/ir:release` follows `/ir:refresh-aliases` by path rather than by name, so a skill added or renamed after a session started is still reachable. (#1249, #1254)

### Technical appendix

- **GitHub Copilot CLI adapter (#1256, #1332).** Copilot writes an append-only, uniformly-enveloped `events.jsonl` per session under `$COPILOT_HOME/session-state/<session-id>/`, so a plain `JSONLineParser` covers it and no sidecar read is needed; the session id comes from the directory via the existing `FilesUnderRoot.SessionIDFromPath` seam. All three states are transcript-derivable, which is what removed the planned hook tier from scope. Reaching `waiting` required one shared addition: the classifier's permission rule read a hook-fed field no parser can set and that is never populated under replay, so this adds the transcript-tier twin (`ParsedEvent.PermissionRequest`/`Resolved` → `MergeMetrics`). Three adapter-agnostic bugs fell out of the onboarding: `MergeMetrics`'s explicit field allowlist was missing `TranscriptPermissionPending`, so the flag was computed correctly, survived replay through a separate converter, and was dropped on the only path that matters — parser tests, classifier tests and every replay golden were green against completely broken production behaviour; every newly discovered session is now classified against its own metrics rather than only child sessions, which is what birthed a top-level session flat `ready` while the agent was demonstrably generating; and `agents.SubagentCounters` built one parser at wiring time and closed over it while the metrics adapter builds a parser per transcript path, so any adapter keeping its count in parser state reported zero forever (Claude Code was immune by accident — its counter ignores the receiver, and its unit test passed for the same reason). `exit_plan_mode` and `ask_user` are now recognized as user-blocking tools.
- **Hermes Agent adapter (#1325, #1327).** Hermes persists no transcript files — every session lives in one shared SQLite store at `$HERMES_HOME/state.db` — so this generalizes the daemon wiring that had hard-coded opencode as the only `ProcessOwnedStore` adapter, and registers the onboarding-factory column with a working interactive driver. Everything was verified against v0.19.0 on macOS rather than derived from docs: a `sessions` row is INSERTed ~2s after launch with `ended_at` NULL and `message_count` incrementing, so the store is a live discovery source rather than a post-hoc archive; `finish_reason` is an explicit turn boundary (`stop` ends the turn, `tool_calls` means work continues); and `sessions.cwd` is populated only by Hermes' `tui_gateway`, so an interactive `hermes chat` reports source `cli`. The store is opened through `core/pkg/sqlitero`, per the convention that an adapter reading an agent-owned SQLite store never calls `sql.Open` directly.
- **herdr terminal backend (#1348, #1349).** herdr's server owns each pane's pty, is long-lived, detached (PPID 1) and outlives any attached client — so `$TERM_PROGRAM`, `$TMUX`, `$TMUX_PANE`, `$KITTY_*` and `$VSCODE_PID` inside a pane all describe the environment the *server* started in, frozen at that moment and handed to every pane it will ever spawn. Capturing them verbatim sent click-to-focus to an unrelated application and — verified against a server started from inside tmux — made `resolveBackend` pick tmux and type into a foreign pane in a different window, which is worse than reporting the session uncontrollable. Launcher capture now takes a herdr pane's own address (`$HERDR_PANE_ID` plus `$HERDR_SOCKET_PATH`, herdr's documented equivalent of `tmux -S <socket>` and the only key that distinguishes one running server from another) to the exclusion of everything else. Submitting input goes through `pane run` rather than a trailing carriage return, because a CR carried inside `send-text` stops submitting once the text wraps in the agent's composer — so a realistic prompt was typed and left unsent.
- **Hook-authoritative live state for Claude Code and Codex (#1161, #1170, #1173, #1175, #1171, #1174).** Claude Code's `Stop` hook registers with no matcher (Claude Code rejects one) and is wired through the detector as a consume-once overlay carrying `last_assistant_message`, the display-truncated text, and a full-text waiting-cue verdict computed via the same `WaitingScanWindow` the parser uses. `Notification/idle_prompt` ships as a live-only `IdlePromptPending` overlay consumed by a new classifier rule that overrides the `ready` verdict, held while the finished turn stays idle and cleared the moment a new turn begins so it never pins `waiting` into the next turn — the shape the #1141 spike argued for after showing the hook is late-but-authoritative. Codex's tier mirrors it against `~/.codex/hooks.json` (a dedicated file, never `config.toml`, so a malformed write cannot corrupt the user's main config): `PermissionRequest` → live `waiting`, `PostToolUse` clears the pending overlay once an approved tool runs, `Stop` → `ready`.
- **Signal tiers, policy table, clock and arming predicate (#1288, #1295, #1306, #1318, #1324).** `SignalHolds.Hold` records arrival time and takes the clock from the caller (`time.Now` in the daemon, virtual time in the replay harness) so staleness stays testable and replay-deterministic; `stale` widened to `func(HoldContext) bool` carrying metrics, held-since and now, which is what let `PreCompact` (#657) stop being hand-rolled — its rule is half wall-clock, and the old `func(*SessionMetrics) bool` could ask "do the metrics contradict me" but never "have I been held too long". `signalPolicy` then gained a symmetric `ripe func(holdContext) bool` (nil = ripe on arrival) evaluated between stale and apply, so arm-then-fire signals became expressible and `markStalledEditTool` (#488) — the last hand-rolled per-session overlay map on `SessionDetector` — became an ordinary policy row. `stale` is evaluated before `ripe`, so a hold that is both over and not yet ripe is dropped rather than left waiting for a due date that can never arrive. The follow-up fold merged the policy map and order slice into one ordered table, added `session.TierOf` so a signal's tier is declared once instead of restated by every rule that reads it, and stamped provenance off a structural signal rather than comparing reason prose.
- **fswatcher reconcile sweep (#1248, #1286).** fsnotify's macOS kqueue backend discovers new files by diffing a directory listing rather than receiving a per-file notification, so a creation can be missed outright — 660 instrumented runs delivered the linked new-session event every time (worst case 9.9ms), which is why neither a longer deadline nor a sleep would have helped. `Watch` now runs a periodic sweep that re-walks the tree and reports what fsnotify didn't: a transcript with no emission recorded becomes an `EventNewSession`, one whose size moved becomes an `EventActivity`. Every emission goes through a new `emit()` that records the reported size, so in the healthy case the sweep finds nothing to say and stays silent — notifications remain the fast path.
- **fswatcher registration reporting (#1255, #1279, #1289).** `addExistingDirs` discarded the result of every per-subdirectory `watcher.Add`, then called `signalReady()` unconditionally, so `Ready()` reported the tree armed over a subtree it was not watching. Both tree scans now route through one `addWatch` helper that reports a rejected registration via the `Logger`, per Key Conventions' logged-not-propagated rule, and stays deliberately non-fatal — one unreadable directory must not strand the whole watcher, which is why the error was discarded in the first place. The review pass then capped the logging: every failure mode this targets (EMFILE, `fs.inotify.max_user_watches`) is process-global, so once one trips mid-scan every remaining `Add` fails and one line per directory becomes tens of thousands per boot, rotating out the lines that name where the budget ran out. A directory removed between being enumerated and being armed returns ENOENT and is not a blind spot — nothing is left under it to observe — so it is neither counted nor reported.
- **`lsof` timeout (#1307).** `anyLiveOutputWriter` ran `lsof` under a 2s timeout and discarded the error, so a timeout was indistinguishable from "no live writer". The doc comment called that "the safe (don't pin forever) degradation", but the caller responds to a dead verdict with `PurgeDeadBackgroundProcs`, which purges from the tailer *and* persists through `saveLedger` — so the staleness does not self-correct. The correlation runs the wrong way too: `lsof` walks every process on the machine, so it is slowest exactly when the machine is busiest, which is when long-running background work is most likely.
- **Stalled-edit threshold (#1130, #1132).** `markStalledEditTool` set `OpenToolStalled` once a permission-gated edit tool had been open for `staleWorkingRefreshInterval` (5s) and rule 1b routed that straight to `waiting`, but 5s is a *poll cadence*, not a "a human is looking at a prompt" threshold. Edit tools are usually near-instant (median ~0.1s, mean ~1.4s) with a real long tail — legitimately-executing, prompt-free edits of 14–16s have been observed — so the gate sat inside that tail. A named `stalledEditToolThreshold` (30s) sits past it; the #488 hook-unavailable path still trips on a genuinely held prompt.
- **macOS hidden-panel rendering (#690, #1134).** With the panel closed, `orderOut()` kept the `NSHostingView` window-attached, so the whole SwiftUI session list continued animating and laying out off screen: the working-dot `repeatForever` breathe re-rendered at frame rate and every coalesced WebSocket flush (10/s under any working session) re-laid-out the full non-virtualized list. `MenuBarController` now attaches the hosting controller only while the panel is shown, and `SessionManager`'s coalescing window is visibility-tiered — 0.1s visible (unchanged), 2s hidden — so the consumers that matter with the panel closed (menu-bar quota bars, context-pressure alerts, the debug-state file) stay fresh without riding the full render path.
- **Master notification toggle (#1183, #1202).** The gate moved to `SessionManager.sendNotification`, the funnel where both the `UNNotificationRequest` (banner + sound) and the separate `SoundPlayer.speak` call sit — one guard silences every channel and no future caller can route around it, which matters most for the TTS path since it bypasses `UNNotificationContent` entirely. "Key absent" falls back to the per-event OR: an install predating the toggle (#940) that hasn't opened Settings since has no stored value, and silencing those would be a worse regression than the bug.
- **Waiting cues past the display tail (#1150, #1155, #1159, #1163).** `ExtractQuestionSnippet`/`ExtractWaitingCue` only saw `LastAssistantText`, tail-truncated to 200 runes for display. The claudecode parser now scans a bounded window of the *full* assistant text and carries the verdict as a per-pass `PendingWaitingCue`, threaded `ParsedEvent` → tailer state (+ledger, restart-safe) → `SessionMetrics` → `TailerToDomain` → domain metrics, OR'd into `IsWaitingForUserInput`. Display truncation is unchanged, so the sidebar/tooltip contract is preserved. Codex then mirrored it in `parseCodexMessage` with no domain or tailer changes, since the plumbing was already adapter-agnostic.
- **Question marker → waiting (#1138, #1145).** The parsed `irrlicht-question` marker fed only the display headline while the classifier relied solely on `IsWaitingForUserInput()`, whose prose heuristics see only the truncated tail — so on a long final message the headline showed a pending question while the state contradicted it (observed on real session 71f27332). `SessionMetrics.PendingQuestionMarker` is set in the single tailer→domain `Convert` seam and only from a real `TaskQuestion` marker, never the `away_summary` recap or the `LastAssistantText` fallback, both of which also populate `QuestionHeadline`.
- **Topic-prefixed question headlines (#1142, #1146, #1186, #1193).** Two production paths converge on one output shape. The marker path bumps the `irrlicht-question` instruction to v3 asking for `<topic>: <question>` directly, routed through a new `CompactQuestionVerbatim` kind so a multi-sentence marker keeps its topic prefix instead of losing it to sentence selection. The regex path derives a 3–5 word topic from the session's first user prompt (slash-command-stripped, whitespace-collapsed, word-boundary-cut, rune-capped) and joins it to the extracted question, re-capped through the verbatim kind so topic and question share one budget and the *question tail* is trimmed, never the topic. The `~70` char cap relaxed to a soft `~90` — clarity over brevity — which survives to the UI because daemon-side compaction caps at 200 runes and the em-dash/semicolon/colon separators are not sentence terminators. Marker key and sentinels are untouched, so `patchManagedBlock` upgrades installed v1 blocks in place on the next daemon start.
- **Hook endpoint resolution (#1178, #1207, #1215, #1241, #1216, #1240).** `core/pkg/daemonaddr` is the single source of truth for the bind address and the loopback URL same-machine clients should use. Resolution is a pure function of the environment on purpose: the installers run from permission `Apply` closures inside adapter packages constructed before the TCP listener exists, so there is no resolved address to thread down to them. `irrlicht-focus` needed a second source — `ClientURL` prefers an explicit `IRRLICHT_BIND_ADDR`, else the address the running daemon published to `<IRRLICHT_HOME>/irrlichd.addr`, else the default — because a client cannot assume it inherited the daemon's environment: the macOS app plants the variable only in the daemon child's environment and does not launch `irrlicht-focus` at all. The three obligations (an install writes the resolved port; an entry left by a daemon on another port is rewritten in place with no duplicate matcher group; uninstall is not port-scoped) were encoded twice verbatim across two adapters' `hookport_test.go`, so they moved into `contracttesting.AssertHookEndpointFollowsBindAddr` — the shape `core/internal/contracttesting` exists for, with `AssertPermissionGated` as precedent.
- **ETA convergence (#977, #1211, #1223, #1228).** `ForecastTaskCompletion` splits into `ObservedRoundRate` (the measurement plus the observation count backing it) and `BlendRoundRate` (Bayesian shrinkage toward the corpus prior, weighted by that count), so the first measured round nudges the estimate and the fifth largely replaces the prior; #753's zero-round bootstrap is untouched, so a number still appears at the very first marker. Re-measured with `tools/eta-research` over 398 transcripts / 116 episodes against the shipped prior-bootstrap: MAE 241.6m → 195.5m, median absolute error 25.9m → 21.7m, median relative 100% → 96%, jitter 2.4m → 59s. Separately, the age/stale/title preamble that each ETA-chip branch rebuilt by hand (3 branches per frontend, 6 sites, each with a bare `180` literal) collapsed into one `etaChipHeader` helper per frontend, with the threshold named in both and cross-referenced to the daemon's `session.TaskEstimateGraceAge`; the macOS snapshot baselines are byte-identical.
- **Replay sidecar pairing (#1320, #1341).** `resolveInputPaths` only probed the legacy `<transcript-stem>.events.jsonl` spelling, but every sidecar in `replaydata/` is a plain `events.jsonl` beside its transcript — so `os.Stat` always failed, `useSidecar` stayed false catalog-wide, and both fixture drivers replayed all ~380 recordings transcript-only. `applyHookEvent` was therefore never reached over a real recording, which is how the hook→signal mapping could drift without moving a single golden, and why "no goldens moved" was vacuous evidence on the PR that introduced the drift. Probing the sibling name turns sidecar mode on catalog-wide.
- **Shared hook-name → `SignalKind` table (#1320, #1323).** The mapping was a switch in `SessionDetector.HandlePermissionHook` and again in the replay harness's `applyHookEvent`, and the two had drifted: the daemon holds a permission signal on `PermissionRequest` *and* `PreToolUse`, the harness recognized only the former and fell through `default: return`. `replaydata/` carries two `PreToolUse` events, each followed within ~100ms by a `PermissionRequest` producing the same hold — so the paths agreed by luck. The table did not land next to the hook-name constants in the claudecode adapter as proposed, because `core/architecture_test.go` bars `application/services` from importing `adapters/inbound`.
- **Security sweep (#1196, #1247, #1250, #1252, #1253, #1259, #1260, #1262, #1274, #1293, #1296).** The BLOCKER was Codex's hook receiver passing `transcript_path` from an HTTP body straight to `os.Open`, letting any local process able to reach the hook port steer the daemon into reading a file outside the `~/.codex/sessions` tree the `transcripts` permission scopes consent to; `confineToSessionsDir` now requires a `.jsonl` rollout resolving inside `$CODEX_HOME/sessions`, resolves symlinks before the containment check so a link planted inside the tree cannot point out of it, and rebuilds the path from the trusted root so no caller-controlled string reaches the open. CodeQL's four alerts were three workflows missing a `permissions:` block plus one `go/path-injection` whose existing `filepath.Rel` + `HasPrefix` confinement is not a shape the query recognizes as a sanitizer, so it got a sink-local guard as defense-in-depth. On dependencies: nothing in this repo ever moved one except a GitHub security alert, which is alert-driven and one-shot — postcss was patched in one web tree and left stale in the other (#1225), and `x/net` sat on v0.55.0 carrying GO-2026-5942 since its one security bump. Both surfaced by `security-scan.sh` rejecting an unrelated push, which is the worst possible time to find them and the reason a chronically-red gate trains people to reach for `--no-verify`. Dependabot now covers every ecosystem weekly, `security-scan.sh` derives its module list from `go work edit -json` so it cannot disagree with what the toolchain builds (an empty parse hard-fails rather than looping over nothing and reporting a pass), and the `go` directive floor moved to 1.25.12 — a floor rather than a pinned `toolchain` line, because pinning would force one exact toolchain download on every contributor and CI job to fix one machine's staleness.
- **Skill-file linting (#1209, #1280, #1290).** `tools/skill-lint.sh` runs five checks over every `.md` under `.claude/skills/` plus any other tracked `SKILL.md`. Unresolved conflict markers and leftover `{{TOKEN}}` / `REPEAT:` / `OPTIONAL:` scaffolding are hard failures; the internal-reference, list-count and frontmatter checks warn until their noise floor is known (`--strict` promotes them). The checks read a prose view with fenced blocks, inline code spans and frontmatter blanked, because markdown that *documents* a marker is not markdown that *has* one. That blanking is also where the review pass found three silent-pass paths, each reproduced before fixing: an unclosed fence blanked every following line so one missing backtick defeated both ERROR checks and the file reported exit 0 — fence balance is now decided first and an odd count is itself an ERROR; an unterminated frontmatter bound its closing `---` to the first thematic break in the body and swallowed everything between; and frontmatter was blanked for the check that reads `description:`, the field the loader matches on. The rule the fixes encode: when a file cannot be parsed with confidence, degrade toward *more* checking, never less.

## [0.5.9] — 2026-07-15

### A correctness release: sessions no longer wedge at "working" after a background subagent, and agents whose session directories are relocated by an env var or config key are finally visible instead of silently absent

No new marquee surface this cycle. This one closes a set of gaps where Irrlicht either got a session's state wrong and stayed wrong, or never saw the session at all.

The headline is a regression introduced in v0.5.8: the `pendingBackgroundAgentCount` guard from #1037 could never release, because Claude Code serializes the count with `omitempty` — a zero is written as *absence*, never as an explicit `0`. So the release condition the guard waited for never occurred. Any parent session that spawned a single background subagent could never reach `ready` again for the life of that tailer. v0.5.8 traded a false-`ready` for a permanent false-`working`; this release makes the guard actually release.

The rest is discovery and accounting. Three agents honored environment variables and config keys that relocate their session root, and Irrlicht read none of them — so setting `VIBE_HOME`, `KIRO_HOME`, or Vibe's `[session_logging].save_dir` made every session from that agent silently invisible, with no error and no log. All three are now read. Alongside that, the transcript tailer learned to notice a file rewritten in place rather than only one that shrank, which is the difference between resuming mid-record on top of stale state and re-reading correctly.

### Also in this release

**Added**
- The History Activity chart is now behind a beta toggle in Advanced Settings, default off, on both the web dashboard and the macOS app. The matrix is reconstructed from opt-in recordings, and a never-recorded bucket renders identically to an idle one — so for anyone not recording it was a grid of blanks reading as "idle". Turning the toggle off while Activity is on screen backs out to the default chart rather than stranding the view. (#1080, #1075)

**Fixed**
- A Claude Code parent session no longer stays stuck at `working` forever once it has spawned a background subagent. Absence of `pendingBackgroundAgentCount` on an end-of-turn `turn_duration` line now normalizes to zero, and the count survives a daemon restart via the ledger instead of going inert. (#1098, #1076)
- Mistral Vibe sessions are found when `$VIBE_HOME` is set. Upstream honors the variable; the adapter hardcoded `~/.vibe` and found nothing. (#1108, #1095)
- Mistral Vibe sessions are found when `[session_logging].save_dir` is set in `config.toml`. Vibe writes that key into every installation's default config on first run as a resolved absolute path, so it is an inviting edit rather than an obscure knob. (#1123, #1115)
- Kiro CLI sessions are found when `KIRO_HOME` is set. Kiro CLI v2.3.0 added the variable; the adapter was authored after the sweep that wired the equivalent fix into `codex`, `claudecode`, and `pi`, and was missed. (#1074)
- Mistral Vibe token counts and cost no longer flatline at zero for the rest of a session after an in-place rewind. The parser's token high-water mark and todo reconciler now reset when the tailer detects a rotation, instead of computing a negative delta against the rewound session's smaller counters and clamping to zero forever. Vibe's auto-compact threshold also now reads the effective per-model value rather than the global default. (#1078, #1063)
- The tailer detects a transcript rewritten in place, not just one that shrank. A rewrite whose new size was greater than or equal to the last read offset previously took the incremental path — seeking to a stale offset inside a file whose earlier bytes had changed, resuming mid-record, and accumulating on top of pre-rewrite state. A fingerprint of the bytes ending at the resume point now catches this, and it is persisted so a rewrite landing while the daemon is down is caught on the next boot. (#1120, #1104)
- Open tool calls are cleared when a transcript rotates, so a call left open in the pre-rotation content can no longer keep a session pinned. (#1118, #1088)
- Mistral Vibe now forces the `waiting` state when it asks a structured question. Its tool is named `ask_user_question`, which the shared user-blocking matcher did not recognize, so Vibe fell through to the trailing-question-mark text heuristic instead. Its `write_file` tool is also now recognized as a permission-gated edit. (#1109, #1087)
- History control rows that ask to be hidden are actually hidden. An author `display: flex` on `.history-ctl-row` outranked the user-agent `[hidden]` rule, so all three per-chart toggles were silently inert — and two rows shipped the `hidden` attribute in the markup, so the default page load mis-rendered too. (#1101, #1079)

**Changed / Docs / Testing**
- `monitoring-surface.md` documents all 10 agent adapters; it previously covered 4. (#1092, #1090)
- The structural claims in `monitoring-surface.md` are now enforced as census tests, so the doc cannot drift from the adapters it describes without a test failing. (#1107)
- Five stale source comments were corrected and their remote annotations dropped. (#1111, #1097)
- The four duplicated copies of the `sessionsDir()` env-override helper were extracted into one. (#1094, #1085)
- `/ir:triage` gained an Observability axis with a cost-tiered instrument plan — it asks whether a reported behavior can be reproduced and observed with what exists today, which is the gap that blocks an agent before verifiability does. (#1093, #1091)
- The 2026-07-15 agent-release sweep was recorded, and false claims it surfaced across the source and docs were corrected. (#1072, #1077)
- The Kiro CLI rewind fork lifecycle was re-recorded, and the Vibe rewind driver verdict reconciled against replay. (#1105, #1124)
- The Vibe checkpoint-rewind daemon premise is scoped to the TUI path in `replaydata`, matching the ACP-only reachability the rotation fix depends on. (#1110, #1089)
- Model alias map re-synced against codeburn upstream: no changes this cycle.

### Technical appendix

- **`pendingBackgroundAgentCount` guard release (#1098, #1076).** #1037 (v0.5.8) added the guard; its release condition was observing `pendingBackgroundAgentCount: 0`, which never occurs. Across 1,698 observed `turn_duration` lines the value `0` appears zero times, while `1`–`13` appear 176 times and the field is omitted 1,522 times — it is value-driven, not version-driven. The fix normalizes absent → `0` in `claudecode/parser.go`, scoped to `turn_duration` only. That scoping is load-bearing: `stop_hook_summary` shares the same `turn_done` branch but never carries the field (0 of 88 observed lines), so absence there means "no information", not "zero" — conflating them would clobber a live non-zero count on every stop-hook event and re-open #1036. Two tests exist purely to lock the scoping. Part 2 persists the count in `LedgerState` alongside `BackgroundProcs` (#445) and `LastEventType` (#649), because a restart resumes at `LastOffset` and processes zero lines, which left the guard inert on every restart. No schema bump.
- **In-place rewrite detection (#1120, #1104).** `TranscriptTailer.TailAndProcess` had one rotation check, `fileSize < t.lastOffset`. The fix hashes the up-to-512 bytes ending at `lastOffset` after each pass and re-hashes that window before trusting the offset on the next. The soundness argument is one line: an append never rewrites bytes below `lastOffset`, so a matching window means a genuine append and a mismatch means the consumed prefix was rewritten — routed through the same reset-and-replay-from-byte-0 path a shrink already used. A newline-boundary probe was rejected as insufficient (the prefix is corrupt whether or not the stale offset lands on a boundary); inode identity was rejected as the wrong signal (an in-place rewrite keeps the inode, and reading it needs build-tagged files on a platform-neutral package). Failure modes are asymmetric by design: a pre-#1104 ledger carrying an offset but no fingerprint, and an unreadable window, both fall back to historical resume-at-offset behavior — a false positive costs a full re-read, a false negative is what `main` did. The fingerprint is persisted in `LedgerState` so a rewrite landing while the daemon is down is caught on the next boot. Because `resetAccumulatorsForRotation` is the only caller of `ResetForRotation()`, #1063/#1078's `rotationResetter` opt-in inherited this blind spot exactly — those fixed what happens *on* a detected rotation, not detection itself.
- **`openToolCalls` on rotation (#1118, #1088).** #1088 was a verification task over four narrow relocation/prune edges, none known broken. Three proved not real and are now pinned by lock tests plus documented evidence: delete-then-create ordering during relocation; subagent relocation detection (unreachable); prune vs. cumulative totals. The fourth was real: `resetAccumulatorsForRotation` cleared every other per-file accumulator but not `openToolCalls`. Re-reading from byte 0 re-inserts every surviving `tool_use` by id and the map is id-keyed, so that much is idempotent — what it cannot fix is a call left open in the pre-rotation content, which no surviving line re-inserts or closes. Fixed with a regression test. The headline relocation finding from parent issue #1065 was already solved in #877 and is untouched.
- **Vibe rotation parser reset (#1078, #1063).** Vibe's parser tracks a token high-water mark (`lastPromptTokens`/`lastCompletionTokens`) derived from `meta.json`'s session-cumulative counters and emits each turn's delta. Previously unreachable because Vibe's `/rewind` always forked a new session directory — 2.19.1 made it reachable via the ACP path only: `_overwrite_messages_sync` (tempfile + `os.replace`) is gated on `inplace=True`, which the TUI does not pass (defaults to `inplace=False` → forks) but ACP does, and ACP shares the session directory. Without a parser-side reset the stale high-water mark computes a negative delta, both values clamp to zero, and `emitContribution`'s early return skips updating the mark — so every subsequent `turn_done` repeats the clamp. The fix adds an optional `rotationResetter` interface (`ResetForRotation()`) the tailer type-asserts for, a no-op for the six other adapters sharing the tailer. Vibe's implementation resets the token high-water mark and the `TodoReconciler` — the latter because its synthetic per-todo task IDs are assigned in lockstep with the tailer's `taskSeq`, which is already reset to 0 on rotation, so leaving `nextID`/`idByKey` stale would desync the two ID spaces. Deliberately not reset: `path` (the file does not change across an in-place rewrite) and `sidecarCache` (self-invalidates via its own mtime/size check).
- **Vibe `$VIBE_HOME` (#1108, #1095).** Settled against the installed `mistral-vibe` 2.19.1 package two independent ways — source read of `vibe/core/paths/_vibe_home.py` and executing that same installed code. Upstream honors the variable; the adapter's contradicting in-repo claim was wrong and the changelog was right.
- **Vibe `save_dir` (#1123, #1115).** `vibe/core/config/models.py:58-63` — `save_dir` defaults to `SESSION_LOG_DIR` (`$VIBE_HOME/logs/session`) and, when set, *replaces* the root rather than layering under it. `vibe/core/session/session_logger.py:56-76` writes `<save_dir>/<prefix>_<ts>_<id>/`, holding the `messages.jsonl` + `meta.json` pair the adapter watches. #1115 asked for a worth-fixing judgement first: `cli/cli.py:133-141` (`bootstrap_config_files`) writes a default `config.toml` on first run with `save_dir` already spelled out as a resolved absolute path, so the key sits in every installation's config. That same fact makes the fix low-risk — in the common case the configured value equals what Irrlicht already computed, so the read is a no-op. Without it, the fswatcher blocks in `waitForRoot` on a path that never appears, indistinguishable from "no vibe sessions exist".
- **Kiro `KIRO_HOME` (#1074).** Follows `1165dcdf` ("honor agent-CLI env vars for relocated session dirs", #349/#362), which wired the same fix into `codex` (`CODEX_HOME`), `claudecode` (`CLAUDE_CONFIG_DIR`), and `pi` (`PI_CODING_AGENT_SESSION_DIR`); kirocli was authored later (#590) and missed. `sessionsDir()` now reads `KIRO_HOME`, rejects non-absolute values with a log (same as siblings), and joins `sessions/cli` onto an absolute override; the default stays home-relative `.kiro/sessions/cli`. The false comment claiming "Kiro documents no env var that relocates the session root" — already false when written — is deleted. kirocli had no adapter tests at all; a table test modeled on `codex/adapter_test.go` is new. The `transcripts` permission's consent copy no longer hardcodes `~/.kiro/sessions/cli/`. Caveat carried forward from the PR: the `sessions/cli` append is **not** docs-confirmed — kiro.dev's settings reference says `KIRO_HOME` overrides the `~/.kiro` directory "used for … sessions" without stating whether sessions live directly under it or under a subdirectory. The append was implemented by analogy with `CODEX_HOME` (identical shape) rather than guessing a flat layout.
- **Vibe tool-name matchers (#1109, #1087).** Two shared matchers used exact equality and did not know Vibe's snake_case names. `ask_user_question` is Vibe's structured question tool (live in 2.19.1 `tools_available`), but the user-blocking set was `{AskUserQuestion, ExitPlanMode, question}` — the `question` entry matches a tool literally named `question`, not a substring — so Vibe never fired rule 1 (`NeedsUserAttention`). Fixed in both copies: `core/pkg/tailer/tailer_config.go` and `core/domain/session/metrics.go`. The duplication is kept deliberately — `isUserBlockingToolName`'s doc comment records that it is kept local to the tailer to avoid a domain-package import, and that rationale is intact (no production file in `core/pkg/tailer` imports `domain/session`; only its tests do). Both sites now carry an explicit KEEP-IN-SYNC cross-reference and twin tests pin both sets. Separately, `write_file` was added to `isPermissionGatedEditTool`: upstream's v2.14.0 `search_replace`→`edit` rename had silently opted `edit` into the OpenToolStalled heuristic with no change on our side, while `write_file` never matched `write`. Because that matcher is shared, every adapter under `core/adapters/inbound/agents/` was re-checked against the doc comment's "no adapter names a long-running tool with one of these spellings" claim.
- **History `[hidden]` (#1101, #1079).** `.history-ctl-row` sets an author `display: flex`, which outranks the UA `[hidden] { display: none }` rule, so every `el.hidden = true` flipped the property and left the row on screen — `syncHistoryRangeRow`, `syncGranularityRow`, and `syncDoraProjectRow` were all silently inert. `#history-dora-row` and `#history-granularity-row` ship the `hidden` attribute in `index.html`, so the default page load mis-rendered too; `#history-chart` had the same shape with an author `display: block`, so `syncHistoryMatrixVisibility`'s `canvas.hidden` never took effect. Fixed with two scoped hatches mirroring the existing `.history-matrix-scroll[hidden]` precedent — the one element that already worked because someone hit this exact bug there and patched it locally while the siblings were missed. `#history-chart[hidden]` needs the id to win the cascade (1,1,0 beats `#history-chart`'s 1,0,0). Deliberately not a global `[hidden] { display: none !important }` reset: that would change every element currently relying on the buggy behavior and wants its own sweep of `.hidden =` call sites first. The whole `platforms/web/` tree was swept — DOM `hidden` toggling happens exclusively in `historyTab.js` (12 call sites), everything else hides via `classList`; of the 12, the 4 fixed here were the only unhatched ones. This is a real visible change: rows users currently see start disappearing, per each helper's stated intent.
- **Activity chart gate (#1080, #1075).** A plain local display preference, `enableActivityChart`, default off, on both frontends. Unlike the task-eta (#558) and backchannel (#724) activations it sits beside in Advanced Settings, nothing is installed — no `ActivationClient`, no daemon reconcile, no `.onAppear` mirror; the daemon still serves `chart=state` unconditionally. Web: `SETTINGS_DEFAULTS` plus an Advanced Settings row with the existing `beta-badge`, split deliberately into two halves — `syncActivityChartVisibility()` hides `button[data-chart=state]` and rides `applySettings()` alongside the other reflect-onto-DOM toggles, while `leaveActivityChartIfSelected()` hangs off the per-key effect path next to `SOURCE_SETTING_KEYS` (a first draft had both in `applySettings()`, which meant editing `relayUrl` fired a history fetch). The button ships `hidden` in `index.html` so a default-off gate never flashes it. macOS: `@AppStorage("enableActivityChart")` plus `LeadingToggle(beta: true)`, with `HistoryTab.visible(activityEnabled:)` filtering the picker per the existing `visibleCharts` precedent. Both platforms reset the selection when the gate is turned off while Activity is live (web → `cost`, macOS → `.usage`); on macOS this is reachable in normal use since Settings is a separate window. A `.history-seg button` separator swap from `border-right`/`:last-child` to `border-left`/`:first-child` renders identically with all buttons shown but stops a hidden last button stranding a border against the fieldset edge.
- **`/ir:triage` Observability axis (#1093, #1091).** Verifiability names the *measurement*; Observability asks whether the *instrument* exists — ✓ Verifiability with ✗ Observability is the case the axis is built for. One deliberate deviation from #1091 as filed: a cost gate rather than a hard fail to `needs-info`. Low (instrument exists, just run it) and Medium (extend an existing surface — new `lifecycle.Kind`, metric field, snapshot scene) leave the verdict unchanged and land the plan in the brief as the ticket's first step; only High (the rig outweighs the fix) routes to `needs-info` plus a child issue. The skill's standing "never propose solutions" contract gets an explicit carve-out, stated in both the opening paragraph and "What to leave out" so the two cannot drift: triage may prescribe the instrument, never the fix. The altitude test: if your Instrument line would survive being pasted into a different fix for the same bug, it is the right altitude.

## [0.5.8] — 2026-07-15

### Mistral Vibe becomes a fully supported agent, the Activity Matrix lands on macOS, and a long sweep of session-lifecycle fixes closes the gaps where a session could silently stall in the wrong state

### Highlights

#### Mistral Vibe is now a supported agent

![The Irrlicht dashboard listing three sessions in one project — a Codex session on gpt-5.6-terra, a Claude Code session on opus-4-8, and a Mistral Vibe session on mistral-medium-3.5, each with its own context bar and running cost](assets/releases/v0.5.8/mistral-vibe-adapter.png)

Irrlicht now watches [Mistral Vibe](https://github.com/mistralai/mistral-vibe) sessions the same way it watches Claude Code, Codex, and the rest: working/waiting/ready state, the model chip, the context bar, running cost, task summaries, and backchannel control all work out of the box. No configuration — start `vibe` in a project and it shows up.

**Why it matters:** if you run Vibe alongside your other agents, it no longer sits invisible in a terminal you have to remember to check.

(#921)

#### The Activity Matrix comes to the macOS app

![The Activity Matrix in the macOS History panel — a grid of projects down the left and time buckets across the top, each cell a stacked working/waiting/ready mini bar, with Export CSV and Export JSON buttons](assets/releases/v0.5.8/activity-matrix-macos.png)

The Activity Matrix — a projects × time grid showing when your agents were working, waiting on you, or idle — shipped web-only in v0.5.7. It is now a top-level History tab in the macOS app too, zoomable across nine granularities from one minute to one year, with CSV and JSON export.

**Why it matters:** the menu bar app was the one place you could not see your own activity history, which is where most people actually live.

(#1038, #1028, #1047, #1046)

### Also in this release

**Added**
- macOS: the CO2 chart gained the same "How is this calculated?" link to the CO2 Methodology page that the web dashboard already had, and it stays visible in the empty-data state. (#1035, #1029)
- The task-summary header button is now a strict two-state toggle — collapsed, or waiting-only — instead of a noisy expand-all that flattened every session's summary into a wall of text. Sessions pop open and closed automatically as they enter and leave the waiting state. (#993, #985)

**Fixed**
- Codex subagent rollouts now link to their parent session instead of appearing as unrelated top-level sessions. (#1055, #1050)
- Codex accounts that report only a single 7-day quota window no longer get a phantom 5-hour bucket invented alongside it, and the macOS and web copy no longer promises a fixed 5h/7d pair. (#1052)
- A parent session no longer flips to ready while one of its background subagents is still running — Claude Code's own `pendingBackgroundAgentCount` is now an independent hold condition alongside the file-based check it used to race against. (#1037, #1036)
- Non-Claude adapters (mistral-vibe, aider, antigravity, gemini-cli, kiro-cli, opencode) no longer fall back to reading your `~/.claude/settings.json` for a model name, which could surface an unrelated Claude Code session's model on a Vibe session. (#1022, #1019)
- The waiting pill no longer truncates mid-question at a hard 70-character cut, and falls back to a scored sentence when a session ends a turn without a literal question. The separate purple "intent" pill is gone on both platforms. (#1004, #979)
- A session's first turn is no longer swallowed when the daemon discovers it late, or when it is a child session — the missing ready→working step is synthesized instead of collapsing the turn. (#1010, #1000, #999)
- Backchannel state is now re-keyed across presession reconciliation, so a session that is discovered before its process is identified keeps working control instead of silently losing it. (#1007, #1001)
- Cold-start session discovery is now bounded: the filesystem watcher arms a root watch and scans newest-first instead of walking an unbounded history. (#1011)
- A tracked pre-session is no longer reaped until its PID is confirmed dead. (#994)
- History's concurrency charts resolve each project once per scan and cache it, instead of invoking git per request. (#1058, #1049)
- A session whose only recorded transition is still active is now counted in the concurrency series instead of vanishing from the chart. (#990, #983)
- Idle Mistral Vibe sessions retry cwd/project resolution instead of staying unattributed. (#1031)
- Homebrew: the cask uses the symbol form `depends_on macos: :ventura`, silencing the deprecation warning Homebrew printed on every `brew upgrade`. (#1053)

**Changed / Docs / Distribution**
- Two macOS snapshot references drifted by a toolchain antialiasing change were regenerated. (#1044)
- `ir:test-mac` now stamps the dev version string into the replace-mode Info.plist, so a dev build is identifiable in the GUI. (#1006)
- onboarding-factory: teardown now polls instead of sleeping, daemon.log lines are classified, and a known-seams document records the gaps that are deliberate. (#1025)
- onboarding-factory: the TUI-dialog-dismiss poll shared by several drivers moved into `_lib/drive`, and mistral-vibe's tool-permission step waits on a condition instead of a fixed sleep. (#1014, #1008)
- CI: the star-history chart commit routes through a PR, and its stargazer fetch uses a PAT instead of `GITHUB_TOKEN`. (#1015, #1013)
- `/ir:exec` docs: `[mode] <N>` invocation and auto mode documented; the skill now requires implementing and verifying a feature across every frontend it touches; Phase 4's self-assign is a verified precondition rather than a best-effort step. (#1023, #991, #1030, #1027)

### Technical appendix

- **Mistral Vibe adapter (#921):** a full agent column — Go adapter under `core/adapters/inbound/agents/vibe/` plus the complete onboarding-factory matrix column (44 scenario cells, driver, recordings). `Source` is `FilesUnderRoot` on `~/.vibe/logs/session` with `SessionIDFromPath`, since the transcript filename is the constant `messages.jsonl` and the session id is therefore the parent `<session-id>` directory. The adapter was verified against a real `~/.vibe` transcript rather than the AI-generated handover doc, which was wrong on two points now corrected: tool calls use the OpenAI nested `function.name` shape (not a flat `name`), and `vibe` is a Python console-script whose `comm` is the interpreter — so an `ExactName{"vibe"}` process match would never fire and it needs a `CommandPattern` on the command line instead. cwd, model, context window, and token counts come from the sibling `meta.json` sidecar (`config.active_model`, `config.auto_compact_threshold`, `stats.context_tokens`), memoized by (mtime, size), since the JSONL itself carries no timestamp, cwd, model, or usage. `SplitsQueuedFollowUpTurns` opts into the queued-turn boundary detection (#988) because vibe's `message_queue.py` drains a mid-turn follow-up synchronously the instant the prior turn's `agent_running()` clears — a genuinely distinct turn with no observable ready gap.
- **Activity Matrix on macOS (#1038, #1028):** the daemon's `chart=state` API was already correct and fully tested from v0.5.7; nothing on the macOS side ever consumed it, and the v0.5.7 changelog did not disclose the gap. Adds `HistoryStateResponse` (a sibling to `HistoryYieldResponse`/`HistoryDoraResponse`, matching the wire shape 1:1) and `HistoryGranularity` (the nine-step 1m..1y zoom that replaces range/start/end entirely for this chart, mirroring the daemon's own `chart=="state"` special case). Activity is a top-level tab rather than nested under Metrics because it has no Range/Group at all. `HistoryActivityContentView` pins the project-name column beside a horizontally-scrollable grid — SwiftUI has no built-in two-axis sticky-header grid, so only the row-label column is pinned in this pass, a deliberate v1 scope reduction. Cells scale against the busiest cell in the whole grid, not per-row. Tooltips go through the app's own `.tooltip()` rather than SwiftUI's `.help()`, which does not render inside the `NSPanel`.
- **Activity Matrix cleanup (#1047, #1046):** live QA of the new macOS tab surfaced four bugs in `chart=state`, two of them shared with its `chart=agents` sibling. A session with no recorded CWD was labeled "unknown" unconditionally inside the concurrency tracker, unlike every other chart, which only surfaces "unknown" past a 10%-of-window-total share — the substitution moved out to `resolveUnknownConcurrencyProject`/`resolveUnknownStateProject` so it reuses the existing share-based rule. `buildStateResponse` never capped project rows, so every project with any historical activity appeared, including years-old one-off worktree sessions; capped to the busiest 8 (`historyStateProjectLimit`) with `ByState` pruned to match. `concurrencyProject()` did a raw `filepath.Base(cwd)` with no git-root resolution, so a session run inside `.claude/worktrees/<N>-<slug>/` was keyed as its own project instead of folding into the real repo; now wired through `git.Adapter.GetProjectName` via a `concurrencyProjectResolver` interface, memoized per scan (#1058 extends that memoization across concurrent history requests so git is invoked once per CWD). `HistoryActivityContentView` was the one view in `HistoryView.swift` not constraining its width with `.frame(maxWidth: .infinity)` and overflowed the fixed 380pt panel; the regression test hosts the view through the real nested ScrollView chain, since the existing `host()` helper did not reproduce the bug.
- **pendingBackgroundAgentCount hold (#1037, #1036):** the file-based `hasActiveChildren` check loses a short race when a child's transcript finishes and is reclassified to ready (and cleaned up) moments before Claude Code delivers the task-notification that would give the parent a reason to keep working. Claude Code's own `turn_duration` system event already reports `pendingBackgroundAgentCount`; it is now parsed and folded into `holdParentForActiveChildren` and `reevaluateParent` as an independent OR condition alongside the existing check.
- **Non-Claude model fallback (#1022, #1019):** `getDefaultModelFromConfig`'s switch only special-cased "pi" and "codex", so every other adapter fell into a catch-all default that read the operator's `~/.claude/settings.json`. A mistral-vibe session whose `meta.json` sidecar had not been written yet (the window right after a `/clear` rotation) would surface an unrelated claude-code session's model name instead of staying empty.
- **Waiting pill (#1004, #979):** the summary fell back to the raw first prompt cut at a period, and the question box truncated an already-correctly-extracted question at a hard 70-rune cut, sometimes chopping off the actual question. The daemon's safety bound rises to ~200 runes, a shared heuristic sentence-scorer covers the case where no literal question exists, and the pill passively upgrades from Claude Code's own `away_summary` recap once it arrives. Presentation-wise the separate purple "intent" pill is deleted on both platforms — the surviving orange/waiting pill is the only textual element and shows only while waiting, so a finished session shows no textual pill by design.
- **Waiting-only summary mode (#993, #985):** replaces the expand-all/collapse-all toggle with a strict two-state toggle — collapsed (unchanged) and waiting (summary/question block shown only for sessions whose `state === 'waiting'`), computed live off session state so a session transitioning in or out of waiting pops open or closed automatically instead of relying on a stale snapshot. Web keeps its per-row manual chevron as a separate row-scoped concern layered on top of the global mode; macOS has no per-row toggle, so the mode alone drives `summaryBlock` visibility.
- **First-turn synthesis (#1010, #1000, #999):** a session discovered after its first turn had already begun never emitted the ready→working transition, collapsing the turn; the daemon now synthesizes the swallowed step, for late-discovered top-level sessions and for child sessions alike.
- **Backchannel re-keying (#1007, #1001):** both `BackchannelEngine`'s edge state and the terminal-observer/session state were keyed on an identity that changes when a presession reconciles into a real session, so control silently detached at reconciliation; both are now re-keyed across the transition.
- **Cold-start discovery latency (#1011):** the fswatcher arms a root watch and scans newest-first, bounding the time to first discovery instead of walking an unbounded transcript history.
- **Codex rollout linkage (#1055, #1050):** derives Codex thread identity and subagent parent linkage from rollout session metadata, and defers zero-byte child create events until their header is readable, preventing a child from flickering as a top-level session before its parent link is known.
- **Codex 7d-only quota (#1052):** preserves the provider-emitted single 7-day window rather than inventing a missing 5-hour bucket, with parser and web-label regressions pinning the current payload shape.
- **Concurrency project caching (#1058, #1049):** raw-CWD project resolution now persists on the daemon-lifetime concurrency tracker, with a cache-miss guard so concurrent history requests invoke git once per CWD rather than once per request.
- **Sole still-active transition (#990, #983):** a session with exactly one recorded transition and no later event vanished from both `AgentsSeries` and `StateSeries`; its still-active interval is now counted. Found during the v0.5.7 Activity Matrix work and filed separately at the time.
- **Homebrew cask (#1053):** Homebrew deprecated the string-comparison form `depends_on macos: ">= :ventura"`; the bare symbol already means "Ventura or newer", so this is behavior-preserving. `brew style` reports no offenses on the new form.
- **onboarding-factory (#1025, #1014, #1008):** teardown-wait polls replace fixed sleeps, daemon.log lines are classified rather than dumped, a known-seams document records which gaps are deliberate, the TUI-dialog-dismiss poll shared across drivers is extracted into `_lib/drive`, and mistral-vibe's tool-permission step waits on a condition instead of a sleep.
- **`/ir:exec` (#1023, #991, #1030, #1027):** documents the `[mode] <N>` invocation and auto mode, requires a feature to be implemented and verified across every frontend it touches (the gap that let the Activity Matrix ship web-only), and makes Phase 4's self-assign a verified, retry-once, surface-and-pause precondition rather than a best-effort step.
- **Model alias map:** re-synced against codeburn's `BUILTIN_ALIASES` with no changes — the only upstream addition is a `gpt-4.1` self-alias that is a no-op for us and stays deliberately omitted.

## [0.5.7] — 2026-07-13

### History gains three new lenses — agent activity over time, DORA metrics, and CO2 equivalents — alongside a major flaky-test cleanup, non-English waiting-cue detection, and a wave of accessibility and mechanical-quality fixes

### Added
- Activity Matrix chart in History (`chart=state`) — a projects × time-bucket grid of working/waiting/ready agent counts, zoomable across nine granularities from 1 minute to 1 year. (#981, #986)
- DORA metrics in History — Deployment Frequency, Lead Time for Changes, Change Failure Rate, and MTTR as a new Metrics section on both macOS and web, computed on request from the selected project's git repo. (#951, #959)
- CO2 equivalent reference lines on the History CO2 chart (a web search, a phone charge, a flight, a tree-year, …), plus a "CO2 Methodology" docs page citing the source for every figure. (#952, #955)
- Non-English question and waiting-cue detection — sessions ending a turn in German, Spanish, French, or Portuguese now correctly register as waiting on you instead of only ASCII/English cues. (#939)
- Cache-bloat badge now shows the percentage above the project's baseline, not just an arrow. (#949)
- macOS: a single "Enable notifications" master toggle gates all three per-event notification rows instead of always showing them. (#947)
- onboarding-factory: interrupt and reset_session driver actions implemented for antigravity and kiro-cli. (#970, #935, #972)

### Fixed
- WCAG-AA contrast failures in summary/question pills on macOS and web, in both light and dark mode — some combinations measured as low as 2.03:1 against the 4.5:1 minimum. (#984, #987)
- CO2 chart reference-line labels overlapping each other on a dense axis; the near-invisible methodology icon is now a clearly visible "How is this calculated?" link. (#980, #982)
- DORA project picker could overflow the History panel with a long project name. (#969, #962)
- History tab's Range/Group controls closed a `<fieldset>` with a mismatched `</div>`, which HTML5 silently ignores rather than closing — later controls could end up nested inside the still-open fieldset. (#968, #958)
- Custom backchannel actions (e.g. `/compact`) never actually submitted — they typed the command but never appended a submit sequence. (#966, #963)
- Contrast fix for the comparison-badges documentation page, third attempt at satisfying an automated checker that appears to ignore alpha-compositing. (#961, #960)
- The ready→working "force-bounce" now logs a reason instead of silently flipping state with no visible cause in the events log. (#953, #957)
- A session starting a fresh background process right after settling to ready could immediately bounce back to ready, missing the new process's liveness hold. (#941, #937)
- A recurring family of `-race` test flakes, root-caused to a session-repository aliasing bug (a shared `*SessionState` pointer handed out by `Load()`), closed out for good across the services and e2e packages. (#973, #976, #965, #967, #975, #964, #956, #944)
- Swallowed exceptions in the web dashboard are now logged instead of silently discarded, so private-mode storage failures and dropped websocket frames are at least visible in the console. (#938)

### Changed / Docs / Distribution
- macOS Settings and History panels now share one header/toggle/spacing/width chrome; the History Filters dropdown is removed in favor of the existing drilldown, and the Menu Bar Icon segmented control now fills its row edge-to-edge. (#947)
- Internal: 13 functions taking 8+ positional parameters now take a doc-commented options struct instead. (#945)
- ~50 mechanical SonarQube maintainability findings resolved across Go, Swift, JavaScript, CSS, and Dockerfiles, plus 79 already-fixed findings closed via the SonarQube API after being suppressed in code but never marked resolved upstream. (#901 backlog: #932, #950, #960, #961)

### Technical appendix
- **Activity Matrix (#981, #986):** `ConcurrencyReader.StateSeries` reconstructs per-project, per-state bucketed counts from lifecycle recordings — working/waiting are peak-concurrency-per-bucket (same semantics as the existing agents chart, just split by state); ready is a per-bucket transition histogram, since ready has no duration to be concurrent in. `sessionTimeline.activeIntervals` is refactored onto a shared `stateReconstruction` so the merged (agents) and per-state (state) views can never drift apart, verified behavior-identical against the existing `AgentsSeries` test suite. `chart=state` replaces its old 501 stub and resolves its window from a named `?granularity=` step instead of `?range=`/`?bucket=`; month/6-month/year use an averaged bucket width rather than true calendar boundaries — a deliberate, documented approximation, since the shared series pipeline assumes a uniform bucket stride and calendar-exact bucketing is a cross-cutting change belonging to its own PR. Frontend adds a new "Activity" chart button, a granularity segmented control, and a scrollable DOM grid (stacked working/waiting/ready mini bars per cell) replacing the shared canvas for this chart only, with hover/focus tooltips and CSV export. Found via live smoke-testing (not caught by unit tests): a session still active at the query window's end was spuriously counted as having gone "ready" — the synthetic "last known alive" bound used to close its interval was leaking into the ready-transition histogram; fixed with a regression test. A second, unrelated pre-existing edge case (a session with exactly one recorded transition and no later event vanishes from both `AgentsSeries` and `StateSeries`) was found in the same session and filed separately as #983.
- **DORA metrics (#951, #959):** supersedes #919/#936's wrong-shaped standalone-script attempt. `core/domain/dora` holds pure, unit-tested metric functions ported from a validated shell prototype (tag/commit-range walking, hotfix-window and revert-commit failure signals, median-preferred aggregation). `core/adapters/outbound/git` gains three read-only methods (`ListReleaseTags`, `CommitsInRange`, `TagContaining`). `ComputeDoraMetrics` resolves a project name to its git root via a representative session's CWD, mirroring `YieldSweeper`'s resolution. New `chart=dora` on `GET /api/v1/history` follows the existing `chart=yield`/`chart=agents` special-case pattern. macOS's Yield tab becomes Metrics with an inner Yield/DORA section picker; web adds a Metrics button group and a DORA project selector.
- **CO2 equivalents (#952, #955):** overlays up to 3 red dotted reference lines on the CO2 chart at the height of a relatable everyday CO2e equivalent (17 entries spanning 0.2g to ~100 tonnes), picked to spread across the visible range; ported natively to the macOS SwiftUI Charts implementation; adds a "CO2 Methodology" docs page. Follow-up (#980, #982) densifies the table with 8 new metric-only entries to close label-overlap gaps, converts remaining imperial units to metric, adds a pixel-level minimum-gap backstop in the canvas draw code, and replaces the near-invisible info icon with a visible link.
- **Non-English waiting-cue detection (#939):** `ExtractQuestionSnippet`/`splitSentences` were ASCII-only ('?' only), missing full-width '？' (CJK), '؟' (Arabic), and the Greek ';'. `ExtractWaitingCue`'s imperative patterns were English-only. Five follow-up review rounds tightened the initial patch: dropped German "ihr/ihre", Spanish "su", and Portuguese "sua/seu" (ambiguous between "her/their" and formal "your", unlike English) to avoid misclassifying a background job's completion as waiting on the user; dropped German "da"/French "car" rhetorical-veto prefixes (collide with common English words/names); tightened regex alternation boundaries and added `foldCombiningDiacritics` for NFD-decomposed accented input; dropped two more English-word collisions (Spanish "dime", Portuguese "revise"). Refactored per CodeScene/SonarCloud feedback into named helpers (`isSentenceTerminatorRune`, `sentenceBoundaryAfter`, `composeDiacritic`) and deduplicated the waiting-cue test table into `boolCueCase`/`runBoolCueCases`; full 123-subtest session package suite passes unchanged throughout.
- **Cache-bloat percentage badge (#949, #946):** computes how far the session's current median cache-creation per turn sits above the project's p25 baseline and appends the percentage to the badge on both macOS and web.
- **Notifications master toggle (#947):** a single "Enable notifications" toggle gates the three per-event rows and the context-pressure threshold row, which previously always rendered; a one-time `reconcileNotificationsMasterDefault` migration defaults the new toggle on for anyone upgrading with an event already enabled.
- **Settings/History chrome unification (#947):** extracts a shared `PanelHeader`, migrates Settings onto `IrrSpacing` tokens, fixes `IrrlichtSwitchToggleStyle`'s near-invisible off-state track, widens Settings to `SessionListView.panelWidth`, and tints both panels' segmented controls with the app accent instead of system blue. Removes History's Filters dropdown entirely (state, `filtersDict`/`queryKey` wiring, the menu view, `mergeKnown` vocabulary tracking) since drilldown already covers narrowing to one project/branch/model; Range/Chart/Group now split the row evenly. Adds `EqualWidthSegmentedControl`, an `NSViewRepresentable` bridge setting `segmentDistribution = .fillEqually`, so the Menu Bar Icon segmented control actually fills its row edge-to-edge instead of centering within it.
- **onboarding-factory driver actions (#970, #935, #972):** ports the `interrupt` step (Escape) into both the antigravity and kiro-cli drivers, live-verified against real authenticated sessions — both CLIs bind Escape to cancel the in-flight turn, and neither driver needs `EXPECTED_TURNS` bookkeeping changes since each cancellation lands in the shape the existing turn_count filter already recognizes. `reset_session` for kiro-cli is live-verified (2.6.0) that `/chat new` rotates the session id in-process (unlike `/clear`, which only wipes context); ports the driver's reset arm for real, with a retired-slot guard so a recipe can't tear down the live post-reset session through its old slot number. antigravity's `agy` has no reset command at all — the stub's TODO is replaced with an accurate `not_implemented(reason)` rather than inventing a feature that doesn't exist.
- **WCAG-AA contrast (#984, #987):** summary/question pill text was a fixed hex drawn on a 12%-alpha wash of itself, so contrast against the composited wash was as low as 2.03:1 (macOS light-mode question pill) and 3.37–4.15:1 (web working-purple text, both modes) against the 4.5:1 minimum. macOS adds `Color.adaptive(light:dark:)` and per-appearance pill-text tokens tuned against the actual measured wash colors, plus a light-mode snapshot test; web adds light-mode overrides for the `--waiting`/`--working`/`--ready` tokens and their `-dim` companions.
- **DORA project picker overflow (#969, #962):** the picker used `.fixedSize()` with no upper bound; a long project name pushed the whole metrics row out of the fixed 380pt panel frame.
- **History fieldset close tags (#968, #958):** the Range and Group rows closed `<fieldset class="history-seg">` with a stray `</div>`; per HTML5 tree construction a mismatched end tag against a "special" element like `<fieldset>` is ignored, so later siblings (e.g. the Forecast toggle) ended up nested inside the still-open fieldset.
- **Backchannel Custom actions (#966, #963):** Custom input actions went through `SendInput`, which types the string verbatim with no submit sequence — a rule like `/compact` never fired since there's no way to type a literal CR into the Settings text field. Routed through `SendCommand`, which already owns the per-backend submit logic (tmux/kitty CR, AppleScript auto-submit) and which presets already used.
- **Ready→working force-bounce logging (#953, #957):** `forceReadyToWorkingIfActive` recorded a `lifecycle.Event` (visible in the `--record` JSONL trace) but never called `d.log.LogInfo` like every sibling transition function, making the bounce invisible in the human-readable events log.
- **Background-liveness probe ordering (#941, #937):** a session settled to ready that then launches a fresh `run_in_background` command on its very next activity event never got the liveness hold — `applyBackgroundLiveness` ran while `state.State` was still stale `ready`, so its `state==working` gate skipped it and cleared tracking before the force-bounce flipped the session to working. Hoisted the force-bounce to run before the liveness probe, kept gated in lockstep with `classifyAndTransition`'s `NoSubstantiveActivity` skip (#329) so an away-summary recap still can't trigger it.
- **mockRepo/memRepo aliasing race (#973, #976, #965, #967, #975):** root cause of a recurring whack-a-mole of "-race flakes" (#606, #942/#944, #956/#964) — `mockRepo.Load()`/`ListAll()` handed back the same `*SessionState` pointer stored internally, and `Save()` stored the caller's exact pointer, so any `Load()` read outside `PIDManager.WithSessionStateLock` (a background PID-discovery goroutine, or a test reading a loaded state directly) raced production code's in-place mutation. Routed through a new `deepCopySessionState` helper (a one-level-deep copy, not a JSON round-trip, since several `SessionMetrics` fields are deliberately `json:"-"`) closing the aliasing class for every `repo.Load()` call site at once. `core/e2e`'s `memRepo` had the identical bug, fixed the same way, plus new `TestMockRepo_*`/`TestMemRepo_*` regression-guard tests asserting Load/Save/ListAll never alias. Two remaining flaky tests fixed with poll-based waits replacing fixed sleeps; a third's addr-file wait ceiling widened from 5s to 15s for loaded CI machines.
- **Swallowed exceptions logged (#938):** 21 empty/near-empty catch blocks across `irrlicht.js`, `quotaChips.js`, `collapsedGroups.js`, `collapsedSummaries.js`, and the onboarding-factory viewer now `console.debug` the error before falling back gracefully. The shared load/persist/toggle logic between the near-twin `collapsedGroups.js`/`collapsedSummaries.js` modules was extracted into `collapsedSet.js`'s `makeCollapsedSet()` factory to resolve a SonarCloud duplication-gate regression the identical fix triggered.
- **Options-struct refactor (#945):** 13 functions exceeding SonarQube's 7-parameter limit (5 exported service constructors, 6 startup.go wiring helpers, an opencode test helper, and Swift's `LauncherHarnessTests.swift` `makeSession`) now take a doc-commented Deps/Options struct, following the existing convention in `replayengine/engine.go`; 61+ call sites updated to named struct literals, pure signature refactor with no behavior change.
- **SonarQube backlog (#901, #932, #950, #960, #961):** resolved across several passes — mechanical fixes (empty-interface-marker comments, nested-ternary extraction, `<output>`/`<fieldset>` semantic HTML swaps, unused vars, deprecated APIs, merged Dockerfile RUN instructions), a cognitive-complexity extraction (`resolveHistoryQuery` out of `handleGetHistory`, dropping complexity from 20 to under 15), a `<dialog>`-element conversion for Settings/Permissions modals (kept the existing classList show/hide since jsdom doesn't implement `showModal()`/`close()`), and 79 already-fixed findings closed via the SonarQube API after being suppressed in code (`// NOSONAR`) without ever being marked resolved upstream. Several findings were deliberately left as judgment calls or dismissed as false positives rather than mechanically "fixed" — see the PRs for the specific list.

## [0.5.6] — 2026-07-09

### Subscription quota lands in the menu bar icon; a full security & code-health sweep closes every open CodeQL/SonarQube finding

### Highlights

#### Subscription quota in the menu bar status icon

![Settings panel showing the new menu bar icon style picker (Lights / Usage / Combined), a quota provider picker, and a quota shape picker (Bars / Circle)](assets/releases/v0.5.6/quota-menu-bar-icon.png)

The menu bar status icon can now render your 5-hour/weekly subscription-quota windows directly — as stacked bars or a compact ring — instead of only inside the popover. Pick Lights (today's dots, unchanged default), Usage (quota only), or Combined (both side by side), and choose which provider's quota to show if you have more than one subscription.

**Why it matters:** a glance at the menu bar now tells you how close you are to a quota reset, without opening the popover first.

(#917, #909)

### Added
- `/ir:release` gained an automated security-scan gate — Dependabot, CodeQL, `govulncheck`, `gosec`, and `npm audit` all run before every release build, closing a gap where CodeQL's default setup had silently lapsed with zero local scanning to catch it. (#890)
- Model alias map synced with codeburn — added Xiaomi MiMo and Kwaipilot KAT-Coder aliases (currently price at $0 pending a LiteLLM entry for either model).

### Fixed
- Sessions with a still-active background child no longer flip to ready mid-turn — covers both a parent whose turn ends on a waiting cue and a parent that already looked idle when a new Workflow-tool subagent appears. (#889, #893, #897, #899)
- A session's transcript moving into or out of a git worktree is no longer mistaken for the session ending. (#877, #878)
- Long-running background-research subagents no longer falsely time out and get reaped — the inter-write quiet window is raised to 90s to cover slow Web Search/Fetch-heavy gaps. (#881, #882)
- The CO2 estimate next to cost no longer wraps to a second line for kilogram-scale sessions. (#920, #922)
- `install.sh` no longer kills unrelated `irrlichd` daemons on the machine when restarting its own, and the release smoke test's daemon-liveness check no longer flakes. (#871, #876)
- The README's CodeScene badge was reading the hotspots-only score instead of the overall project score. (#918)

### Security
- Closed every open CodeQL code-scanning alert and the remaining SonarQube security/reliability findings from the project-wide #901 sweep: path-injection guards across the daemon's HTTP-facing file handlers, an SSRF check on the relay's outbound WebSocket URL, prototype-pollution hardening in the dashboard, and path-traversal / `innerHTML`-injection hardening in the onboarding-factory viewer. (#894, #896, #907, #908, #910, #912, #913)

### Changed / Docs / Distribution
- README star-history chart is now self-hosted instead of depending on star-history.com's shared, rate-limited API token; the SonarCloud quality-gate badge was replaced with the steadier security/reliability/maintainability rating badges. (#902, #903, #904)
- `/ir:codescene-report` replaced by `/ir:sonarqube-report` for concrete file:line findings with fix guidance instead of an aggregate hotspot score. (#884)
- `/ir:doc-review` now fixes findings directly instead of filing a GitHub issue for most of them — filing is the fallback only when a fix is genuinely ambiguous. (#875)

### Technical appendix
- **Quota menu bar icon (#917, closes #909).** New `@AppStorage`-backed `MenuBarStyle`/`QuotaVisualStyle`/`MenuBarQuotaProvider` settings (default `.lights` preserves today's icon for existing users); `QuotaMenuBarRenderer` renders stacked 5h/7d bars or a compact ring pinned to the 5h window, sharing `SessionListView`'s pace-percent and color-ramp logic so the icon can't disagree with the popover; `MenuBarImageBuilder.composeSideBySide()` generalizes the two-image layout helper previously hand-rolled for the Gas Town badge. A same-PR follow-up fixed real defects an independent second review caught: settings changes not triggering a repaint, a stale-snapshot mismatch with the popover's "keep, don't drop" behavior, an absolute-only color ramp that could diverge from the popover's pace-aware one, and hardcoded colors unreadable in light menu-bar appearance. 21 new/updated XCTest cases.
- **CO2 unit line-wrap fix (#922, fixes #920).** `formattedCO2` used two decimal digits for the kg branch while g/mg branches use 0-1, producing strings like "16.15kg" that overflow the fixed-width cost/CO2 column; matched the g branch's precision and added `lineLimit(1)` as defense-in-depth.
- **CodeScene badge score source (#918).** The refresh workflow read `current_score` (hotspots-only) instead of `code_health_weighted_average_current` (the actual project score) from CodeScene's API.
- **Cognitive-complexity sweep, part of #901 (#916).** Refactored all 119 open `go:S3776`/`javascript:S3776` findings (109 Go + 10 JS) down to Sonar's threshold across 74 files — every agent adapter, the session-detector state machine, the daemon's HTTP handlers, the relay binary, the tailer, and onboarding-factory tooling — via pure structural extraction (named helpers, early-return guards, switch dispatch), zero intended behavior change. Follow-up commits addressed CodeScene's own stricter argument-count/complexity thresholds on the extracted helpers and a Large-Method test-table split.
- **Flaky relay control test fixed (#915).** `TestRelayRoutesControlToDaemon` dialed the daemon immediately after writing the client's hello, but a successful dial only means the TCP/HTTP handshake finished, not that the server had registered the client — under scheduler contention the daemon's broadcast could beat the registration. Now reads the client's initial snapshot frame (which can only arrive post-registration) before dialing, establishing a real happens-before instead of relying on timing.
- **`swift:S1075` false-positive suppression (#914, part of #901).** All 70 flagged lines in `platforms/macos/` are local filesystem/binary paths, fixed loopback-API routes, SwiftUI preview literals, or opaque test fixtures — suppressed per the established convention rather than churning correct code.
- **Remaining CodeQL alerts closed (#913).** A post-#910 scan found 4 more alerts: 3 were new dataflow paths to the same sinks through a different taint source (a `repository.go` sessionID path reached via `forwarder.go` rather than `input.go`, a `playback.go` recording-derived path through an intervening `filepath.Join`, and an `irrlicht.js` null-prototype dict CodeQL didn't credit) — each closed with a direct taint-visible guard at the exact sink. The 4th (relay-URL request forgery) is left as documented, accepted risk — CodeQL's own sanitizer guidance ("a fixed list of known values") is incompatible with a user-configurable relay endpoint that already gets real structural validation.
- **All open CodeQL alerts resolved, part of #901 (#910, closes #907).** 37 alerts: 1 critical SSRF (relay WebSocket URL validation before `DialContext`), 35 high path-injection (guards at every HTTP-facing path build in the onboarding-factory viewer/store, plus daemon `repository.go` sessionID sanitization reachable from the loopback control API), 1 medium prototype pollution (`irrlicht.js` agent registry now `Object.create(null)`).
- **Remaining SonarQube security/reliability findings, part of #901 (#912).** An empty `go.sum` for a zero-dependency module (satisfies `text:S8566`), `NOSONAR` annotations on two already-documented intentional trade-offs (`ws://` default, no-biometric-gate Keychain item), and a Dockerfile `CMD` rewritten to exec form with its shell script extracted to a standalone file.
- **`swift:S100` naming-convention sweep (#911, part of #901).** Mechanical rename of 98 underscore-named XCTest functions to camelCase across 12 test files, with matching snapshot reference images renamed alongside (swift-snapshot-testing keys images off `#function`).
- **SonarQube findings phase 1, part of #901 (#908).** Real fixes: sanitize `dashboard_url` before logging, tighten a Keychain item to `ThisDeviceOnly`, `charCodeAt`→`codePointAt` on `atob()` output, safer float parsing in `compare/index.html`. 17 additional findings were confirmed false-positive/wontfix by direct code inspection and dismissed in SonarQube with per-issue justification rather than churning correct code.
- **README badge swaps (#902, #904, fixes #903).** Self-hosted star-history SVG (`tools/starhistory`, regenerated on push + daily) decouples the README from star-history.com's shared, rate-limited token pool; SonarCloud's quality-gate badge (which tracks only the new-code leak period) replaced with the security/reliability/maintainability rating badges, which reflect main-branch measures with no CI secret needed.
- **Turn-done waiting hold, part of #901 sweep (#899, fixes #897).** A parent whose turn ends on a waiting cue collapsed straight to `waiting` even with a genuinely-running background Agent-tool child, because that branch never checked `hasActiveChildren` the way the ready-transition branch already did. Also tightens the "I'll wait" cue to exclude waits targeting a non-human object ("its"/"their" completion notification) via an exclusion list rather than narrowing the inclusion regex.
- **`javascript:S6819` accessibility fix, part of #901 (#900, closes #898).** Replaced a nested `role="button"` div/span pair in the design-system's `GroupHeader.jsx` reference copy with two real sibling `<button>` elements — a real button can't validly nest another interactive control, but siblings can.
- **SonarQube VULNERABILITY/BUG/CODE_SMELL cleanup, part of #901 (#896, fixes #895).** ~700 findings addressed across shell/JS/Go/Swift/CSS: absolute-path resolution for 16 shelled-out binaries (`core/pkg/pathutil`), non-root Docker users, `.dockerignore` hardening against secret leakage, URL-encoding and JSON-safe logging in `viewer.js`, locale-safe sort comparators, ARIA labels and `<title>`/`lang` attributes across design-system preview pages, and alpha-composited contrast fixes on 21 of 22 flagged chip backgrounds. One real bug fixed as a byproduct: `state_machine.go`'s `TotalDurationMs()` was missing its lock entirely.
- **Ready-parent hold for new Workflow-tool children (#893, fixes #889).** A background Workflow-tool run can legitimately show zero active children for a stretch (before its first subagent's transcript appears, or between pipeline stages); `holdParentWorkingForNewChild` now forces the parent back to `working` the instant a new child is discovered, surviving the periodic stale-session refresh instead of being silently undone.
- **Onboarding-factory archive-name and innerHTML hardening (#894, fixes #892).** A `SafeArchiveName` type is now the only path to `archiveFilePath`, structurally preventing an unvalidated archive name from reaching the filesystem; `manifestBox`/`driftNote` innerHTML templates replaced with DOM construction so field values can never be interpreted as markup.
- **`ir:release` security-scan gate (#890, fixes #885).** `tools/security-scan.sh` checks open Dependabot/CodeQL alerts (Critical/High blocks), `govulncheck`, `gosec`, and `npm audit --audit-level=high` across every `go.work` module and both web trees; wired into `/ir:release` Step 5.5 and `tools/preflight.sh --only security`. Re-enabled CodeQL default setup for Go and JavaScript/TypeScript, which had silently lapsed.
- **`dashboard_url` iframe validation (#888, closes #886).** `resolveDashboardIframeUrl` rejects anything but a same-origin http(s) URL (e.g. a `javascript:` scheme) instead of assigning server-provided input directly to `iframe.src`.
- **`/ir:sonarqube-report` replaces `/ir:codescene-report` (#884).** CodeScene's public API only exposes aggregate hotspot scores with no way to see the underlying code smells; SonarQube Cloud's issues API returns concrete file:line findings with rule keys and fix guidance instead. `tools/codescene-report.sh` and the automatic badge-refresh workflow are unaffected.
- **`SubagentQuietWindow` raised to 90s (#882, fixes #881).** 30s falsely tripped on a genuine 61-second inter-write gap from a WebSearch/WebFetch-heavy background subagent, causing `finishOrphanedChildren` to promote-and-delete the still-running child and the parent to surface `ready` for 67 seconds while real work continued — same failure class as an earlier 2s→30s fix, recurring at a longer timescale.
- **Worktree-relocation transcript tracking (#877, #878).** Claude Code's transcript path is derived from cwd, so `cd`-ing into a git worktree relocates the `.jsonl` file to a new project-dir slug; the fswatcher collapses the resulting rename into a delete event, which previously forced the session to `ready`. `onRemoved` now detects the relocation (a transcript for the same session still exists under a sibling project-dir slug) and re-points tracking at the surviving file instead of demoting the session. Direction-agnostic — covers both entering and closing a worktree.
- **`viewer.js` decomposition (#873, #880).** Extracted `renderPlayback`'s (660 lines, CodeScene's worst score in the repo, 2.10/10) timeline geometry, DOM painting, and replay-transport concerns into `playbackTimeline.js`, `playbackView.js`, and `replayClient.js`; `renderPlayback` itself drops to ~335 lines. DOM output byte-identical, locked by 41 new characterization tests.
- **`irrlicht.js` row-rendering decomposition (#872, #879).** Split the ~270-line, ~37-branch `updateSessionRow` (CodeScene's 2nd-worst file) into per-column `renderRow*` helpers; the function is now a ~20-line orchestrator. Pure mechanical extraction — DOM output and the HTML snapshot golden suite are unchanged.
- **Release-tooling fixes found while shipping v0.5.5 (#876, fixes #871).** `install.sh`'s `pkill -x irrlichd` matched by process name only, capable of killing an unrelated dev daemon on a different port — now scoped to whatever is bound to port 7837. The release smoke test's daemon-liveness check was a one-shot `pgrep` (unlike the retried dashboard check next to it) and flaked during the v0.5.5 release; now wrapped in the same retry loop. `seed-demo-sessions`' bundled scenarios now auto-create their referenced cwd paths so the daemon doesn't silently reap them as orphans at startup.
- **Agent landscape refresh (#874).** Refreshed GitHub stars/metadata for tracked agents and orchestrators; marked Gemini CLI, Antigravity, and Kiro as irrlicht-supported; archived Void and Roo Code (archived upstream); corrected a stale GitHub Copilot user-count figure conflated with Microsoft 365 Copilot.
- **`ir:doc-review` fixes-by-default (#875).** Previously only narrow claim-vs-code-fact corrections were auto-fixed; every determinable finding is now fixed in place, with filing/closing a GitHub issue as the fallback only for genuinely ambiguous findings or ones that fail their own post-fix verification.
- **Model alias sync.** Added `mimo-v2-flash` → `xiaomi/mimo-v2-flash` and `kat-coder-pro-v1` → `kwaipilot/kat-coder-pro` from codeburn's `BUILTIN_ALIASES`; neither canonical is in LiteLLM's pricing table yet, so both currently resolve to a zero-value capacity and log on miss.
- **`tools/security-scan.sh`'s Dependabot/CodeQL gate was silently non-functional.** `gh_alert_gate`'s `gh api --paginate "$endpoint" -f state=open` had no explicit `--method`, and `gh api` defaults to POST (not GET) whenever `-f`/`-F` parameters are present — so every invocation 404'd against a nonexistent POST route and was misreported as an auth/scope failure. Fixed by adding `--method GET`. Running it for real for the first time surfaced one already-decided item: CodeQL alert #54 (`go/request-forgery`, the relay URL in `forwarder.go`) had been documented as an accepted, by-design risk in #913 but never actually dismissed in the Security UI — dismissed now with that justification.

## [0.5.5] — 2026-07-04

### CO2 estimates next to cost, a self-explaining cache-regression badge, and reconnect reliability fixes

### Highlights

#### Estimated CO2 footprint alongside cost

![A session row's cost column reading "7.1g CO2e" instead of a dollar amount, with two more rows showing 9.3g CO2e and 2.0g CO2e](assets/releases/v0.5.5/co2-footprint.png)

Click a session's cost figure and it now cycles to an estimated CO2e footprint, with a hover tooltip disclosing how confident the number is — provider-disclosed coefficients where a provider publishes them (Gemini, Mistral), a cross-model average otherwise.

**Why it matters:** cost isn't the only budget that matters. Now you can see a session's environmental footprint with the same glance you'd check its price — no separate tool, no export.

(#829, #831)

#### Cache-regression badge explains itself

![A red badge under a session row reading "claude-code 2.1.143 +14K cache tokens vs 2.1.98"](assets/releases/v0.5.5/cache-bloat-badge.png)

The badge that flags a session whose prompt-cache reuse has regressed now always shows which agent version caused it (or a compact "cache ↑" fallback), with the full plain-language explanation on hover — instead of a bare icon you had to guess at.

**Why it matters:** when caching quietly breaks and a session starts costing more per turn, you immediately know why and which update triggered it, not just that something changed.

(#813, #826, #827, #842)

### Fixed
- History → Usage tab: grouping by Model no longer buckets everything under "unknown" — a wrong source field meant every session landed in one aggregate bucket regardless of which model was actually used. (#792, #793)
- History's tab switcher moved into the header, controls collapsed to one row — the Usage/Yield/Quota picker now lives in the header instead of a static label, and Range/Chart/Group/Forecast controls sit on one scrollable row instead of three stacked ones. (#785, #788)
- Menu bar app recovers when the daemon it's connected to restarts — local-daemon traffic now rides its own recyclable connection with a visible "daemon unreachable — retrying" state, instead of retrying forever against a wedged one. (#843, #845)
- Relay connections recover from the same wedged-restart failure mode — mirrors the local-daemon fix for a restarted standalone `irrlichtrelay`. (#846, #848)
- Menu bar session count no longer double-counts relay-echoed sessions — a local daemon that also publishes to a relay it subscribes to could overcount a project's sessions in the menu bar dots/badge. (#828, #830)
- "Expand All Task Summaries" toggle now persists across restarts. (#799, #800)
- Antigravity sessions bound to a non-interactive background poller no longer show as phantom menu-bar circles — a known third-party helper process is now recognized and excluded at admission time. (#784, #791)
- FocusMonitor's remaining crash path on the macOS 26 SDK closed. (#782, #790)
- Subagents whose worktree/transcript disappeared mid-run are reaped instead of lingering as phantom sessions. (#850)
- Daemon route-registration startup race fixed. (#794, #795, #798)

### Changed / Docs / Distribution
- Dropped a fragile SwiftPM resource-bundle dependency — removes a crash mode where a dev build's `.app` could outlive the worktree it was built from. (#844, #847)
- Doc-review sweep gained a `--fix` mode, wired into the release process itself, and the README's CodeScene score badge now auto-refreshes on every push to main. (#834, #835, #837)

### Technical appendix
- **Estimated CO2 footprint (#829, #831).** `capacity.EstimateCO2Grams` — a tiered CO2e estimation formula: provider-disclosed coefficients for Gemini (Google's Aug 2025 environmental report) and Mistral (Carbone4/ADEME lifecycle assessment), falling back to a cross-model average (Epoch AI) for everything else, including Claude and GPT since neither Anthropic nor OpenAI publishes per-token figures. Wired through the tailer's existing cumulative-token computation into `SessionMetrics.EstimatedCO2Grams` + `CO2Tier`, mirroring `EstimatedCostUSD`'s plumbing exactly. Ships as a click-to-cycle web dashboard surface first; CLI/macOS parity and historical/aggregate tracking are deferred follow-ups.
- **Cache-regression badge explanation (#813, #826, #827, #842).** Adds an always-visible badge on both macOS and web showing the version attribution (or a compact `cache ↑` fallback), composed once daemon-side into `cache_bloat_explanation` on `session.metrics` instead of each client re-deriving the copy independently. macOS renders it as its own row below the session row (mirroring the intent/waiting-question pills); web renders it verbatim as hover text.
- **History Group=Model fix (#792, #793).** `RecordSnapshot`/`RecordBaseline` in `cost_tracker.go` stamped each cost row's `Model` field from `SessionState.Model`, which is never assigned in production code — always `""`, so every row landed in the aggregate "unknown" bucket. Falls back to `Metrics.ModelName`, mirroring the pattern already used correctly in the session-list handler. Introduced in #750/#771, not a regression against older history.
- **History header/controls redesign (#785, #788).** Moves the Usage/Yield/Quota tab picker into `HistoryView`'s header, flattens Range/Chart/Group/Forecast/cross-filters onto one horizontally-scrollable row instead of three stacked rows, and gives the popover a hard fixed height independent of width so it no longer inherits whatever height `SessionListView` happened to be at.
- **Local-daemon reconnect recovery (#843, #845).** `SessionManager+WebSocket.swift`'s `connect()` had two compounding bugs: `reconnectDelay` reset to 1.0 on every attempt (including failed ones), defeating exponential backoff, and all local-daemon traffic rode `URLSession.shared`, which can wedge against a host:port that restarted under it. Fix: a dedicated `URLSession` recreated after 3 consecutive silent-failure cycles, backoff/failure streak reset only on a confirmed message, and a surfaced "daemon unreachable — retrying" state.
- **Relay reconnect recovery (#846, #848).** Same wedged-`URLSession.shared` failure mode, this time for a restarted standalone `irrlichtrelay` — gives the relay path its own dedicated `relayURLSession` with the same recycle-after-3-failures treatment as #845.
- **Relay-echo dedup in the flat sessions array (#828, #830).** #746/#748 already fixed relay-echo overcounting for `apiGroups` (the list view) with a name-based collapse; the flat `sessions` array backing the menu bar dots/badge only deduped by id, and the echoed session carries a drifted id that escapes that filter. Mirrors the same name-based collapse into `rebuildSessionsFromMap()`.
- **Antigravity non-interactive host rejection (#784, #791).** A known third-party menu-bar app (CodexBar) keeps an Antigravity `agy` CLI process running in the background to poll quota data, which surfaced as a permanent phantom menu-bar circle. Adds `Process.RequireKnownHost` plus a synchronous, one-shot ancestry check at PID-discovery time (`PIDManager.AllowsSession`) — a process whose ancestry doesn't resolve to a known terminal/IDE never becomes a session. A TTL/staleness-based fix was considered and rejected: Antigravity's activity signal resets on any parseable line, which would make a reaped ghost look freshly alive again minutes later.
- **FocusMonitor KVC crash path (#782, #790).** `isFocusActive` still read `focusStatus`/`isFocused` via `value(forKey:)` — the same "missing key throws instead of returning nil" trap as the earlier singleton-lookup crash. Both reads now use the same `responds(to:)`-guarded selector dispatch; `isFocused` needs a direct IMP call since `perform(_:)` is undefined for non-object returns.
- **Subagent reaping on deleted transcript (#850).** A subagent's PID is inherited from its parent process rather than its own, so once the parent exits and the PID is reused, PID-liveness checks can never tell the orphaned subagent is dead. `reapStaleChild`'s only other backstop, `isStaleTranscript`, treated a deleted transcript file the same as "hasn't gone stale yet" (a silently-swallowed `os.Stat` error). Adds `isDeletedTranscript` (confirmed-gone via `os.IsNotExist`), gated on `FirstSeen` age so a freshly-spawned subagent isn't mistaken for an orphan.
- **Daemon route-registration startup race (#794, #795, #798)**, plus a flaky CI test and preflight tooling fix bundled in the same PR.
- **SwiftPM resource-bundle removal (#844, #847).** `Bundle.module`'s SwiftPM-generated accessor only ever resolved via its compile-time absolute `buildPath` fallback, which crashed the moment the worktree that built it was deleted. The only use (`AppIcon.icns`) was already covered by a direct bundle copy every build script performs, so the mechanism is removed entirely rather than relocated.
- **`ir:doc-review --fix` mode (#834, #837).** For findings where an existing doc claim is directly contradicted by a code-derived fact, applies the correction in place instead of only filing an issue; wired into `/ir:release` Step 4b so drift from *any* earlier release — not just this one's diff — gets caught. (This is what caught README.md/site/index.html's stale "no hooks" claim, corrected in this release.)
- **CodeScene badge automation (#835, #802).** A scheduled workflow refreshes the README's CodeScene score badge on every push to main; a manual `codescene-report.yml` fetcher backs the `/ir:codescene-report` skill for on-demand hotspot/trend lookups.
- **Hexagonal layering enforcement + ARS regression gate (#796, #803).** `core/architecture_test.go` statically enforces domain/ports never importing outward into adapters/application via `go/packages` checks; `tools/ars-gate.sh` flags an Agent Readiness Score regression vs `origin/main` as an advisory (non-blocking) PR check, mirrored locally by `tools/preflight.sh --only arch`.
- **Shared contract test for consent-gated adapter call sites (#797, #817).** `contracttesting.AssertPermissionGated` behaviorally verifies a permission's Apply/Remove wiring at runtime, complementing the static architecture test.
- **`ir:test-mac` componentized restart (#833, #838).** Adds a `TARGET=daemon|macos|full` axis so a Go-only or Swift-only change restarts just that component; `MODE=replace` now installs directly into `/Applications/Irrlicht.app` instead of a parallel `/tmp/IrrlichtDev.app` sharing the same bundle id — the root cause of the "prod respawn" pitfall.
- **CodeScene hotspot cleanup sprint** — eight no-behavior-change refactors splitting files CodeScene flagged as hotspots: `tailer.TailAndProcess`/`processParsedEvent` (#822), `domain/session.go` by concern (#808, #816), `irrlicht.js` into modules (#805, #820), `SessionListView.swift` into per-concern views (#818), `PIDManager`'s liveness sweep/dedup deletion (#810, #819), `irrlichd main()` into named startup phases (#821), `SessionManager` god-object into extensions (#815), and `session_detector_test.go` by scenario group (#814, tightened per review in #824).
- Dependency bump: `golang.org/x/net` 0.52.0 → 0.55.0 in `core`. (#801)
- Misc test/tooling hygiene: `SessionRowSnapshotTests` made hermetic against a live daemon (#841); pre-push hook no longer inherits a stray `GIT_DIR`/`GIT_WORK_TREE` when running preflight (#812).
- Docs: worktree shortcuts + Task Management tidy-up and a git-stash-not-isolated-per-worktree note in AGENTS.md (#789, #825), Karpathy Guidelines section removed from AGENTS.md (#787), `ir:test-mac` doc defaults to replace mode (#786), CodeScene/ARS README badges given their own line plus a workflow badge (#836, #823).

## [0.5.4] — 2026-06-29

### A full History view with spend analytics, a backchannel that acts on your agents, and plain-language session summaries.

### Highlights

#### Spend & history analytics

![Irrlicht's History view: a cumulative cost chart with a linear projection and a per-project breakdown with Export CSV / JSON buttons](assets/releases/v0.5.4/history-analytics.png)

A new History view turns every recorded session into cost analytics — a cumulative spend chart with a linear projection, breakdowns and drill-downs by project, branch/worktree, provider and model, a concurrent-agents timeline, and a productive-vs-reverted "yield ratio" per project. Facet any axis, cross-filter by token type, and export the whole thing to CSV or JSON. It ships in both the macOS app and the web dashboard.

**Why it matters:** you can finally see where your agent spend actually goes — which project, which model, and how much of it landed versus got reverted — without exporting anything by hand.

(#752, #761, #771, #773, #778, #772)

#### Backchannel — act on your agents

![The Backchannel Rules editor showing an "Auto-compact" rule: when Context (%) ≥ 85 for any agent, Send the Compact command](assets/releases/v0.5.4/backchannel-rules.png)

Backchannel turns Irrlicht from a read-only monitor into something that can talk back: control discovered agents locally or remotely, across agents and terminal backends. Define event→action rules (e.g. when context crosses 85%, send the compact command), pick from agent-translated command presets, or write your own Custom command — and trigger them by a backchannel token.

**Why it matters:** routine babysitting — compacting a full context, answering a prompt, nudging a stuck session — can now happen automatically or with one click, from any machine.

(#731, #733, #769)

#### Plain-language session summaries

![A session row leading with a purple intent block "Add OAuth login to the web dashboard" and an amber waiting block "Should I run the migration?"](assets/releases/v0.5.4/session-summaries.png)

Session rows now lead with a human-readable headline instead of raw transcript text: a purple block summarizing what the agent is working on, and an amber block with the exact question it's waiting on. Summaries are generated from lightweight markers with a pluggable compaction step.

**Why it matters:** a glance at the menu bar tells you what each agent is doing and which one actually needs you — no expanding rows to read the last message.

(#765, #770, #743)

### Added
- ETA accuracy improvements, surfaced sooner — a replay-based estimator informs the task-completion estimate earlier in a turn. (#768)
- Built-in diagnostics bundle — a `/debug/bundle` endpoint and an `irrlichd --diagnose` flag collect a redacted snapshot for bug reports. (#742)
- Cache-creation regression detection — sessions that stop reusing prompt cache are flagged and attributed to the upstream agent version that changed. (#749)
- Generic GUI-host fallback for click-to-focus, so focusing a session works for more terminal/IDE hosts out of the box. (#741)
- Agent-legible HTML snapshot artifacts for the session list, plus an enriched opt-in lifecycle trace that makes ghost sessions reconstructable. (#764, #760)

### Fixed
- Detached background agents are now badged instead of showing as phantom rows. (#747)
- The macOS sidebar no longer double-lists local projects echoed back by the relay. (#748)
- Ghost sessions age out / get reaped: antigravity PID==0 ghosts age out, and sessions bound to a `claude --bg-spare` infra PID are reaped. (#740, #734)
- The Settings panel no longer janks at ~2fps / high CPU. (#730)
- A text-to-speech crash on macOS is fixed. (#781)
- The macOS app no longer crashes at launch when built against the macOS 26 / Xcode 26 SDK — `FocusMonitor` resolves the Focus singleton via a guarded selector instead of KVC, which now raises `NSUnknownKeyException`. (#782)
- Price non-Anthropic-frontend sessions correctly: synced the model-alias map with codeburn and added new aliases (OpenAI Codex `gpt-5.5`, Hermes lowercase `glm-5.2`). (#726)

### Changed / Docs / Distribution
- History and Settings panels decluttered on macOS. (#781)
- New `/ir:exec` skill — an end-to-end issue loop (worktree → visual HTML plan → implement → PR → /review → /simplify); it now marks the issue in progress before implementing. (#758, #767)
- Antigravity 1.8 + 5.1 scenarios flipped to observed by capturing and serving the `conversations/<id>.db` store in replay, with the context-window replay test pinned hermetic. (#775, #776, #777)
- Snapshot coverage added for the unobservable session-row states. (#762)
- Dependency bump: `form-data` 4.0.5 → 4.0.6 in `platforms/web`. (#739)

### Technical appendix
- **History view — web (#752, #771, #778) and macOS (#761, #773).** A cost-analytics surface built entirely from on-disk recordings: Phase 1 lands the cumulative cost chart with a linear projection and Export CSV/JSON; Phase 2 adds branch/worktree and provider/model attribution with drill-downs; Phase 3 adds a concurrent-agents timeline computed from recording overlap; #778 adds faceted cross-filtering with token-type grouping and a cumulative chart. The macOS side reaches cost-analytics parity with the web dashboard. (#369, #750, #751, #755)
- **Yield ratio per project (#772).** A productive-vs-reverted spend metric per project — spend that survived in the tree versus spend on changes later reverted — surfaced in the History view. (#373)
- **Cache-creation regression detection (#749).** Detects sessions whose prompt-cache reuse drops off and attributes the regression to the upstream agent version in play, so an agent update that breaks caching is visible rather than silently doubling cost. (#374)
- **Backchannel control (#731).** Control discovered agents locally and remotely, across agents and terminal backends, reusing Focus's `Launcher` targeting; gated behind a `control` permission so nothing is exercised while pending or denied. (#724)
- **Backchannel read-back (#733).** Adds the terminal backend (tmux/kitty/iTerm) as a complementary observation source that reads back the agent's terminal, alongside the transcript tailer. (#732)
- **Backchannel command presets (#769).** Agent-translated command presets plus a Custom option, so an action like "compact" maps to the right per-agent command; #781 adds a backchannel token trigger. (#754)
- **Concise session summaries (#765, #770, #743).** Session rows render a purple user-intent block and an amber waiting-question block built from lightweight summary markers; #770 adds concise intent + waiting headlines with a pluggable compaction step; #743 adds the human-readable task summary for waiting/ready sessions; #765 also fixes a global collapse bug. (#738, #759)
- **ETA estimator (#768).** Replay-based research into the task-completion estimator improves accuracy and surfaces the ETA earlier in a turn. (#753)
- **Diagnostics bundle (#742).** A `GET /debug/bundle` endpoint and an `irrlichd --diagnose` flag assemble a redacted diagnostics snapshot for bug reports. (#736)
- **Click-to-focus GUI-host fallback (#741).** A generic outermost-top-level-`.app` host-detection fallback so click-to-focus resolves the right GUI host for more terminal/IDE embeddings. (#728)
- **Ghost-session lifecycle (#740, #734).** Antigravity PID==0 ghost sessions age out via the no-substantive-activity gate; sessions bound to a long-lived `claude --bg-spare` infra PID are reaped via the infra-reaper self-healing sweep. (#735, #727)
- **claudecode detached background agents (#747).** Detached background agents that land in the `claude daemon run` pool are badged rather than rendered as phantom active rows. (#744)
- **Relay sidebar dedupe (#748).** The macOS sidebar de-duplicates local projects echoed back by the relay. (#746)
- **Settings panel jank (#730).** Eliminated the ~2fps / high-CPU redraw storm in the Settings panel. (#729)
- **TTS crash + macOS declutter (#781).** Fixes a text-to-speech crash and declutters the History + Settings panels.
- **FocusMonitor SDK launch crash (#782).** `resolveFocusStatusCenter()` resolved `INFocusStatusCenter.default` via KVC `value(forKey:)`, which under the macOS 26 / Xcode 26 SDK raises `NSUnknownKeyException` (uncatchable from Swift) instead of returning nil — SIGABRTing every Developer-ID launch (the path is DevID-gated, so ad-hoc/CI builds never hit it; only the release smoke test does). Now resolved with a `responds(to:)`-guarded selector `perform`.
- **Agent-legible observability (#760, #762, #764).** #760 enriches an opt-in daemon lifecycle trace (with `replay --ghosts`) so ghost sessions are reconstructable; #762 snapshots the unobservable session-row states; #764 emits agent-legible HTML snapshot artifacts for the session list. (#757)
- **Model-alias sync (#726 + this release).** Re-synced `core/pkg/capacity/aliases.go` against codeburn's `BUILTIN_ALIASES`; this release adds `openai-codex:gpt-5.5` → `gpt-5.5` (in LiteLLM) and the lowercase `glm-5.2` → `glm-5p1` Hermes spelling.
- **Antigravity replay observability (#775, #776, #777).** Captures and serves antigravity's sibling `conversations/<id>.db` store in replay (#775), flips the 1.8 + 5.1 cells to observed via golden-summary surfacing and a re-record (#776), and pins the LiteLLM cache so the replay context-window test is hermetic on cold CI (#777). (#766)
- **`/ir:exec` skill (#758, #767).** An end-to-end issue execution loop — open a worktree, present a visual HTML plan for approval, implement, open a PR, run /review and /simplify; #767 marks the issue in progress before implementing. (#756)
- **Dependencies.** `form-data` 4.0.5 → 4.0.6 in `platforms/web`. (#739)

## [0.5.3] — 2026-06-21

### Google Antigravity support, publish your sessions to a remote relay, and a clutch of daemon + adapter fixes.

### Added
- Google Antigravity adapter — one adapter covers both the `agy` CLI and the Antigravity IDE. Discovery is transcript-first, so PID-less IDE sessions are first-class. (#715)
- Publish to relay — a macOS toggle that streams this daemon's sessions out to a standalone relay so you can watch them from another machine; pushing outbound means the daemon needs no inbound reachability (works behind NAT). The forwarder hot-reloads, so toggling Publish on/off or editing the URL/token applies to the running daemon with no relaunch and no interruption to session monitoring — and it works whether the app spawned the daemon or adopted an already-running one. (#718, #721, #722, #723)
- Relay native multi-tenant workspace isolation, so one relay can serve several daemons' sessions kept apart per workspace. (#709, #713)

### Fixed
- Antigravity: the context bar now renders — tokens and the canonical model are read from the sibling conversation store rather than the transcript. (#719, #720)
- Claude Code sessions now stay `waiting` across a daemon restart instead of flipping back to `working`. (#705, #706)
- Brand: the flame gradient is legible on light backgrounds. (#708)
- Adapters: assistant-text truncation is unified into a single tailer rule, so every adapter truncates long assistant text the same way. (#710)

### Changed
- Daemon: `buildAgentWatchers` now does an exhaustive `Source → watcher` dispatch so a new source can't silently land without a watcher. (#714)
- Dashboard: extracted a collapsed-groups store out of the web monolith. (#712)
- Adapters: share one todo-snapshot reconciler instead of per-adapter copies. (#711)

### Docs
- onboarding-factory skill gains an overnight push-through mode. (#717)
- Removed the task-ETA figure from the landing page. (#704)

### Technical appendix
- **Relay publish hot-reload (#722 / #723).** A new `relay.PublishController` (`core/adapters/outbound/relay/controller.go`) owns the forwarder lifecycle — `Apply(enabled, url, token)` starts, stops, or reconfigures a single forwarder (cancel the ctx + start a fresh `relay.NewForwarder`), idempotent when the effective config is unchanged, mutex-guarded so concurrent PUTs serialize, and a blank URL counts as "off". The controller is always constructed and seeded once at startup from `IRRLICHT_RELAY_URL` / `IRRLICHT_RELAY_TOKEN` so headless/standalone daemons are unchanged. A loopback-only `PUT /api/v1/relay/publish` accepts `{enabled,url,token}` → `Apply` → returns the resulting status (same shape as `GET`). On macOS, `DaemonManager.publishSettingsDidChange()` PUTs the config to the running daemon (via the new `PublishClient`) instead of relaunching, re-syncing on spawn and on adopt; the relay token moves from a spawn-time env var to the loopback PUT body (same 127.0.0.1 trust boundary as every other daemon endpoint). `buildDaemonEnv` strips inherited `IRRLICHT_RELAY_URL` / `IRRLICHT_RELAY_TOKEN` so an app-spawned daemon never self-seeds from a stale value, and the publish PUT retries a few times so a single dropped request can't strand the daemon in the wrong state.
- **Publish to relay (#718 / #721).** The original macOS toggle, UserDefaults URL + Keychain token, with a `PublishStatusMonitor` poll surfacing the live link state (connecting / connected / auth_failed / disconnected) as a status dot.
- **Relay multi-tenant workspace isolation (#709 / #713).** The relay keeps each daemon's sessions partitioned per workspace so a single relay can host several daemons without cross-talk.
- **Antigravity adapter (#715).** One adapter onboards both the `agy` CLI and the Antigravity IDE; discovery is transcript-first so PID=0 sessions are first-class, with a multi-root source over the brain stores and a path-based session id (constant `transcript.jsonl`).
- **Antigravity context bar (#719 / #720).** Tokens and the canonical model live in a sibling SQLite protobuf (`conversations/<conv>.db`, `gen_metadata`), not the transcript; the adapter reads it on `turn_done` so the context bar renders.
- **Claude Code waiting-across-restart (#705 / #706).** Session waiting state is preserved across a daemon restart rather than recomputed back to working.
- **Adapter assistant-text truncation (#710).** Collapsed into one shared tailer rule.
- **Daemon watcher dispatch (#714).** `buildAgentWatchers` switched to an exhaustive `Source` dispatch so an unmapped source is an explicit gap, not a silent no-op.
- **Dashboard collapsed-groups store (#712)** and **shared todo-snapshot reconciler (#711)** are internal refactors with no user-visible behavior change.

## [0.5.2] — 2026-06-19

### Gemini CLI joins the lineup, the menu bar gets ~3× lighter under load, and context-pressure alerts become configurable.

### Highlights

#### Gemini CLI is now a supported agent

![Gemini CLI shown as a newly supported agent alongside Claude Code, Codex, Pi, Aider, OpenCode and Kiro CLI](assets/releases/v0.5.2/gemini-cli.png)

Irrlicht now watches Gemini CLI sessions and reports them in the same working / waiting / ready vocabulary as every other agent. It reads Gemini's JSONL transcripts under `~/.gemini/tmp`, follows nested subagent chats, and tracks per-turn token deltas — no SDK, no config. The adapter ships at the alpha maturity stage with 44 recorded scenarios behind it.

**Why it matters:** if quota pushes you from Claude Code or Codex over to Gemini CLI, your monitoring follows you instead of going dark.

(#668, #659, #679, #680, #681)

#### ~3× less CPU when you're running a lot of agents

![Before/after CPU bar chart: ~100% of a core before, ~31% after, with 40 agents at 200 WebSocket pushes per second](assets/releases/v0.5.2/cpu-coalescing.png)

With dozens of agents all ticking metrics at once, the macOS app used to redraw the whole session list on every single WebSocket message and saturate a CPU core. WebSocket-driven refreshes are now coalesced into one redraw per ~100ms window, and the per-row 1-second timers collapse into a single shared clock. State changes still flash through immediately, so the menu bar stays as responsive as ever.

**Why it matters:** running a fleet of agents no longer spins up your fan or drains your battery — measured ~100% → ~31% of a core under 40 agents.

(#693, #690)

#### Context-pressure alerts you can tune

![The Context pressure alert setting with a spoken-voice option and an "Alert at 80%" threshold field](assets/releases/v0.5.2/configurable-alerts.png)

The context-fill alert that warns you before a session runs out of room now has a threshold you set yourself — fire it at 80%, 90%, or wherever you like — instead of a fixed cutoff. The new alert lives in a tidied-up settings panel where less-common options collapse under an **Advanced Settings** group and in-progress features carry a **Beta** badge.

**Why it matters:** people who want an early heads-up and people who only want a last-second warning can each set the threshold that fits how they work.

(#692, #689, #702, #694)

### Added

- **Gemini CLI adapter** — transcript-, process- and PID-aware monitoring for Gemini CLI sessions, at the alpha stage. (#668)
- **`/ir:doc-review` skill** — an objective, binary-criteria documentation audit that files one agent-ready GitHub issue per doc surface; supports a `--report-only` dry run. (#698, #691)
- **Configurable context-fill alert threshold** — set the context-pressure alert as a percentage (default 80%) or an absolute token count; the former 95% critical tier is folded into the single configurable threshold. (#692, #689)
- **Settings: Advanced Settings group + Beta badges** — less-common controls collapse under a disclosure group, and in-progress features are marked Beta. (#702, #694)
- Full documentation of every environment variable, hook, and focus/CLI endpoint in the site docs. (#699, #700, #701)

### Fixed

- Dead sessions now age out correctly: a no-op refresh no longer bumps `updated_at`, so a crashed or abandoned agent stops looking alive. (#684, #667)
- A manual `/compact` now shows the full lifecycle — **working** for the whole compaction window, back to **ready** when it finishes — instead of staying frozen at the pre-compact state or stranding a mid-tool-use compaction in "working". The fix adds a Claude Code `PreCompact` hook and treats the manual `compact_boundary` as a turn boundary; existing installs pick up the hook on the next daemon restart, and an interrupted compaction is bounded by a timeout. (#658, #656, #657; follow-up to #641)
- The curl installer downloads and verifies the new build before removing the existing install, so a failed download can't leave you with no app. (#654)
- gemini-cli: ESC-cancel and aborted-turn notices now settle the turn, and a batch of detector edge cases are consolidated. (#659, #679, #680, #681)

### Changed / Distribution

- Gemini CLI moves from **planned** to **alpha** in the compatibility grids.
- Release DMGs are now codesigned before notarization, so Gatekeeper's primary-signature check passes on the DMG file itself. (#652)
- Dependency bumps: `vite` 8.0.14 → 8.0.16, `form-data` 4.0.5 → 4.0.6. (#686, #687, #688)

### Technical appendix

- **gemini-cli adapter** (`core/adapters/inbound/agents/geminicli/`): new transcript + process + PID adapter. Watches JSONL session files under `~/.gemini/tmp` named `session-<ts>-<first8hex>` (session id is the filename stem, not the header UUID), with nested subagent chats at `chats/<parent-uuid>/<child-uuid>.jsonl`. Process discovery matches the `bin/gemini` command line (the OS process is `node`); cwd is read from the transcript body, not a header line, which forced an `EnrichNewSession` pass off `m.LastCWD`. No explicit end-of-turn marker — a text-only assistant message maps to `turn_done`, benign info notices ("Model set to …") are ignored, and ESC-cancel / aborted-turn notices settle the turn (#659, #665). 44 scenarios recorded; consolidated detector fixes in #679 cover #660–#664, #676. (#668)
- **WebSocket refresh coalescing** (macOS): `session_updated` pushes are batched into a single `flushUIRefresh` per ~100ms window that patches all dirty sessions in one map pass + one recompose (`patchApiGroups(sessions:)`) rather than O(K·N) per-message recomposes. Per-row 1Hz duration `TimelineView`s collapse into one shared `DurationClock` observed only by leaf labels. Context-pressure alerts ride `rebuildSessionsFromMap` and are deferred by at most one window; state-transition notifications still fire synchronously at message time. Per-message debug `print()`s are gated behind `IRRLICHT_DEBUG` via the cached `irrlichtVerboseLogging` global. Added `tools/wsload` (a faithful WS load harness) plus a deterministic coalescing regression test. Measured 40 sessions / 200 pushes/sec, release: ~100% → ~31% of a core. (#693, #690)
- **Configurable context-fill alert threshold** (macOS): new `ContextPressureThreshold` value type (value + unit) as the single source of truth with a pure `isExceeded(by:)`; `SessionManager` seeds the 80%/percent default, drives `checkContextPressureAlerts` off the configured value (fires once per session, re-arms when the setting changes), and adapts the notification title/body to the unit. The session-row badge reads the threshold via `@AppStorage` and collapses to one tier — the former 95% critical tier (red badge + escalation notification) is removed. A token-count mode also fires when the model's context window is unknown (where percentage utilization stays 0). (#692, #689)
- **Settings reorganization** (macOS): less-common controls collapse under an **Advanced Settings** disclosure group; in-progress features carry a **Beta** badge. (#702, #694)
- **Detector no-op refresh** (`core/`): a refresh that produces no state change no longer advances `updated_at`, so the idle-sweep age-out timer isn't reset on every poll and dead sessions transition out as designed. (#684, #667)
- **claudecode manual `/compact` lifecycle**: a `PreCompact` hook forces **working** during compaction and the manual `compact_boundary` is treated as a turn boundary (releases to **ready** after); `EnsureHooksInstalled` adds the new hook on daemon restart, and an interrupted compaction is bounded by a timeout. (#658, #656, #657)
- **`/ir:doc-review` skill**: audits every documentation surface against binary criteria, anchors each finding to a quoted location with a stable ID so independent runs converge, and files one GitHub issue per surface with exact fixes. (#698, #691)
- **Docs**: documented all environment variables in `configuration.html` (#699), hooks + focus endpoints in `api-reference.html` (#700), and `irrlicht-focus` + `irrlichtrelay` in `cli-tools.html` (#701).
- **Release tooling**: `tools/build-release.sh` codesigns the DMG between `hdiutil create` and `notarytool submit` so the stapled ticket covers the signed bytes (#652); release-skill docs record the DMG-signature ordering, pre-v0.5.2 spctl interpretation, and port-safe smoke/canary guidance (#653, #655).
- **Dependencies**: `vite` 8.0.14 → 8.0.16 in `platforms/web` (#686, #687); `form-data` 4.0.5 → 4.0.6 in the onboarding viewer (#688).

## [0.5.1] — 2026-06-07

### Ghost sessions and stuck states fixed: /compact strandings, Claude Code 2.1.168's background daemon, and restart amnesia.

No new features this time — five fixes that together remove every known way a
session row could lie to you: sessions stuck "working" after `/compact`,
permanent ghost `proc-…` rows minted by Claude Code 2.1.168's new
background-daemon processes, a "?" agent icon from a startup race, and idle
sessions resurrected as "working" by a daemon restart.

### Fixed

- Running `/compact` in an idle session no longer strands it in "working" —
  the synthetic compact-summary transcript event is no longer mistaken for a
  real user turn. (#641, #642)
- Claude Code 2.1.168's background-daemon infrastructure (`claude daemon run`,
  `--bg-pty-host` PTY hosts, `--bg-spare` spares) no longer mints permanent
  ghost `proc-…` rows, and ghosts persisted by earlier versions are retired
  automatically on the first scan after upgrading. (#644, #648)
- Ghost pre-session rows whose real session is bound to a sibling process
  (e.g. a second `claude --resume` of the same session) are now swept
  continuously, not only at daemon startup — with a 90-second grace period so
  a freshly opened second agent in the same directory still gets its row.
  (#645, #646)
- Sessions created during a daemon-startup race no longer show "?" instead of
  the agent icon: the adapter identity is backfilled on the next activity
  event, which also unblocks PID discovery and ghost cleanup for that
  session. (#643, #647)
- A daemon restart can no longer resurrect an idle session as permanently
  "working": the last event type is persisted in the metrics ledger
  (schema v4), and older ledgers get a one-time full re-scan that also heals
  sessions stranded by the pre-fix parser. Dead background processes are
  likewise purged from the ledger instead of resurrecting on every restart.
  (#649, #650)

### Docs

- Corrected the documented `permissions.json` location: it lives in the
  daemon data dir, not Application Support. (#640)

### Technical appendix

- claudecode parser: `handleUserEvent` now skips user events carrying
  `isCompactSummary` / `isVisibleInTranscriptOnly`
  (`core/adapters/inbound/agents/claudecode/parser.go`), so a manual
  `/compact` — which never starts a turn — can't trip classifier rule 4 into
  `working`. Regression-covered by `compaction_test.go` against the recorded
  #641 transcript shape. (#642)
- processlifecycle: new `ProcessObserver.ArgvOf(pid)` port primitive —
  `KERN_PROCARGS2` parse on darwin (sharing the preamble decoder with the env
  reader via `procargs2ArgvOffset`), `/proc/<pid>/cmdline` on linux, stub
  elsewhere — and a per-adapter `agent.Process.ExcludeArgv` predicate
  consulted by the scanner. claudecode declares `IsInfraArgv`: positional
  matches on `daemon run` / `--bg-pty-host` / `--bg-spare` argv elements
  (never substring scans, so prompts merely mentioning those tokens stay
  matched; a nil argv is never excluded — no exclusion on absence of
  evidence). Verdicts are cached per PID (argv is immutable for a process's
  lifetime), nil reads are retried next poll, and the first excluded verdict
  emits a one-shot retirement removal that deletes pre-sessions persisted by
  pre-filter daemons. (#644, #648)
- detector: `sweepSupersededPreSessions` now also runs on the
  `CheckPIDLiveness` tick instead of seed-only. `findSupersedingSession`
  stays the single matching predicate, extended to return the match kind:
  PID matches retire immediately; the CWD fallback only retires pre-sessions
  older than 90s whose superseding session has a live, distinct PID —
  guarding the #113 two-agents-one-cwd regression. Deletions route through
  `deletedSessions` so the scanner can't flap-remint. (#645, #646)
- detector: `processActivityLocked` backfills `state.Adapter` from the
  watcher identity under `WithSessionStateLock` (#606 discipline), healing
  sessions created through the no-identity debounce/refresh fallback; since
  the PID-discovery retry passes `state.Adapter`, discovery and pre-session
  cleanup unblock on the same pass. (#643, #647)
- tailer: `LastEventType` is persisted in `LedgerState` and restored in
  `SetLedgerState`; `LedgerSchemaVersion` bumped to 4 with the load side
  aliasing the canonical const so write and validate can't drift.
  Older-schema ledgers are discarded on load → one-time full re-scan under
  the current parser, which heals sessions already persisted as `working`
  over silent transcripts. The background-process liveness probe's dead
  verdict now calls `PurgeDeadBackgroundProcs`, dropping phantom
  `background_procs` ledger entries that previously resurrected as
  `background_process_count=1` on every restart. (#649, #650)
- claudecode permissions: the transcripts (observe) permission's user-facing
  `Touches`/`Detail` text now discloses the process scanning it has always
  gated — reading the working directory and command line of running `claude`
  processes. (#648)

## [0.5.0] — 2026-06-06

### Consent-first permissions, agent-authored task ETAs, and Kiro CLI joins the watch list.

### Highlights

#### Nothing is read or modified until you grant it

![Permission wizard listing Claude Code and Codex with per-permission toggles, what each permission touches, and an Apply button](assets/releases/v0.5.0/permission-wizard.png)

Every read and modification irrlicht performs — transcript tailing, hook installs, statusline wraps, database polling — is now a declared per-agent permission behind explicit consent. When irrlicht detects a coding agent it hasn't asked about, a wizard appears on whichever surface you're looking at (macOS app or web dashboard), shows exactly what each permission touches, and exercises nothing until you hit Apply. Revoking actively undoes: hooks uninstall, watchers stop.

**Why it matters:** you can see — and veto — every way irrlicht touches your system, per agent, before it happens.

**Heads-up on upgrade:** existing installs see the wizard once after updating, and monitoring is paused until you answer it. Notifications are now opt-in by default too.

(#570, #571, #579, #583)

#### Know when your agent will be done

![Dashboard session list where a working session shows a ~9m-left task ETA chip beside its cost, with task progress 3/5 underneath](assets/releases/v0.5.0/task-eta.png)

Working sessions now carry a task-completion ETA chip — "~9m left" — in the web dashboard and the macOS menu bar. The agent authors its own progress estimate and emits it as a hidden in-band marker; irrlicht parses it read-only, projects a completion time from the measured pace, and degrades honestly: a range while the rate is barely measurable, dimming when the last report goes stale, and a tasks-derived fallback when no marker arrives at all.

**Why it matters:** "is it nearly done or should I grab lunch?" is now answered at a glance, for every working session, without asking the agent.

(#558, #567, #605, #621, #626)

#### Kiro CLI joins the watch list

![A Kiro CLI session row showing a live context bar, task progress 1/2, and the model name](assets/releases/v0.5.0/kiro-cli.png)

Irrlicht now watches AWS Kiro CLI sessions: live working/waiting/ready state, project + branch resolution, PID binding, task progress synthesized from Kiro's todo lists, and model + context-window metrics read from Kiro's session sidecar.

**Why it matters:** if Kiro is one of your agents, it now shows up beside Claude Code, Codex, and the rest — same row anatomy, same states, no special casing.

(#280, #590, #603, #613)

### Also in this release

**Added**
- **`irrlicht-ls` reaches dashboard parity and ships in the default install** (#554, #580, #609) — hierarchical subagent display, project group headers, color-coded context utilization, cost and adapter columns, task-progress detail lines, `--format json`, and `--id`/`--state`/`--project`/`--adapter` filters; the PKG now symlinks it into `/usr/local/bin`.
- **Menu-bar attention icon for pending permission items** (#607) — the macOS icon signals when an agent is waiting on a permission decision.
- **Gas Town: unified rig/role/cost display in the session list** (#559, #560).

**Fixed**
- **Gas Town polling no longer spikes CPU** (#557, #575) — event-driven polling replaces the hot loop.
- **Stale subagent badges** (#601, #600, #637) — waiting-path cleanup, observable deletions, and push Seq-gap detection with immediate re-hydration keep parent badges truthful.
- **Sessions survive daemon restarts mid-run** (#576, #584) — stale transcripts owned by a live process are rescued at backfill instead of being dropped.
- **Web: rows of a single collapsed group render** (#564, #566).
- **macOS login item re-registers on every launch** (#562, #563) — a self-heal for installs where the login item silently vanished.
- **macOS: premium voices whose names carry a quality suffix match again** (#569).
- **First launch after install no longer races Gatekeeper** (#553) — the installer pre-warms assessment so the app is ready before the daemon wait expires.
- **Ready-state icon stays inside its layout box** (#596, #598).
- **Workflow-tool subagents link to their parent session** (#565, #635) — and workflow run journals are no longer mistaken for transcripts.
- **Kiro: permission-gated edit-tool prompts classify case-insensitively** (#588, #612).
- **Claude Code: task IDs are taken from TaskCreate results** (#620) — and pruned task lists clear instead of lingering.

**Changed**
- **The eyed-flame mark lands everywhere** (#587, #594) — app icon, menu bar, favicon, landing page, and docs all swap to the new mark; shape-only, the state-color system is unchanged.
- **Notifications are opt-in by default** (#579) — part of the consent-first rollout; kitty click-to-focus asks before using remote control.

**Docs**
- **macOS setup guide on the site** (#574).

### Technical appendix

- **Consent-first permission architecture (#570, #571, #579, #583).** New `core/domain/permission` package: `State`/`Kind`/`Set` with absent-key-means-pending as the upgrade path. Adapters declare `Permissions` on `agent.Agent` with Apply/Remove effect closures — claude-code: transcripts/hooks/statusline/instructions; codex + pi: transcripts; aider: history; opencode: database; gastown: state; launcher: env; kitty: remote-control. `PermissionService` exercises grants, undoes revokes (hook uninstall, watcher stop), persists `permissions.json`, arbitrates wizard answers across surfaces (first answer wins; a dataless `permissions_updated` push dismisses the other surface), and runs an always-on detection poller (pgrep / GT_ROOT stat probe, no session reads) only while something is pending in ask mode. `SessionDetector` + `OrchestratorMonitor` gained `AddWatcher` seams so monitoring starts/stops dynamically at grant/revoke; the startup seed and stale-working refresh honor per-adapter consent for persisted sessions. `GET /api/v1/permissions` + `POST /api/v1/permissions/answer`; hook and statusline receivers drop payloads (200) while ungranted. `IRRLICHT_PERMISSION_MODE=grant-all` auto-grants for demo/record/test daemons, strictly in-memory, never persisted. `--uninstall-hooks` also records hooks=denied so a restart cannot silently reinstall. The task-eta CLAUDE.md managed block became the `instructions` permission (#577, #583); notifications flipped to opt-in and kitty remote-control got its own consent (#579). The auto wizard locks its agent set at presentation — a mid-decision detection flip or a newly detected agent never disturbs an open wizard; only answers dismiss it.
- **Task-completion ETA pipeline (#558, #567).** The agent emits `<!-- {"marker":"irrlicht-eta","total_rounds":N,"completed_rounds":M} -->` in-band; the claudecode adapter scans full text blocks tolerantly (accepts key drift, rejects absurd values, latest valid wins, never errors — `AssistantText` is tail-truncated to 200 runes so the scan runs pre-truncation). `TaskEstimate` mirrors through tailer → domain (`SessionMetrics.TaskEstimate` + `TaskCompletionEta`, nil carry-over in `MergeMetrics`) → metrics adapter. `ForecastTaskCompletion` is the single swappable projection seam: measured rate `elapsed/completed` anchored at session start. Web chip: hidden unless working with reported progress, range below half completion, stale dimming past 3 min, minute resolution (`taskEtaPresentation`, mirrored in `SessionListView.swift`).
- **ETA hardening (#605, #621, #626, #619, #638, #620).** #605 makes the chip drop-proof: a tasks-derived estimate falls back when no marker arrives, a PostToolUse-hook carrier survives text-block drops, and a 0/N "estimating…" chip appears within seconds of the first marker. #621 widens the point ETA into a pinned-high range between markers — the low bound counts down in real time, the high bound stays pinned until fresh progress, so the ETA never silently drifts upward. #626 adds subagent-aware aggregation and freshness-based source precedence (marker > tasks > subagents with 180 s grace). #619 (v3) makes the per-phase marker mandatory via the Bash-description carrier; #638 (v4) moves the first marker onto that carrier too, after server-side text-block drops were observed eating pre-tool-call prose. #620 takes task IDs from authoritative TaskCreate results and clears pruned task lists.
- **Kiro CLI adapter (#280, #590, #603, #613, #612).** `FilesUnderRoot`/`JSONLineParser` adapter watching `~/.kiro/sessions/cli/<uuid>.jsonl` (verified against kiro-cli 2.5.1). Versioned envelope events Prompt / AssistantMessage / ToolResults / Clear; no explicit end-of-turn marker — a text-only AssistantMessage maps to turn_done, one carrying toolUse keeps the turn open. The transcript carries no cwd: `pid.go` and `GetCWDFromTranscript` fall back to the `<uuid>.json` metadata sidecar via `transcript.ExtractCWDFromSidecar` (token-walk; the conversation state blob is never fully parsed). CWD-based PID discovery via `pgrep -x kiro-cli` — the chat parent owns the session cwd and the transcript isn't kept open between writes. #603 adds the sidecar `MetricsReader`: model + context window surface live (per-turn credits parsed but not yet priced). #613 synthesizes `TaskCreate`/`TaskUpdate` deltas from Kiro's `todo_list` create/complete events. #612 fixes permission-gated edit-tool classification to match case-insensitively (#588). Onboarded as a matrix column with an interactive tmux driver (headless `--no-interactive` persists no session file).
- **Session-detection internals (#576/#584, #572/#573, #606/#618, #628/#634, #592/#595, #565/#635).** Backfill rescues stale transcripts owned by a live process instead of dropping the session (#584). `BuildAgentGroups` no longer mutates its input sessions (#573). PID assignment is synchronized with the detector loop (#618) and the pidmanager's sweep paths were brought under `assignMu` with the safe paths documented (#634). The dead `ContentChars` pipeline is gone and kiro tool-status semantics are pinned by test (#595). Workflow-tool subagents link to their parent via the run journal's parent field, and run journals themselves are excluded from transcript discovery (#635).
- **Web client (#566, #637, #601).** A single collapsed group renders its rows (#566). Clients detect gaps in the push Seq counter and re-hydrate immediately instead of waiting for the next poll (#637, closing the 64-slot drop window from #601's diagnosis). Stale subagent state fixes: waiting-path cleanup, summary ordering, observable deletions, history leak (#601).
- **Gas Town (#575, #560, #633).** Polling is event-driven, eliminating the CPU spike of the 1 s hot loop (#575). Rig/role/cost render as one unified block in the session list (#560). `gt` fetch timeouts are logged instead of silently falling back (#633).
- **macOS app (#607, #598, #569, #563, #585, #610).** Menu-bar attention icon when permission items are pending (#607); ready-state icon clamped to its size × size layout box (#598); premium-voice matching tolerates quality suffixes in voice names (#569); login-item registration reconciles on every launch (#563); `swift test` passes clean on main (#585); GroupView snapshots pinned to dark aqua (#610).
- **CLI + install (#580, #609, #553).** `irrlicht-ls` gains the dashboard's full feature set — hierarchy with `[N agents: Ww/Rr]` badges, group headers, context-pressure coloring, cost/adapter columns, waiting-question and `N/M completed` detail lines, `--format json` in the grouped `/api/v1/sessions` shape, and id/state/project/adapter filters — still file-only, no daemon required (#580). It ships in the app bundle and the PKG postinstall symlinks it into `/usr/local/bin` (#609, #608). The curl installer pre-warms Gatekeeper assessment so first launch beats the daemon wait (#553).
- **Brand (#594).** The eyed-flame mark replaces the previous flame as a shape-only swap across app icon, menu bar, favicon, landing page, docs, and the design system; state colors and gradients carry over unchanged (#587).
- **Tooling / CI / tests.** gofmt sweep with a CI gofmt gate (#629, #632) and a follow-up format + golden-regen-doc pass (#623). Test de-flakes: FSWatcher event timeout widened for loaded CI runners (#630), ParentBadgeCleared polls for condition (#624, #631), gastown replay settle window widened under `-race` (#611), deterministic cursor-GC aging in the opencode watcher test (#614), child-ready polling instead of fixed sleeps (#578, #582). Onboarding-factory (internal fixture tooling, no runtime impact): on-disk recordings became the single source of truth (#556), coverage-matrix viewer paginates agent columns (#591), kiro-cli `auto-classified-permission` re-recorded at 5/5 with full daemon coverage (#627), claudecode `workflow-fanout` recorded at 7/7 phases (#636). Release-skill docs record `build-release.sh` as the authoritative build path + canary port hazard (#552).
- **Model aliases.** codeburn `BUILTIN_ALIASES` sync ran at release time: no new entries (the lone upstream addition, `gpt-4.1` → `gpt-4.1`, is a self-alias irrlicht intentionally omits); all eight `LOCAL_OVERRIDE` entries unchanged upstream.

## [0.4.8] — 2026-05-30

### Watch your agents from any machine — the `irrlichtrelay` ships, alongside a Linux daemon and per-provider quota tracking.

### Highlights

#### Watch every machine from one place

![Three irrlichd daemons pushing over authenticated wss to a standalone irrlichtrelay, which fans out to the macOS app and web dashboard](assets/releases/v0.4.8/relay.png)

`irrlichtrelay` is a new standalone binary. Point each machine's daemon at it and your macOS app and web dashboard show every session from every host in one aggregated list — your laptop, a Linux box, a VM — without being at any of them. The link is secured end-to-end: TLS/`wss`, bearer-token auth (with a token-minting CLI), an origin allowlist, and per-IP / per-connection caps.

**Why it matters:** you no longer have to sit at the machine running an agent to see what it's doing — one relay, every host, from anywhere, over an authenticated connection. (#483, #547, #544, #548, #519)

### Added
- **Linux daemon** (#482, #478) — `irrlichd` now builds and runs on Linux (amd64 + arm64), daemon-only, behind a portable `ProcessObserver` observation layer; install via the same `curl … | sh` one-liner.
- **Per-provider windowed usage spend + subscription empty-state** (#441, #386) — usage and quota are tracked per provider, with a clean empty-state before the first window of data lands.
- **OpenCode inherits OpenAI rate limits** (#424) — OpenCode sessions pick up the OpenAI rate-limit window via the JWT `account_id`, so quota burndown is accurate for OpenCode→OpenAI users.
- **Background Bash processes hold a session `working`** (#450, #452) — a claudecode session with a live backgrounded process stays `working` until it finishes, instead of falsely settling to `ready`.
- **Editable relay URL + token fields in macOS Settings** (#550) — the relay endpoint and bearer token are now editable text fields in the app's Settings.

### Fixed
- **Surface claudecode tool-use permission prompts as `waiting`** (#490) — a session paused on a permission prompt now flips to `waiting` instead of looking busy.
- **Codex: settle interrupted turns** (#464) — a `turn_aborted` is treated as turn-end, so an interrupted Codex turn settles instead of hanging in `working`.
- **Price Warp / Cursor / Antigravity sessions correctly** — added 22 new model aliases synced from codeburn (Warp auto-routers and codex display strings, Cursor dash-form reasoning tiers, Antigravity Gemini 3.5 Flash, and human-readable display-name forms), so these frontends price at real dollars instead of $0. Closes the alias-sync gap deferred in v0.4.7.
- **claudecode: strip trailing period from background-process output path** (#501).

### Changed / Distribution
- **Web dashboard split into three files** (#418) — `index.html` + `irrlicht.css` + `irrlicht.js`, with Vitest unit tests; the daemon serves them from disk, no codegen.
- **Linux replay Dockerfile relocated** to `tools/` (#499).

### Technical appendix

- **Relay (`irrlichtrelay`).** v0 round-trip daemon → relay → macOS + web (#483); v1·A secure exposure — TLS/`wss`, bearer-token auth + token-minting CLI, origin allowlist (#547); v1·B hardening — websocket read-limit + per-IP / per-connection caps (#544); v1 epic C–G — compound session keying across hosts, origin glyph, deploy artifacts, fade-on-disconnect, coding-factory demo (#548); macOS auto-connect on relay URL, connection-status dot, restored ⓘ + scroll (#519); editable relay URL + token Settings fields (#550); live cross-host round-trip testbed under `examples/` (#486).
- **Cross-platform observation layer.** New `ports.ProcessObserver` seam with build-tagged `process_{darwin,linux,other}.go`; the adapters are unchanged (internal seam, not DI), and a Linux daemon falls out — Windows is now "add one file" (#482, #478).
- **Quota / pricing.** Per-provider windowed usage spend + subscription empty-state (#441, #386); OpenCode→OpenAI rate-limit inheritance via JWT `account_id` (#424); 22 new frontend aliases in `core/pkg/capacity/aliases.go` synced from codeburn's `BUILTIN_ALIASES`. Five Warp codex aliases resolve to `gpt-5.3-codex`, which LiteLLM does not yet price — they log on miss and are flagged for a follow-up sync rather than blocking the release.
- **Session detection.** claudecode tool-use permission prompts surface as `waiting` (#490); backgrounded-Bash tracking keeps the session `working` and recognizes `TaskOutput` / `<task-notification>` completion in SDK-harnessed claude as well as `BashOutput` / `KillShell` in bare claude (#450, #452, #501); codex `turn_aborted` treated as turn-end (#464).
- **Onboarding factory (internal fixture tooling — no runtime impact).** Eight-phase rewrite of the scenario × adapter coverage matrix: `tools/agent-onboarding` → `tools/onboarding-factory`, with the `of` CLI as the sole writer of everything under `replaydata/` (#522–#530). Schema cutover to per-scenario shards — one catalog (`scenarios.json`) plus per-cell `metadata.json` in id-prefixed folders, every recording moved under `recordings/<name>/` (#510, #511, #514, #524). New 4-verb `ir:onboarding-factory` skill (create-scenario / create-agent / assess / record) retiring `ir:onboard-agent`; `of validate` as a CI integrity gate. Per-adapter column recordings landed across claudecode, codex, opencode, aider, and pi (#515, #517, #518, #504, #489, #477, and others).
- **Tests / CI.** Per-worktree state isolation + headless daemon startup smoke test (#448); hermetic replay so byte-identity goldens reproduce (#447, #451); fswatcher flake fixes (#485, #487); three-dot diff in the replaydata deletion guard (#466); web dashboard Vitest suite (#418).

## [0.4.7] — 2026-05-22

### macOS distribution levels up: Sparkle auto-updates and a notarized DMG, plus OpenCode task progress reaches dashboard parity.

### Added
- **Sparkle 2.x auto-update integration** (#413) — the app now checks for updates on launch and offers a one-click upgrade; a manual "Check for Updates…" button lives in both the popover and the Settings panel. Public EdDSA key baked into the Info.plist; signed appcast served from `irrlicht.io/appcast.xml`. First Sparkle-enabled release is v0.4.7; users on v0.4.6 must do one manual upgrade before auto-updates begin.
- **Web dashboard ports the macOS overlay's provider quota chip** (#417, closes #387) — popover and dashboard now show identical 5h/7d subscription bars (or cumulative usage spend) for the same `/api/v1/sessions` response. Stacked bars with pace marker and matching color thresholds; Settings modal gains a Provider-quota section with the same auto/subscription/usage controls as the macOS app.
- **OpenCode `todowrite` snapshots now surface as task-progress dots** (#410, closes #277) — parity with Claude Code's TaskCreate/TaskUpdate pipeline. Content-keyed deltas survive OpenCode's lack of stable todo IDs.

### Fixed
- **OpenCode working→ready latency** (#412, closes #278) — sessions flip from working to ready ~2.5 s faster; the SQLite metrics path was waiting on a debounce timer that no longer applies once the session is idle.
- **Claude Code wrapped command preserves user statusLine output** (#404) — irrlicht's status injection no longer overwrites a user's custom statusLine config.
- **Curl installer survives GitHub API rate limits** (#401) — falls back to the redirect-based latest-release URL when the API returns 403.

### Changed / Distribution
- **Developer-ID signed + Apple-notarized DMG** (#406, #409, closes #233) — first launch through the curl installer or Homebrew cask no longer trips Gatekeeper; the quarantine-strip workarounds in `site/install.sh` and the cask postflight are gone. Build script exits 1 if `DEVELOPER_ID` is set without `NOTARYTOOL_KEYCHAIN_PROFILE` to prevent shipping an un-notarized DMG.
- **`com.apple.security.get-task-allow` removed from production entitlements** (#407, #415) — Apple notarization rejects binaries with the debug entitlement set to true. Build-time + canary-install guards both assert the entitlement is absent on the shipping artifact, using value-aware XPath so an explicit `<false/>` doesn't false-fail.

### Regressed (temporary)
- **Focus-aware DND notification silencing disabled** — `com.apple.developer.focus-status` is a restricted entitlement that requires an embedded provisioning profile from Apple's developer portal; the Developer-ID cert alone doesn't grant it, so AMFI was killing v0.4.7 launches with POSIX 153. Entitlement stripped to unblock notarized shipping. The DND-silencing path from #338 is dark until a follow-up lands the provisioning profile work. Tracked in a fresh issue.

### Docs
- **Kitty terminal-host docs** (#402) — clarify that font/config changes require a full app restart, not just a reload.

### Removed
- **`tools/coverage-viewer` and `tools/find-flicker-sessions.sh` deleted** (#411, #414) — superseded by the unified agent-onboarding viewer (`tools/agent-onboarding`, port 8765).

### Internal
- **`/ir:onboard-agent` pipeline lands** (#328, #408) — drives every adapter through a shared agent-agnostic scenario catalogue keyed by capabilities; records lifecycle fixtures and surfaces material drift vs. committed recordings. First-class opencode driver added in this release. Scenarios marked `applicable: false` for the current adapter are now skipped rather than miscounted as failures.

### Deferred
- **Model alias map sync from codeburn skipped this release** — 13 upstream additions remain unsynced; several target canonicals (e.g. `gpt-5.3-codex`) are not yet in LiteLLM's pricing table, so adding them now would still resolve to zero-cost capacity. Will land in a follow-up once LiteLLM catches up.

### Technical appendix

- **Sparkle 2.x integration (#413)** — Sparkle 2.9.2 added via SwiftPM with a thin `UpdateManager` wrapping `SPUStandardUpdaterController` under `platforms/macos/Irrlicht/Managers/`. EdDSA keypair generated; public key `nKRcUPAmK6syLFEvp9O30FFvjhTIfGxYVv/6y8zpZI0=` baked into both the tracked `Info.plist` and the `tools/build-release.sh` heredoc. Settings panel gains an Updates section; popover gains a "Check for Updates…" row between Settings and Quit. `tools/build-release.sh` copies `Sparkle.framework` into `Contents/Frameworks/`, adds the `@executable_path/../Frameworks` rpath, and signs the nested helpers (Downloader.xpc, Installer.xpc, Updater.app, Autoupdate, framework binary) deepest-first before the outer bundle in both DevID and ad-hoc branches. New `site/appcast.xml` ships with one signed entry for v0.4.6 so the feed serves a valid response immediately. Private key lives in macOS Keychain with an out-of-band backup. **After installing v0.4.7, drag the app to `/Applications/`** — Sparkle refuses to self-update from a Gatekeeper-translocated `~/Downloads/` path.
- **Notarized + Developer-ID signed DMG (#406, #409)** — `tools/build-release.sh` signs the app bundle with the Developer ID cert + hardened runtime + entitlements when `DEVELOPER_ID` is set; notarizes and staples the DMG when `NOTARYTOOL_KEYCHAIN_PROFILE` is also set. The build exits 1 if `DEVELOPER_ID` is set but `NOTARYTOOL_KEYCHAIN_PROFILE` is not — a DevID-signed-but-un-notarized DMG would block Gatekeeper now that the cask postflight is gone. Build script now also signs the SwiftPM resource bundle (`Irrlicht_Irrlicht.bundle`) and copies AppIcon to Resources/ before the outer sign — both were missing and would have produced unsignable / iconless bundles. `FocusMonitor.swift`'s NSClassFromString-dispatch pattern remains for the future provisioning-profile path; the entitlements file ships empty in v0.4.7 because the focus-status restricted entitlement needs a portal-provisioned profile that we don't have yet (kept the dynamic-dispatch source so re-enabling is a one-line entitlements + cert-profile change).
- **`get-task-allow` removed from production entitlements (#407, #415)** — `platforms/macos/Irrlicht/Resources/Irrlicht.entitlements` no longer declares `com.apple.security.get-task-allow=true`. `Irrlicht-dev.entitlements` still carries it for local Xcode debug builds. The build's entitlement verification uses value-aware XPath rather than key-grep so an explicit `<false/>` doesn't false-fail. The canary install check in step 9 re-runs the same assertion against the actually-shipping bundle.
- **OpenCode todowrite → task-progress dots (#410)** — `opencode.Parser` is now stateful: each `todowrite` snapshot translates into the minimal `TaskCreate` / `TaskUpdate` delta sequence the tailer expects, content-keyed because OpenCode's todos carry no stable IDs. A parallel ~15-line accumulator in `core/adapters/inbound/agents/opencode/metrics.go` populates `metrics.Tasks` on the SQLite metrics path (replay-only would have been a single-file change). Replay fixture `replaydata/agents/opencode/regression/todowrite-basic/` covers the create / status-change / append / non-pending-on-first-sight matrix. New `TestComputeMetrics_TodowriteTasks` drives `querySessionMetrics` with a synthetic SQLite DB to cover the inline TaskDelta fold.
- **OpenCode latency fix (#412)** — eliminates a ~2.5 s tail where the SQLite metrics path waited on a debounce timer that no longer applied once the session went idle. New `core/application/services/debounce_test.go` pins the timing invariant.
- **`/ir:onboard-agent` pipeline (#328, #408)** — unifies fixture refresh + adapter bootstrap + new-agent onboarding into one skill. Drives the real CLI (currently `claude` and `opencode`) through a shared agent-agnostic scenario catalogue keyed by `requires: [capability]`; adapters declare `Capabilities` and the matrix cells fall out automatically. New `drive-opencode-interactive.sh` driver: each `send` step is an `opencode run --session <id>` subprocess; post-run SQLite export to the parts JSONL the parser expects.
- **Installer rate-limit hardening (#401)** — `site/install.sh` falls back to the `/releases/latest` redirect URL when the GitHub API returns 403.

## [0.4.6] — 2026-05-17

### Public roadmap page lands, with screenshots and concept tiles for every release row

### Highlights

#### Public roadmap at `/docs/roadmap.html`

![Roadmap page top — Horizon and v1.0 entries on a dashed future spine](assets/releases/v0.4.6/roadmap-page.png)

A chronological newest-at-top timeline shows every shipped release with big milestones, italic notes for narrower changes, and a compact `ALSO SHIPPED` roll-call of every other issue/PR. Future versions (v0.5 → v1.0 plus horizon) are bold guesses against the [Platform Rollout](https://github.com/ingo-eichhorst/Irrlicht/wiki/Platform-Rollout) wiki, with concept tiles for the in-flight relay-v0 work, the planned VS Code panel, iOS / iPadOS, Android + Apple watch, and the v1.0 second-desktop + hosted relay launch.

**Why it matters:** where the project is going is now discoverable without spelunking GitHub issues. Linked from every docs sidebar, the landing footer, and the `CHANGELOG.md` preamble. Future releases will migrate items from above the today line down across it as they ship. (#395)

### Added
- **Moonshot Kimi family in the alias map** — `kimi-auto`, `kimi-code`, `kimi-for-coding` resolve to `moonshot.kimi-k2-thinking` in LiteLLM (codeburn sync). Sessions on Kimi-routed frontends now price at non-zero.

### Changed
- **Brand: gradient flame refresh propagates across the remaining surfaces** (#394) — picks up the docs sidebar dot, design-system preview tiles, and the few last places where the old wisp survived the v0.4.5 rollout.
- **Working-state icon: heartbeat halo → breathing solid dot** (#393) — the SMIL halo animation was distracting; the solid dot with a gentle opacity breathe reads cleaner at 14px in the menu bar.
- **Web dashboard: subagent dot-matrix row dropped to match the macOS overlay** (#397) — the 89/96-style dot strip was a web-only detail that no longer matched the unified row anatomy shipped in v0.4.5.

### Fixed
- **Claude Code task list: prune entries absent from `task_reminder` snapshots** (#396) — the in-memory task list is reconciled against the authoritative snapshot so dropped tasks no longer linger as `in_progress` indefinitely.

### Docs / Tooling
- **Release-flow friction removed from `CLAUDE.md`** (#392).
- **`/ir:release` release-notes template + Step 4a-roadmap mechanics** — three-layer release notes (Headline → ≤3 Highlights with screenshots → Also → Technical appendix) at `.claude/skills/ir:release/release-notes-template.md`. Step 4a-roadmap codifies the roadmap-update protocol (Python recipe for ALSO SHIPPED, row-shape templates, today-line bump, pill rotation for minor releases).

### Technical appendix

- **Public roadmap page (#395)** — `site/docs/roadmap.html` is a single file with all CSS scoped inline (no `docs.css` edits). Pure-CSS git-branch via pseudo-elements: vertical spine via `.timeline-section::before`, minor-release nodes centered on the spine via `.release.minor::before`, patch nodes offset right via `.release.patch::before` (horizontal stub) + `.release.patch::after` (small dot at end of stub). Depth = 2 on the regex that finds release-block bounds, since both `<div class="release">` and `<div class="release-head">` open before the version label. ALSO SHIPPED list extracted via `git log <prev-tag>..<this-tag>` then noise-filtered for hex colors (`#34C759`) and natural-language `#N` uses (`sweep #2`, `Phase-narration #2`). Refs already cited in highlights / italic notes are pruned from each row's ALSO SHIPPED line to avoid duplication. Linked from every `docs/*.html` sidebar (new "Project" section between Architecture and Community), the landing-page footer, and the `CHANGELOG.md` preamble.
- **Roadmap concept tiles** — six future-section composites generated via Python + PIL + rsvg-convert, using the new gradient flame brand on a dark-themed dark panel matching the docs.css palette. Tiles live under `assets/roadmap/v<ver>/` (source) and `site/assets/roadmap/v<ver>/` (WebP + PNG). Past-section figures use the existing `assets/releases/v<ver>/` namespace. CSS `.release-figure` renders future tiles at 0.78 opacity and past at 0.92 — concept reads as concept, screenshot reads as shipped UI.
- **Release-notes template + Step 4a-roadmap expansion** — three-layer template at `.claude/skills/ir:release/release-notes-template.md` with worked example from v0.4.5. Step 2 / Step 4a in the skill updated to consume it; Step 4a-img enforces the highlight-image asset checklist (source PNG, site PNG, site WebP); Step 4a-roadmap codifies a 5-substep protocol (A. extract refs via git log, B. insert release row in past section, C. bump today line, D. pill rotation for minors, E. verify desktop + mobile + link spot-check).
- **Brand refresh continuation (#394)** — propagates the v0.4.5 single-path gradient flame to surfaces the original PR missed: docs sidebar `.dot` swapped for an inline gradient flame SVG, design-system preview tiles updated, AppIcon iconset regenerated via the reproducible `tools/build-app-icon.sh` builder so the .icns is byte-identical on re-runs.
- **Working-state breathing dot (#393)** — `svgIcons.working` in `platforms/web/index.html` swaps the SMIL heartbeat halo for a solid `<circle class="core" fill="#8B5CF6">` with a CSS keyframe `opacity` breathe (no animation under `prefers-reduced-motion`). macOS `SessionStateIcon` updated to match — `BreathingDot` SwiftUI view with `repeatForever` opacity transition, honoring `accessibilityReduceMotion`. Snapshot fixtures refreshed.
- **Web: subagent dot-matrix row removed (#397)** — the 89/96 progress-dot strip below the session row no longer renders. The strip was a web-only artifact that conflicted with the unified row anatomy in v0.4.5. macOS overlay never had it; this brings web in line. Removed `.subagent-dot-matrix` CSS + the corresponding row builder.
- **Claude Code task-list pruning (#396)** — the tailer treats `task_reminder` attachments as authoritative: after the existing `TaskDelta` loop, any local `in_progress` whose ID is missing from the snapshot is demoted to `completed`, and present-but-divergent-status entries take the snapshot value. Mirrors the v0.3.12 phantom-`in_progress` fix (#289) but for the absent-task case.
- **CLAUDE.md friction (#392)** — drops the reminder paragraph that conflicted with the `/ir:release` skill's own step ordering.
- **Model aliases — codeburn sync** — adds `kimi-auto`, `kimi-code`, `kimi-for-coding` to `core/pkg/capacity/aliases.go`, all `LOCAL_OVERRIDE` to `moonshot.kimi-k2-thinking` since LiteLLM only ships the dotted-prefix key. Five changed entries in the codeburn diff (`claude-4-opus`, `claude-4-sonnet`, `claude-4-sonnet-1m`, `copilot-openai-auto`, `gpt-5.1-codex-high`) are intentional `LOCAL_OVERRIDE`s — not updated.

## [0.4.5] — 2026-05-16

### Added
- **Pro / Max subscription burn-rate forecast in the macOS overlay** (#309, #379) — Two ingestion paths cover the major subscription combos: Codex CLI's `token_count` events carry `rate_limits` in-band (parser extension), and Claude Code's statusline JSON is captured via a new `statusLine.command` that POSTs to `/api/v1/hooks/claudecode/statusline`. The statusline chain is wrapped in `bash -c '...'` so the bash-only `tee >(...)` process substitution survives Claude Code's POSIX-sh invocation; v1 wraps installed before the fix are recognised and migrated on the next daemon start without losing the user's original statusline command. Snapshots flow into `SessionMetrics`; a 5-sample rolling history feeds a linear-projection forecast; the menu-bar header shows a provider chip (Anthropic / OpenAI inferred from `plan_type` or adapter) with stacked 5h / 7d horizontal progress bars carrying percent + reset time inline, coloured via the existing pressure-level ramp. Version moves out of the header and into a small footer in Settings so the header slot is always reserved for quota data.
- **Brand: new single-path gradient flame across design system + macOS app** (#388) — Replaces the old "outer + inner-highlight + tear ellipse" wisp (viewBox 32) with a single-path silhouette designed at viewBox 1254, plus per-state gradient treatments (purple / orange / green) and a flat mono + black/white variant set. Six source SVGs land under `assets/irrlicht_flame_*.svg`; the design-system preview gains a "state colors" tile row and refreshed palette swatches per hue; `OffFlameImage.swift` is rescaled to viewBox 1254 with the single path and the unused core gradient dropped; `AppIcon.icns` is regenerated via a new reproducible builder `tools/build-app-icon.sh` (rsvg-convert with qlmanage fallback) that produces a byte-identical `.icns` on re-runs. The landing-page navbar swaps its 8×8 `.sparkle` dot for an inline 22×22 gradient flame SVG using the new mark, keeping the breathe animation.
- **Unify per-row state icons across web and macOS** (#382) — Replaces the dashed circle (web) and SF Symbol hammer/hourglass (macOS) with a shared visual vocabulary: `working` = heartbeat halo (purple), `waiting` = two-bar pause (orange), `ready` = unchanged checkmark. Web swaps `svgIcons.working` for an inline SMIL heartbeat-halo SVG, drops the now-unused `.working` spin rules, and hides the animated halo under `prefers-reduced-motion` (steady inner dot remains). macOS adds a new `SessionStateIcon` SwiftUI view that renders the halo natively (`repeatForever`, honors `accessibilityReduceMotion`) and the pause bars as two `RoundedRectangle`s. Snapshot fixtures impacted by the icon swap are re-recorded. Closes #380.
- **`/ir:triage` assigns release milestones on `ready-for-agent`** (#375) — Triage was applying labels but leaving milestone empty, so every ready-for-agent issue still needed a manual maintainer pass to land in a release bucket. The skill now picks a milestone from priority and creates one if the bucket doesn't exist: `Priority-High` → `ACTIVE` (in-progress release), `Priority-Medium` → `NEXT`, `Priority-Low` → `FUTURE`. The three buckets are computed once per run from the latest published release tag (`gh release view --json tagName`), so the skill survives a version bump without an edit. Skipped on `needs-info` / `wontfix` and on issues already carrying a maintainer-set milestone. Bundled into the existing `gh issue edit` call, so still one round-trip per issue. The brief template gains a `**Milestone:**` line.

### Fixed
- **Detect imperative waiting cues without a literal `?`** (#381, #383) — `IsWaitingForUserInput` now classifies turns ending with an imperative ask ("let me know if it's right", "verify locally and reply with the diff", "awaiting your go-ahead before I merge") as `waiting` instead of falling through to `ready`. Adds `ExtractWaitingCue` alongside the existing `ExtractQuestionSnippet` — both are OR'd in the public predicate, leaving snippet semantics unchanged. The cue regex set comes from issue #381's coverage matrix: five buckets (direct asks, approval framings, action gates, curated imperatives, trailing soft asks), all running against the trailing 1–2 sentences so earlier paragraph content can't trigger false positives. `ExtractWaitingCue` walks the tail newest-first so when both the last and second-to-last sentence match a cue, the more recent (typically more natural for display) sentence is returned. State-classifier Rule 2a now reports `turn ended with question or cue → waiting`. Adds the `agent-imperative-pending` replay scenario and refreshes five existing claudecode goldens whose trailing assistant text contains imperative cues that should always have been waiting.
- **Web: migrate sessions when `project_name` lands after the first push** (#377) — The web dashboard's `applySessionUpdate` updated agent fields in place but never reconciled group membership when `project_name` changed. So if the first `session_created` WS push arrived before git-metadata enrichment had filled in `project_name`, the agent was placed in the "unknown" bucket and stayed there permanently. The macOS app dodges this because `patchApiGroups` schedules a full re-hydration on a missed session id; the web view had no equivalent path. Fix: on a `session_updated` for an existing top-level entry, detect when the new `project_name` points at a different group than where the agent currently lives, splice it out, find-or-create the target group, and clean up the source group if it goes empty (mirroring the pruning logic in `applySessionDelete`). Children inherit their parent's group and have their `sessionIndex` entries re-anchored via `indexChildren` so no stale group reference lingers.
- **Pricing: normalize frontend-rewritten model names — 63-entry alias map synced from codeburn** (#371, #376) — Sessions running through frontends that rewrite the model name before the LLM call (Cursor's `claude-4.6-opus-fast-mode`, OMP's `anthropic--claude-4.6-opus`, Antigravity's `gemini-3.1-pro-high`, …) priced at $0 because `CapacityManager.GetModelCapacity` did an exact LiteLLM-key lookup with no normalization. Adds `core/pkg/capacity/aliases.go` (a 63-entry alias map ported from codeburn's `BUILTIN_ALIASES`) and resolves it inside `GetModelCapacity` before the existing lookup. Exact-match only; no prefix/fuzzy logic. `logPricingMiss` now surfaces the canonical when an alias was resolved. Five aliases whose codeburn canonicals are missing from LiteLLM are marked with `// LOCAL_OVERRIDE: <reason>` and re-pointed to LiteLLM-present keys — every entry now resolves to non-zero pricing. Adds the `/ir:refresh-aliases` skill (standalone-PR + release-inline modes) that diffs against codeburn upstream and recognizes `LOCAL_OVERRIDE` markers, wired into `/ir:release` as Step 1.5 (fail-soft) so every release picks up new aliases. Verified end-to-end via replay against `claudecode/06-cost-calculation-07f5cca9`: an OMP-aliased input produces byte-identical $86.83 cost vs the canonical baseline. (The v0.4.5 Step 1.5 codeburn fetch was blocked by the local agent's permission classifier, so the in-repo alias map is unchanged from v0.4.4; no new aliases were added this cycle.)

### Docs
- **List VS Code extension as a planned platform** (#370) — Adds "VS Code extension" between CLI (alpha) and Linux (planned) in both the landing-page Platforms column (`site/index.html`) and the README Platforms table; the README row links to the tracking issue (#350). Groups editor/UI surfaces (menu bar, web, CLI, VS Code) before OS-target planned items (Linux, Windows, iOS/iPadOS).

## [0.4.4] — 2026-05-16

### Added
- **Web dashboard reaches overlay parity (beta)** (#354) — The dashboard served at `http://127.0.0.1:7837` now reaches visual and functional parity with the macOS menu-bar overlay, in service of the upcoming VS Code panel (#350) and future relay-served clients. Row anatomy matches `SessionListView.swift`: state · num · subagent badge · branch · ctx-bar (with token overlay inside) · cost · model · adapter icon, with strict `flex-wrap: nowrap`, branch + bar growing into available slack, and a 22 px row height that survives the Context ↔ history mode toggle without shifting rows. Stacked below the row are the waiting question, task progress dots, the right-anchored 89/96-style subagent dot-matrix, and the pressure alert. The header carries the version chip, aggregated state icons (≤ 3 inline, else "N sessions"), a view-mode cycle (`Context / 1 Min / 10 Min / 60 Min`), a theme toggle (☀/☾), a settings cog (⚙), and a 3-state connection indicator (`watching` / `reconnecting` / `disconnected`) with a banner when the daemon connection drops. A new Settings modal mirrors `SettingsView.swift` minus the bits the web can't do — show-cost, debug mode (toggles row-id/row-elapsed/row-created chips), and three notification toggles (ready / waiting / context pressure) that fire `new Notification(...)` only when the dashboard isn't the focused tab. Themes pick `icon_svg_light` vs `icon_svg_dark` per resolved theme so the Codex icon is now visible on both. Group headers cycle day/week/month/year on click, persist their collapse state in `localStorage`, and Gas Town groups get a ⛽ glyph. A responsive cascade keeps the context bar — the load-bearing signal — visible at any width: cost drops below 420 px, model below 360, adapter icon below 320. On the daemon side this added exactly one route: `GET /api/v1/version` returning `{"version": "..."}`. The previous timeline-heatmap and Raw-JSON tab — both debug surfaces the overlay never had — are removed. Click-row-to-jump, per-event sound pickers, and Launch at Login remain overlay-only by intent. Marked **beta** in `README.md` and `site/docs/quickstart.html`.

### Fixed
- **Codex split-event `token_count` priced at $0** (#361) — Codex sessions reported $0 cost because the parser emitted `PerTurnContribution{Model: ""}` on every `token_count` event — Codex splits the model name onto `turn_context` and the usage cursor onto `token_count`, so the tailer bucketed deltas under `cumByModel[""]`, which has no pricing. In `applyContribution`, contributions with no model now fall back to `t.metrics.ModelName` (already maintained by `applyModelMetadata` from `turn_context`) so pricing and the UI's model display read the same field by construction. `LedgerState` persists `ModelName` so the fallback still works on the first `token_count` after a daemon restart, when the next `turn_context` might not arrive until the following turn boundary. Six Codex replay goldens regenerated with the corrected pricing; `proposed-plan-pending` stays uncosted because its model (`gpt-5.2-codex`) isn't in the LiteLLM cache — the explicit out-of-scope case in the issue.
- **Adapters honor agent-CLI env vars for relocated session dirs** (#349) — Three coding-agent adapters now respect their upstream env-var convention for relocating session transcripts: **Pi** via `PI_CODING_AGENT_SESSION_DIR` (the absolute session dir itself), **Claude Code** via `CLAUDE_CONFIG_DIR` with `/projects` appended (transcripts only — the PID-metadata directory at `~/.claude/sessions/` remains hardcoded because that hunk is unverified), and **Codex** via `CODEX_HOME` with `/sessions` appended. `fswatcher.New` treats an absolute `dir` as-is and falls back to `$HOME`-relative for relative paths, one small seam with no caller signature change. Non-absolute env values (relative paths, unexpanded `~`, trailing slashes) are `filepath.Clean`-ed and rejected with a `log.Printf` warning so a misconfigured path surfaces in logs instead of silently watching the wrong place. Env vars are read once at `Agent()` construction (daemon startup), so a daemon restart is required after changing them. Default-install behavior is unchanged. Aider and OpenCode are intentionally untouched — aider is per-CWD with no root to override, and opencode uses XDG via SQLite.

### Docs
- **Subtle mascot illustrations + sentence-level correctness audit** (#365) — Adds 9 thematically-matched flame-mascot figures across `site/docs/*.html` (one centered hero on the docs index, eight float-right on the major pages), designed to read on both light and dark themes — 28 × 1024×1024 source PNGs committed under `assets/mascot/transparent/` (~45 MB) become 9 × 640px WebP at quality 88 under `site/assets/mascot/` (908 KB, ~6% of source). Floats reflow to centered blocks at ≤ 720 px. Three parallel review passes then cross-checked every factual claim in the docs against the current Go source and fixed 17 stale or wrong statements: `light-system.html` context-pressure thresholds corrected from `0–70% / 70–85% / 85%–155K / 155K+ tokens` to `0–60% / 60–80% / 80–90% / 90%+` to match `core/pkg/tailer/tailer_metrics.go`; `installation.html` flame icon called a "sparkle"; six `contributing.html` references to the deleted `./validate.sh` script replaced with the current `go test ./core/... -race -count=1` + `tools/replay-fixtures.sh` workflow; `adapters.html` package rename `processscanner/` → `processlifecycle/` plus a corrected recursive two-level claude-code fswatcher description and a generalized per-adapter `pgrep -x` or `pgrep -f` claim with backoff; `architecture.html` HTTP/WS diagram updated to `/api/v1/sessions(/stream)`; `api-reference.html` `adapter` field listing all 5 wired adapters plus empty (was only `claude-code` or `codex`); `cli-tools.html` removed never-implemented `--format json` and `--id <prefix>` flag docs and corrected log filename to `events.log`; `configuration.html` log filename to `events.log`; `session-detection.html` `lsof` command updated to include the `-Fn` flag actually used in `osutil.go`.

### Distribution
- **Five release-skill guardrails against v0.4.3's shipping defect** (#360) — v0.4.3 shipped a binary that crashed on every end-user install (#357 root-caused it; #356 + #358 landed the code/config fixes). Five further guardrails make the same shape of bug unable to recur. (1) Drop `NSFocusStatusUsageDescription` from the Info.plist template — with `Intents.framework` statically linked, TCC preflights `kTCCServiceListenEvent` at process startup regardless of whether any Intents API runs, and SIGABRTs ad-hoc-signed builds regardless of the usage description; for ad-hoc builds the key is harmful, not helpful. (2) Rewrite the coupling-rule prose with a per-key include/exclude table for ad-hoc vs Developer-ID modes, explaining the actual three-way relationship between Apple-restricted entitlements (AMFI-gated), `NS*UsageDescription` keys (TCC-gated *if* the matching framework is linked), and the linked frameworks themselves (the structural lever). (3) Add a framework-link audit between Swift build and signing: `otool -L` the freshly-built binary against a `FORBIDDEN_FRAMEWORKS` list and abort the release on any match with a reason and a pointer to the source-level fix pattern (the `FocusMonitor` `NSClassFromString` dance from #358). (4) Strengthen smoke-test failure semantics with explicit "DO NOT SHIP" framing on failure, a `tccutil reset` prereq to clear poisoned cache, and a four-step debugging checklist anchored in the diagnostic moves that actually surface root cause. (5) Replace Step 9 verify with a real end-to-end install canary that runs `curl ... | sh` against the just-published release and validates the app is running, at the right version, with no entitlements — `pgrep`-based ground truth because the installer's `"Launching... ✓"` lies when AMFI kills the app immediately.

## [0.4.3] — 2026-05-15

> **Note:** Assets re-cut later the same day. The original v0.4.3 binary statically linked `Intents.framework` (via `FocusMonitor.swift`'s direct `INFocusStatusCenter` calls), which made macOS TCC preflight `kTCCServiceListenEvent` at process startup and AMFI/TCC SIGABRT the ad-hoc-signed binary with `launchd POSIX 153` on every end-user install. The re-cut moves `FocusMonitor` to dynamic dispatch (`NSClassFromString` + `SecCodeCopySigningInformation` gate) so Intents.framework is never loaded on ad-hoc builds. DND-aware notification silencing is paused until Developer-ID signing lands (#233); restoration tracked in #357. Release-skill regression fix that prevents recurrence: #356.

### Added
- **macOS: autostart Irrlicht.app at login, on by default** (#343) — On first launch the app registers itself as a login item via `SMAppService.mainApp` so the menu-bar overlay is up before you open your first terminal. A new toggle in Preferences flips the setting, and the choice is persisted to `UserDefaults`; a one-time gate (`didApplyDefaultLoginItem`) ensures the default never re-enables itself after you turn it off. The XPC call to launchd runs on a detached `userInitiated` task so the toggle animation stays smooth on slower Macs. The unsigned-then-signed-build dev edge case is called out inline in `applyDefaultIfNeeded` so future maintainers know why the gate exists.

### Fixed
- **macOS: focus VS Code windows on other Spaces** (#344, #348) — When VS Code (or Cursor / Windsurf) was fullscreen on a different macOS Space, clicking a session row in the overlay was a silent no-op. AX's `kAXWindowsAttribute` omits cross-Space fullscreen windows for Electron hosts, so the title-matching activator never saw the target window. The fix enumerates the app's Window menu instead — that list is always complete — and AX-presses the title-matching item so macOS performs the Space switch and window raise atomically. Window-menu titles are recognized across the major macOS-supported locales (en/de/fr/es/it/pt/nl/sv/da/no/fi/pl/cs/ru/tr/ja/zh-Hans/zh-Hant/ko) so the path works for non-English users too. Hardening from /simplify review: drop the second-to-last-menu positional fallback (could trigger a destructive action in non-Cocoa-standard apps), unwrap `menuBarRef` before `CFGetTypeID`, and collapse the imperative lookup into `first(where:) + compactMap`.
- **daemon: session disappears when a second Claude is opened in the same VS Code window** (#345, #347) — Opening a second Claude Code session inside the same VS Code window briefly leaves the new process in the parent CWD before it `cd`s into its worktree. The scanner minted a `proc-<NEW>` pre-session for that CWD; the claudecode adapter's CWD-based PID discovery — with no transcript yet, so the metadata-based filter is bypassed — then returned the *neighbor* process's PID, and `HandlePIDAssigned`'s same-PID cleanup deleted the legitimate neighbor's session row. The row reappeared later via the activity-driven recovery path, which presented as a confusing flicker. Fix: pre-session IDs already encode the PID by construction (`fmt.Sprintf("proc-%d", pid)` in `processlifecycle/scanner.go`), so the daemon now short-circuits adapter-level discovery for them and calls `HandlePIDAssigned` directly with the parsed PID. The short-circuit sits above the `ProcessWatcher == nil` / `discoverFn == nil` guards so it's robust against future adapters that have a process matcher but no `PIDForSession`. Real sessions (UUID IDs with a transcript path) continue through the adapter unchanged. E2E regression test uses `sync/atomic.Int32` for the discovery-call counter so a future regression races visibly under `-race`.

### Docs
- **Landscape page refresh against live GitHub data** (#346) — `site/landscape/index.html` and `site/landscape/compare/index.html` regenerated from a fresh `gh api` sweep of 38 tracked agents (May 15, 2026 snapshot). Aider and OpenCode flip from `planned` to `live` in the landscape table to match their existing adapters under `core/adapters/inbound/agents/`. Two repo renames propagated: Pi `badlogic/pi-mono` → `earendil-works/pi` (the v0.74 move) and Warp `warpdotdev/Warp` → `warpdotdev/warp`. Two plausibility-rule trips noted with explicit reasoning: Warp jumped 26.5k→58.5k stars after open-sourcing its codebase (description and language metadata flipped from null to "Warp is an agentic development environment, born out of the terminal." / Rust / AGPL-3.0); Ruflo grew 33.1k→51.3k on viral promotion. The `ir:agent-releases` skill's `tracked-releases.md` adds 22 new versions across Claude Code (v2.1.120–v2.1.142), Codex (v0.125–v0.130 stables), Pi (v0.71–v0.74), and Gas Town (v1.0.1, v1.1.0), with five upstream items flagged for verification against the live adapters (all five verified post-release; findings recorded on #312 and a new ticket filed at #349 for Pi's `PI_CODING_AGENT_SESSION_DIR` env-var support).

## [0.4.2] — 2026-05-15

### Changed
- **macOS app: drop legacy file-polling, retire vaporware `IRRLICHT_DISABLED` env var** (#337) — `IRRLICHT_DISABLED` was never wired into any code path, and `IRRLICHT_USE_FILES` gated a fallback path in `SessionManager` that the WebSocket transport has fully replaced; both are removed. ~165 lines of dead Swift in `SessionManager.swift` go with them (file watcher, debounce/periodic timers, `loadExistingSessions`, `createInstancesDirectoryIfNeeded`); init unconditionally uses WebSocket. Equivalent orphan reaping still happens daemon-side via `PIDManager`'s `syscall.Kill(pid, 0)` sweep — no safety net was lost. The macOS app no longer reads from the daemon-owned `instancesPath`; that ordering dependency is now documented inline.

### Docs
- **configuration: document four real env vars with concrete recipes** (#337) — `site/docs/configuration.html` drops the `USE_FILES` / `DISABLED` rows and adds rows for the four env vars that exist in code but were undocumented: `IRRLICHT_UI_DIR`, `IRRLICHT_BIND_ADDR`, `IRRLICHT_MDNS`, `IRRLICHT_DEBUG`. A "When to use these" section walks three real recipes — LAN phone access (with both shell-env and `launchctl setenv` flows so it works whether the daemon is shell-launched or auto-spawned by the macOS app), "Dashboard UI not found" recovery (showing the full four-place auto-detect order so the override slots in clearly), and a debug state dump. The original `IRRLICHT_DEBUG=1 open -a Irrlicht` example was broken on macOS — LaunchServices spawns GUI apps without inheriting shell env — and is replaced with three working alternatives (direct binary invocation, `open --env`, `launchctl setenv`).
- **architecture, SECURITY: drop vaporware kill-switch bullet, cross-link network-exposure docs** (#337) — `site/docs/architecture.html` no longer mentions the `IRRLICHT_DISABLED` kill switch (which never existed). `SECURITY.md` cross-links the network-exposure paragraphs to `configuration.html` and to the planned hub-mode design.

### Distribution
- **Release skill: enforce long-line paragraphs in release notes / PR body** (#335) — GitHub renders release-body markdown with the GFM "breaks" extension, so every soft line break inside a paragraph or bullet becomes `<br>`. The v0.4.0 and v0.4.1 release bodies were hand-wrapped at ~75 cols and shipped as a stack of short ragged lines on the release page (both since fixed via `gh release edit --notes-file`). Step 2 of `/ir:release` now carries an explicit line-wrap rule explaining the difference between GFM-with-breaks (release notes, PR body, issue body) and standard CommonMark (`CHANGELOG.md`); Step 8 switches the example from `--notes` to `--notes-file` pointing at a tempfile, so the body is reviewable, re-runnable, and the long lines survive shell escaping.
- **assets: version reference screenshots** (#336) — `assets/session_limits.png` and `assets/straeter_light.png` are now versioned alongside the other reference shots used in README drafts and social posts.

## [0.4.1] — 2026-05-14

### Fixed
- **kitty: click-to-focus lands on the right window and tab** (#326) — Three failures in the kitty click-to-focus path, fixed end-to-end. (1) When kitty is launched from a shell whose env contains `TERM_PROGRAM=vscode` (e.g. a VS Code integrated terminal), kitty inherits that value because kitty itself does not set `TERM_PROGRAM` (upstream kitty #4793); the daemon captured the inherited value and the click was routed to VS Code's activator. `ReadLauncherEnv` now overrides `TermProgram` to `"kitty"` whenever `KITTY_WINDOW_ID` is set and process ancestry confirms kitty.app is a parent — same precedence pattern as the existing `VSCODE_PID` / `TERMINAL_EMULATOR` overrides. (2) With multiple kitty processes running, `AppActivator.activate(bundleID: "net.kovidgoyal.kitty")` always picked one — typically the oldest — and a post-`kitten focus-window` re-activate fired *async*, outside the menu-bar click context, racing macOS yield-focus rules and producing the "raises then drops back" symptom. The daemon now whitelists `KITTY_PID`; a new `Launcher.KittyPID` field is plumbed through to the Swift app; `KittyActivator` calls `NSRunningApplication(processIdentifier:).activate(options: [])` synchronously inside the click handler (right kitty instance, no race) and dispatches `kitten @ focus-window` async with no follow-up re-activate. (3) Apple-signed agents like `pi` (and `/bin/zsh`) hide their env from sysctl, so `KITTY_*` env vars never reached their sessions — every click hit bundle fallback. Three new darwin-only helpers in `osutil_darwin.go` derive these fields without reading the agent's env: `kittyAncestryPID` walks `ppid` to find kitty.app, `kittyListenOnFor` probes the canonical `/tmp/kitty-{kitty_pid}` socket, and `kittyWindowIDForPID` shells `kitten @ ls` and finds the window whose `foreground_processes` contain the session PID. `backfillLauncher` was extended so pre-existing sessions get all four kitty fields refreshed on daemon restart (was previously TTY-only). Docs gain a "Terminal hosts → Kitty" section explaining the required `allow_remote_control yes` + `listen_on unix:/tmp/kitty-{kitty_pid}` kitty.conf config — macOS does not support Linux-style abstract sockets so a filesystem path is required.

### Security
- **kitty: uid-check on `/tmp/kitty-{PID}` socket probe** — `/tmp` is world-writable, so `kittyListenOnFor` could be tricked into trusting a pre-planted Unix socket at the canonical path and sending `kitten @ ls` to a hostile listener. `kittyListenOnFor` now stats the candidate socket and skips any whose owner uid doesn't match `os.Getuid()` — kitty binds with its own credentials, so a foreign-owned socket at the canonical path is either stale or hostile. Test coverage in `osutil_darwin_test.go` exercises the current-uid, foreign-uid (root-gated), non-socket, missing-file, and zero-PID branches.

### Changed
- **kitty: cache ancestry walk in `ReadLauncherEnv`** — The kitty-via-vscode `pi` worst-case path was walking the parent-process chain up to three times (each walk shells `ps` up to `maxAncestry` times): once to verify the inherited `TERM_PROGRAM`, once to recover `term_program` from a hardened-env agent, once again to extract kitty's PID. A new `resolveHostFromAncestry` returning `(termProgram, hostPID)` is memoized inside `ReadLauncherEnv` via a closure, so the chain is walked at most once. `resolveTermProgramFromAncestry` and `kittyAncestryPID` become thin wrappers; call-site behavior is unchanged.

### Docs
- **api-reference, contributing: catch v0.4.0 sweep gaps** (#332) — `site/docs/api-reference.html` still referenced `agentCfgs` in the `GET /api/v1/agents` blurb; renamed to `allAgents` to match `cmd/irrlichd/main.go`. `site/docs/contributing.html` adapter-PR checklist still said "Implements the `AgentWatcher` interface"; replaced with the current `Agent()` / `agent.Agent` / `allAgents` contract.

### Distribution
- **Release skill hardening** (#332) — Step 6 checksum recipe now includes `irrlichd-darwin-universal.tar.gz` (`site/install.sh` verifies it on the curl `--daemon-only` path; omitting it shipped a release where the standalone daemon installer failed the integrity check). Step 7b drops `--delete-branch` from `gh pr merge --squash` with an explanation, so the release branch remains addressable post-squash. Step 4b trigger table gains rows for adapter-package edits (flag `AGENTS.md`) and `main.go` slice/wiring renames (flag `api-reference.html` + `contributing.html`) so future Phase-A-style shape changes can't slip past doc sweeps.

## [0.4.0] — 2026-05-14

### Added
- **macOS: per-event notification sound picker** (#253) — Preferences gains a separate row per notification event (ready / waiting / context-pressure) with its own enable toggle, sound picker (Ping / Chime / Funk / Whoosh / Sosumi / None / Speak aloud / Custom), and preview button. Custom audio (`aiff/wav/mp3/m4a/caf`) is imported into `~/Library/Sounds/`, transcoding `mp3`/`m4a` to LPCM-in-CAF via `AVAudioFile` so `UNNotificationSound` will play it. "Speak aloud" routes title+body through `AVSpeechSynthesizer`, pinned to en-US, and exposes three voice variants (Default / Zoe-Premium / Jamie-Premium); if a premium voice isn't installed, the row renders an inline "Install … in System Settings" button that deep-links to Accessibility → Spoken Content. Defaults: all three events enabled; Ready=Funk, Waiting=Ping, Context=Sosumi. Existing preferences preserved on upgrade.

### Fixed
- **Claude Code: don't bounce ready→working on post-turn `away_summary`** (#329) — Claude Code writes a `system/away_summary` recap ~3 minutes after a turn ends. The parser correctly marked it `Skip=true`, but the fswatcher's mtime trigger still ran the full classification pipeline, and the force-bounce in `processActivity` saw the stale `LastEventType` from the prior `turn_done` and flipped the ready session back to working indefinitely. The tailer now surfaces a `NoSubstantiveActivity` signal when a pass consumed new content but produced no state-relevant change (every line `Skip=true`, no `SubagentCompletions`, no `TaskSnapshot`); the detector short-circuits the force-bounce / re-classify path on that signal while still refreshing `LastEvent`, `EventCount`, `UpdatedAt`, and broadcasting so the UI's "last activity" stays current. Regression fixture `17-issue-329-away-summary` reproduces the bug; six other fixtures' same-timestamp `ready→working→ready` flicker pairs disappear post-fix.
- **Claude Code: detect AskUserQuestion / ExitPlanMode via `PreToolUse` hook** (#307) — Claude Code can lag flushing the assistant `tool_use` block to JSONL for minutes after rendering an `AskUserQuestion` / `ExitPlanMode` overlay; the transcript-driven detector never saw the open tool call, so the session sat in `working` while the user stared at the prompt. A `PreToolUse` hook scoped to `AskUserQuestion|ExitPlanMode` fires synchronously when the model emits the tool_use and flips `permissionPending`; the existing `PostToolUse` matcher is widened to include both tools so the same edge clears the flag when the user answers. The hook handler also rejects `PreToolUse` for any tool name outside the allow-list, so a hand-edited matcher covering `Bash` (etc.) can't flip every tool call to `waiting`. Legacy installs are migrated in place by `upgradeStaleHookMatchers`.
- **Codex: treat `<proposed_plan>` as user-blocking like `ExitPlanMode`** (#322) — Codex's Plan Mode ends a turn with a `<proposed_plan>…</proposed_plan>` block — semantically identical to Claude Code's `ExitPlanMode`. The block arrives as plain assistant text, so the classifier never saw an open user-blocking tool and fell through `IsAgentDone()` → `ready`, leaving the dashboard green while the agent was actually blocked on the user. When an assistant message contains a fully-closed `<proposed_plan>…</proposed_plan>` block, the codex parser now synthesizes a virtual `ExitPlanMode` tool-use — same user-blocking path as Claude Code; the existing `ClearToolNames` hook on user messages closes it when the user replies. Detection scans raw content blocks directly because the shared `ExtractAssistantText` helper truncates to the last 200 runes.
- **Daemon: reject zombie sessions with missing cwd** (#321) — A daemon restart within 2 minutes of `claude --resume` against a session whose worktree had been deleted re-admitted the session as a ghost: the transcript-mtime check treated the refreshed mtime as live, PID discovery failed, and the steady-state sweep only cleaned it up ~75s later. Admission now checks cwd existence alongside the stale-transcript guard at both `onNewSession` and `seedAlivePIDs`; a missing cwd directory is unambiguous, since no live process can run in a directory that no longer exists.

### Changed
- **#159 Phase A — Agent declaration replaces `agents.Config`** — The legacy `agents.Config` struct + its five per-adapter `Config()` constructors and four map helpers (`ParserMap`, `PIDDiscoverMap`, `ProcessNameMap`, `MetricsProviderMap`) are removed. Each adapter now exports a single `Agent()` constructor returning the new sealed-sum declaration: `Agent = Identity × Process × Source`, where `Process` is `ExactName | CommandPattern`, `Source` is `FilesUnderRoot | FilesUnderCWD | ProcessOwnedStore`, and `FileParser` (when applicable) is `JSONLineParser | RawLineParser`. The daemon consumes `[]agent.Agent` directly, with per-projection helpers (`Parsers`, `PIDDiscoverers`, `ProcessNames`, `SubagentCounters`, `MetricsProviders`) in `adapters/inbound/agents/maps.go`. The variant-dispatched watcher wiring in `cmd/irrlichd/wiring.go` replaces the per-adapter loop and omits two useless fswatchers (aider rooted at `~/.aider`, opencode rooted at the SQLite directory) that emitted nothing in production. Phase A also lands an M0 contract-test layer (`SessionState` on-disk, 7 `PushMessage` shapes, `GET /api/v1/agents`) to guard the public surface across the remaining phases.
- **#159 Phase A — `Watcher` port replaces `AgentWatcher`; identity carried on the merge pipeline** — The inbound watcher port gains an `Identity()` method and `WithIdentity()` builder; each per-watcher drain goroutine in `SessionDetector.Run()` captures identity once and wraps every event with it, so `agent.Event.Adapter` is removed. The old `AgentWatcher` interface is deleted. `NewSessionDetector` panics at construction when any watcher's `Identity()` is the zero value, so sessions can no longer be bootstrapped with empty `state.Adapter` (previously papered over by a fallback in `onNewSession`). `metrics.New` takes a single `Registry` struct (parsers, subagents, providers, fallback by name) instead of four positional maps.

### Docs
- **`/ir:release` skill — adapt to PR-required `main` + fix tap-publish race** (#306) — `main` is now protected by a "Changes must be made through a pull request" repo rule, so the old skill's `git push origin main --tags` was rejected with `GH013` during the v0.3.13 release. The release flow now stages on a short-lived `release/v$NEW_VERSION` branch, opens a PR with the drafted release notes, squash-merges, hard-resets local `main` to `origin/main`, and tags the merged commit. Step 6.5 now patches the in-repo cask template via `sed` and leaves the sibling tap untouched until Step 8.5, so the external publish can't be poisoned by a pre-existing local commit in the sibling tap that trips `update-cask.sh`'s "nothing to commit" guard.

### Distribution
- All release artifacts as before: signed universal `Irrlicht.app` (DMG + PKG + curl-installer ZIP) plus `irrlichd-darwin-universal.tar.gz` for the `--daemon-only` curl install. Checksums in `checksums.sha256`.

## [0.3.13] — 2026-05-11

### Fixed
- **OpenCode: suppress ghost sessions when no opencode process is live** (#22e10ef) — the OpenCode watcher's startup scan emitted `EventNewSession` for every non-archived row whose `time_updated` fell within `maxAge`, regardless of whether `opencode` was actually running. On every daemon restart, every historical session in the DB became a "live" row in the menu bar with no path that ever removed them. Now gates emission on a live opencode process owning the session's CWD via `processlifecycle.LiveCWDs(processName)`. Sessions in the DB with no live process are tracked (cursor seeded so historical activity isn't back-filled if the process later starts) but not surfaced; a new `emitted` flag enables `EventNewSession` to fire on the dormant→live transition. Also drops the "skip first call" branch in `emitRemovedForArchivedSessions` so pre-startup archives get cleaned up correctly.
- **OpenCode: clean up carryover ghost state on startup** (#fec4a59) — the previous fix gates *new* emissions on a live process, but users upgrading from v0.3.12 whose state directory already contains ghost session JSON files weren't helped: `syscall.Kill` skips `PID=0` and `isStaleTranscript` short-circuits to false for `?session=` paths. Adds a third branch to `isStartupZombie`: `PID=0` sessions whose `TranscriptPath` is DB-backed and whose adapter has a registered process name are deleted iff no live process of that name owns the session's CWD. Safety: only deletes when `liveCWDs` returns a definitive non-nil result; on lookup error or unregistered adapter, the session is kept.

### Changed
- **OpenCode: GC stale cursors, drop dead initialArchiveCleanupWindow** (#ec2fe04) — `gcExpiredCursors` drops cursor entries whose `lastObserved` predates `maxAge` so the cursor map can't grow without bound for users who accumulate many sessions but rarely run the CLI. Tracked separately from `cur.lastTS` so a session whose `time_updated` bumps without new parts isn't wiped prematurely. Reverts the unused first-call cutoff tweak.
- **OpenCode: consolidate DB-backed predicate, cache liveCWDs lookup** (#85f4bb4) — DRYs the "is this path DB-backed?" check (one source of truth in `helpers.go`) and caches `liveCWDs` per adapter inside `CleanupZombies` so M ghost candidates sharing an adapter pay one `pgrep` fork, not M. Tightens the `isStartupZombie` testable surface.
- **Release: keep homebrew tap from silently lagging** (#299) — the tap was stranded at v0.3.8 across four releases because Step 8.5 no-op'd silently when `IRRLICHT_TAP_DIR` was unset. `update-cask.sh` now auto-discovers a sibling `../homebrew-irrlicht` clone before bailing and hard-fails on `--push` without a tap dir instead of exiting 0; the skill's Step 8.5 verifies the published cask version after publish and prints a loud WARNING on mismatch.

### Docs
- **README: supported platforms table** (#301, #302, #303) — adds a Platforms table with CLI access references and links the macOS access cell to the releases page.
- **Landing: mark OpenCode alpha; teach release skill the landing-page grid** (#1c78f83) — `site/index.html` listed OpenCode as `planned` even though the adapter shipped in v0.3.12; the parallel grid on the landing page was missed because the Step 4b sweep only enumerated `site/docs/*.html`. Extends the dynamic enumeration to scan `site/*.html` and adds explicit trigger-table rows for adapter maturity-stage changes and new platforms so future stage promotions can't slip through.
- **README: note codeburn alongside other quota & cost trackers** in the positioning section.

## [0.3.12] — 2026-05-09

### Added
- **OpenCode adapter** (#255) — first agent on the new SQLite-backed monitoring path. OpenCode stores all session data in a single WAL-mode database rather than JSONL files; the adapter ships an fsnotify WAL watcher polling `session`/`part` tables, a parser mapping step-finish / text / tool rows to normalized events, a `MetricsProvider` that bypasses the JSONL tailer for cost + token snapshots, CWD-based PID discovery, parent-child session linking via `parent_id` from the DB, and `EventRemoved` emission on `session.time_archived`. Closes #100.
- **`ir:triage` skill** (#283) — strictly diagnostic GitHub-issue triage skill that scores each issue against a 6-axis readiness rubric (Scope / Specification / Verifiability / Context / Independence / Reversibility) and lands it at `ready-for-agent` or `needs-info` with a one-line justification per label decision. Never invents acceptance criteria or sketches implementation; bulk sweep skips already-triaged issues but explicit `/ir:triage #N` always re-triages and edits the prior comment in place.

### Fixed
- **History bar right-anchors when states overflow `bucketCount`** (#286) — `HistoryBarView`'s anchor math only worked when `states.count <= bucketCount`. After #249 lowered `bucketCount` from 150 → 60, the 150-state test fixture started rendering an all-green bar because `offset` collapsed to 0 and the loop drew the *oldest* states inside the canvas while the newest tail was clipped past the right edge. Now takes `states.suffix(bucketCount)` and recomputes offset against the visible slice.
- **Claude Code: reconcile phantom `in_progress` from `task_reminder` snapshots** (#289) — Claude Code occasionally emits a `TaskUpdate` against a stale taskId and never sends a follow-up `completed`, so the UI hung at `n / total` forever. The tailer now treats the `task_reminder` attachment as authoritative — after the existing TaskDelta loop, any local `in_progress` whose ID is missing from the snapshot is demoted to `completed`, and snapshot status wins on any present-with-divergent-status case. Closes #282.
- **macOS: sync `apiGroups` on local session delete + reset** (#287) — local deletes/resets only updated `sessions` (menu bar) and `sessionMap` and skipped `apiGroups` (list view), so a deleted session lingered in the list until rehydration and a reset row stayed `working` in the list while the menu bar already showed `ready`. Mirrors the WS handler and adds `SessionState.withState(_:)` so all 10 optional fields (children, role, subagents, adapter, launcher, …) survive the round-trip instead of being silently dropped by field-by-field reconstruction.

### Changed
- **Co-locate adapter display name + icons with Go adapters** (#284) — adds `DisplayName` + `IconSVGLight`/`IconSVGDark` to `agents.Config` and a new `GET /api/v1/agents` endpoint serving them. Adapter is now the single source of truth for its own branding; adding a new adapter is a Go-only change. The macOS app and web dashboard look up name and icon from the registry — the five Swift `<adapter>SVG` functions and two switch statements in `SessionState.swift` are gone. Web dashboard renders adapter SVGs via `<img src="data:image/svg+xml;base64,...">` so the browser image-loading sandbox blocks scripts even if the daemon binary is tampered with. `AgentRegistry` is `@MainActor`-isolated for Swift 6 strict-concurrency cleanliness. Closes #260.

### Docs
- **Adapter interfaces documented with exact Go signatures** (#292) — `site/docs/adapters.html` gains an "Adapter Interfaces" section with the actual `agents.Config`, `tailer.TranscriptParser` (plus the optional `RawLineParser`, `IdleFlusher`, `PendingContributor`, `ParserStateProvider` hooks), `agent.PIDDiscoverFunc`, and `agent.Event` / `inbound.AgentWatcher` types, with file paths so readers can jump from doc to source.
- **Release skill sweeps every docs page on each release** (#293) — `/ir:release` Step 4b now enumerates `site/docs/*.html` and top-level READMEs dynamically (rather than from a hardcoded list) and walks each against the release diff so new pages cannot be silently missed.

### CI
- **Coverage workflow surfaces badge update failures** (#281) — validates `GIST_SECRET` / `COVERAGE_GIST_ID` up front, captures the gist `PATCH` response so a non-2xx fails the job with the actual error body instead of dying silently inside `curl -sf … > /dev/null`, and adds connect/max-time + retry settings so transient 5xx and stalled handshakes don't hang the step.

### Tests
- **Replay: refresh stale opencode `baseline-hello` golden** (#285) — golden was committed in #255 with a populated `source_transcript` field that the test zeros before comparison; regenerated via `UPDATE_REPLAY_GOLDENS=1` to bring opencode in line with the other 4 adapters.

## [0.3.11] — 2026-05-02

### Fixed
- **Serve stale LiteLLM cache instead of zeroing all costs** (#275) — when the model-pricing cache was older than 24h, every cost calculation silently fell to zero (and `omitempty` dropped `estimated_cost_usd` from output entirely). Stale pricing is now served to non-daemon callers (replay tool, CLI, tests); `IsCacheStale` keeps its job of driving the daemon's background refresh.
- **Aider: keep turn open across multiple `> Tokens:` lines** (#274) — under `--yes-always`, aider auto-accepts file-add prompts and re-prompts the model within one user turn. The parser now treats `> Tokens:` as end-of-one-model-call (emitting `assistant_message`) and synthesizes the `turn_done` via an idle-flush hook, so sessions don't flip to `ready` mid-turn.
- **Aider: emit turn_done on LLM-layer error** (#273) — when aider prints a `> litellm.BadRequestError: …` blockquote without a `> Tokens:` line, the session no longer hangs in `working` forever.
- **Tailer: drop bufio.Scanner cap so JSONL lines >2 MB don't wedge sessions** (#271) — large transcript lines used to silently stop being processed once they exceeded the default 64 KB scanner buffer.
- **Close 13 Code Scanning alerts** (#266).
- **macOS: use brand off-flame for idle/empty state** (#248).

### Changed
- **Performance: shrink mobile payload, unblock render path** (#272) — image optimization and CSS deferral for the marketing site; meaningful drop in mobile LCP/CLS.
- **Daemon serves dashboard from disk, drops `//go:embed`** (#267) — runtime walk-up search for `platforms/web/index.html` so the dashboard can be hot-edited in dev and shipped as a separate file in production bundles.
- **Session history streams over WebSocket; bit-pack 60-bucket rings** (#249) — replaces polling with live updates and a more compact wire format.
- **Centralize per-adapter transcript extension** (#251).

### Distribution
- **`onboard-agent` covers claudecode/codex multi-turn + interrupted-turn** (#269) — fixture matrix gains coverage for two real-world replay scenarios.

### Docs
- **Maturity-stage rubric and adapter onboarding section** (#264).

### Tests
- **Replay: zero `source_transcript` so goldens are worktree-portable** (#250).

## [0.3.10] — 2026-04-27

### Fixed
- **Sweep zombie sessions on startup** (#242) — Claude Code sessions no longer linger in the menu bar / UI after the underlying `claude` process has exited. The daemon now reaps stale entries on launch.
- **Prune deleted sessions from `apiGroups` synchronously** (#244) — when a session is removed, the overlay now updates immediately instead of showing a stale row until the debounced rehydrate lands. Walks agents, child subagents, and nested groups; drops project groups that become fully empty (gas-town excepted, since it renders even with no rigs).

### Changed
- **Daemon: drop recycled-PID predicate from `CleanupZombies`** — simpler, more reliable startup-cleanup path. Groundwork for #242.

### Tests
- e2e regression test for the startup zombie sweep (#242).
- 5 new `SessionManagerApiGroupsTests` cases covering top-level / child / parent removal, gas-town empty-rigs survival, and unknown-id no-op (#244).

## [0.3.9] — 2026-04-27

### Added
- **Aider adapter** (#220, #224, etc.) — first agent shipped through the new `/ir:onboard-agent` discovery flow. Includes parser, tmux-driven interactive driver, scenario fixtures, and a pinned trailing-`?` waiting-state contract. Aider sessions show alongside Claude Code, Codex, Pi, and Gas Town with the same three-state vocabulary.
- **`/ir:exec` skill** — issue-driven plan generation. Reads a GitHub issue and produces a structured implementation plan to start a fresh worktree.
- **`coverage-viewer` dev webview** (#222) — local web UI for the agent × scenario fixture matrix; shows which lifecycle events each adapter has recorded.
- **`tui` capability + category taxonomy** — adapters can now declare `tui` as a discoverable capability so the canonical scenario matrix can target TUI-style agents.
- **`IRRLICHT_DEMO_MODE=1`** — daemon flag that disables ProcessWatcher and per-adapter AgentWatchers so `tools/seed-demo-sessions` can stage screenshot scenarios without live processes leaking into the dropdown.
- **Process discovery: `CommandLineMatch` + `TranscriptFilename` probes** — wrapper-launched agents (e.g. invoked via `pgrep -f`) and per-CWD agents that write their transcript next to the project are now detected without a kqueue race.
- **Transcript activity emission for CWD-resident transcripts** — processlifecycle now emits `transcript_activity` events for agents whose transcript lives next to the working directory.

### Fixed
- **Tailer survives `SendMessage` tool across `turn_done`** (#81) — Claude Code emits a `turn_done` between the assistant message and a follow-up `SendMessage` tool call; the tailer used to drop the second half. Sessions stay coherent across that boundary now.
- **Mid-paragraph question detection + snippet trim** (#236) — the waiting-state classifier used to require a question at the end of the assistant message. It now picks up questions mid-paragraph and trims the surfaced snippet for the menu bar block.
- **Skip rhetorical Q&A pairs in question detection** — `"Did X happen? Yes."`-style self-answered questions no longer flip a session to waiting.
- **Menu-bar button stays highlighted while panel is open** (#224) — the NSPanel migration in 0.3.8 lost the button-pressed appearance; restored with explicit highlight-on-show / unhighlight-on-close.
- **Tooltips restored after NSPanel migration** (#218) — switched from SwiftUI `.help()` (silently dropped inside NSPanel) to an `NSView`-bridged tooltip modifier.
- **History bars align with Context layout; modes renamed to "Min" with tooltips** (#210).
- **Cost display drops cents at ≥$100** (#214, #215) — `$132.41` was line-breaking the row; now renders `$132`.
- **Stale session ledger files GC'd** (#185) — the per-session ledger directory used to grow without bound; now cleaned alongside session expiry.
- **Claude Code hook errors silenced when daemon is down** (#221) — hooks no longer print noisy connection errors when irrlichd isn't running.
- **Replay byte-identity test excludes bare `events.jsonl`** — the bare events file is regenerated and shouldn't be part of the byte-identity check.
- **Coverage-viewer rejects path-traversal in API + uses `aider.Parser` after stub removal**.

### Changed
- **`/ir:onboard-agent` overhaul** (#199, #200) — moved from a hardcoded scenario list to a `features.json` + `replaydata` layout with 3-subagent discovery, reasoned merge, and cross-agent feature widening. Adds Codex + Pi drivers and scenario columns; gastown gets its own orchestrator scenario axis. Onboarding aider through this flow validated the design end-to-end.
- **Canonical scenario × adapter fixture matrix** (#228, #231) — covers the 7 actionable scenario × adapter cells plus `agent-question-pending` for claudecode/codex/pi. Adds `drive-pi-interactive.sh` and two pi script-based fixtures.
- **Dev scripts consolidated under `tools/`** — standalone tooling (HTTP viewers, fixture generators, homebrew-tap helper) now lives in top-level `tools/` rather than `core/cmd/`.
- **`tools/homebrew-tap/update-cask.sh` simplified** — single source of truth for cask updates; the in-repo template and external tap repo are bumped from one script.
- **Aider parser**: single regex match per line; documented interface contract.
- **e2e tests for processlifecycle crash, concurrent sessions, fswatcher** (#205) — extracts `IsCanonicalState` and `assertWatchersExited` helpers.

### Distribution
- **Homebrew cask via own tap** (#187) — `brew tap ingo-eichhorst/irrlicht && brew install --cask irrlicht` now resolves to the latest release. The cask is auto-bumped on each release via `tools/homebrew-tap/update-cask.sh`.

### Site
- **Landing page rewrite** — restructured around a "first 30 seconds" pain → state → install flow, with stage-tag legend, install stats strip, and expanded "why" section. New menu-bar explainer screenshot and dark-forest backdrop.
- **README** restaged for first-30-seconds skim, adapters tagged by stage, explainer image promoted to hero banner.
- **Design system reference** added under `tools/irrlicht-design-system/`.

## [0.3.8] — 2026-04-24

### Added
- **Menu bar rewrite: NSStatusItem + NSPanel** (#196) — replaces SwiftUI's `MenuBarExtra(.window)` with a hand-rolled `NSStatusItem` + `NSPanel` so content changes and panel resize land in the same runloop tick. Eliminates the one-frame background flash when a group is collapsed or expanded, and keeps the panel top pinned to the status item while height grows downward. Panel opens rightward from the icon with 10 pt continuous-curve rounded corners; screen-edge clamp + notch fallback cover narrow right-edge displays.
- **SessionListView column rebalance** (#196) — panel 350 → 380 pt, context bar 80 → 100 pt, cost column 40 → 36 pt; branch column shrinks to 44 pt when a subagent badge is present so the context bar's x-position stays constant across rows. `FlowLayout.placeSubviews` is now a two-pass layout so the 7 pt task-progress circles align with the taller "done/total" label.

### Fixed
- **Settings overlay background no longer transparent** — the `NSStatusItem` + `NSPanel` rewrite (#196) intentionally uses a transparent panel so the hosting controller's corner-radius clip can draw the rounded edges, which meant every SwiftUI branch had to paint its own background. `SessionListView` did (`windowBackgroundColor`), but the Settings pane didn't — the desktop wallpaper bled through. `SettingsView` now paints the same `windowBackgroundColor`, and a new `SettingsViewTests` pixel-opacity assertion samples the four corners + center to catch any future regression.
- **"…" overflow indicator beyond 5 menu-bar groups** (#193) — when more than five project groups are active, the menu bar icon shows a trailing "…" so you know the list is truncated rather than silently dropping the extras.
- **Replay harness mirrors daemon parent-hold, permission-pending, and orphan promotion** (#198) — the sidecar-driven replay was skipping three pieces of daemon logic (parent-child hold when subagents are active, permission-pending overlay from PermissionRequest/PostToolUse hooks, and stale-sweep promotion of children whose transcripts go quiet). Extended-check now passes on the subagent and permission-hook fixtures without regenerating their sidecars.

### Changed
- **Core ARS composite 8.0 → 8.2** (#195) — large internal refactor that splits `session_detector.go` into `_activity`/`_helpers`/`_lifecycle`/`_subagent` files, splits `cmd/replay/main.go` into `lifecycle`/`metrics`/`replay_sidecar`/`replay_transcript`/`extended_check`/`types`/`fixtures_test`, and factors `cmd/irrlichd/main.go` request handlers into `handlers.go`. Behavior unchanged; smaller files make each concern easier to locate and test.
- **Unified agent registration via `agents.Config`** (#199) — adding a new agent adapter previously required edits in three disconnected places (metrics `parserFor`, `main.go` `pidDiscovers` map, each adapter's `New()`). Now: one `Config()` constructor per adapter + one line in `main.go`'s `agentCfgs` slice. `PIDDiscoverFunc` moved to `domain/agent/` so `Config` can reference it without violating hexagonal layering. Metrics adapter inverted to accept its parser map from the caller (outbound no longer imports inbound).
- **Shared constants between daemon and replay** — `HookPermissionRequest`/`PostToolUse`/`PostToolUseFailure` in the claudecode adapter, exported `services.SubagentQuietWindow`, and `services.ForceReadyToWorkingReason` — so hook names, the 30 s stale-sweep window, and the force-ready-to-working reason string can't drift between the live classifier and the replay.

### Developer tooling
- **`/ir:onboard-agent` skill** (#199) — produces a canonical scenario × adapter fixture matrix. Scenarios are defined once, agent-agnostically, with a `requires: [capability]` list; adapters declare `Capabilities`, and matrix cells fall out automatically. Unifies the refresh, bootstrap, and new-agent-onboarding workflows behind a single driver.
- **`/ir:agent-landscape` hardened against hallucinations** (#191) — every agent in the landscape report is now verified against the GitHub API before publishing, and the skill refuses to emit entries it can't resolve.

### Site
- **Landing page: Terminals & IDEs column dropped** (#192) — the click-to-focus host list grew past what fit cleanly in the features grid; the column has been removed in favor of a single "works with your terminal" sentence.



### Added
- **Agent history bar with 1s/10s/60s granularity** — server-side pre-aggregates per-session state buckets (`working`/`waiting`/`ready`) under `/api/v1/sessions/history`, so clients can plot state timelines without bloating the WebSocket envelope. A single cycling mode button in the menubar lets you switch between context display and the three history granularities.
- **History persistence across daemon restarts** — history buffers are saved to `~/.local/share/irrlicht/history.json` every 60s and on shutdown, so the timeline survives a restart instead of resetting to empty.
- **Waiting-state question block in the session row** — when a session goes to `waiting`, the menubar row now shows the last assistant question (or the AskUserQuestion text) in an orange block beneath the row so you can see what's being asked without clicking in.
- **Claude Code task list progress** — `TaskCreate` / `TaskUpdate` tool calls are parsed and surfaced as a progress dot strip on the session card (purple outline for pending, purple filled for in-progress, green filled for completed) with a live "N/M" count.
- **Click-to-focus across 17 terminal/IDE hosts** — extending v0.3.6's launcher work, the click-through now covers Zed, Rio, Tabby, WaveTerm, Alacritty, Nova, cmux, Kitty (socket-based) and the JetBrains family in addition to iTerm2/Terminal.app/VSCode.
- **Web UI timeline seeded from persisted daemon history** — on page load the dashboard pulls `/api/v1/sessions/history?granularity=1` and paints the last 60 s immediately instead of starting empty and waiting for live ticks.

### Fixed
- **Menu-bar rows stop updating context/cost mid-session** — the Swift app's incremental WS→`apiGroups` patch path silently dropped updates whose session id wasn't in the hydration-snapshot `groupedSessionIds` set, and never walked `agent.children`, so child/subagent rows only refreshed every 30 s. Now `collectSessionIds` includes children, `patchGroup` patches children in place (and reattaches them when the parent is replaced, since WS payloads don't carry `children`), and a guard miss schedules a debounced rehydration instead of silently dropping. Covered by `SessionManagerApiGroupsTests`.
- **Accurate per-model cost estimation across all adapters and restarts** — the cost tracker now handles usage maps consistently for Claude Code, Codex, and the pi adapter, and survives daemon restarts without double-counting.
- **Offline-at-startup: LiteLLM capacity fetch retries with backoff** — the capacity table used for context-window classification no longer stays empty when the laptop is offline at daemon boot.
- **History timeline ticks flow right→left** — new ticks land in the rightmost bucket and older ones shift left as time passes; previously partial-fill bars grew left→right until they hit the cap. Applies to both the Swift `HistoryBarView` and the web dashboard canvas.
- **Waiting-state detection survives long assistant messages** — `ExtractAssistantText` now keeps the tail of long messages (with a leading ellipsis) so a question-mark at the end still trips the waiting classifier. `AskUserQuestion` tool calls with no text block now fall back to `questions[0].question`.
- **Menubar popover: dynamic height + collapse state survives apiGroups updates** — a single ScrollView with `.fixedSize(vertical:)` lets the popover size to content up to 560 pt; collapse state is lifted onto `SessionManager.collapsedGroupNames` so it persists across session-list refreshes.
- **Tasks: state resets on transcript rotation, stable across schema bump** — the in-memory task list is cleared on file rotation, and the ledger schema is bumped to v2 to force a re-scan so task history is consistent.
- **Menubar tooltips work inside MenuBarExtra panels** — switched from `.help()` (which silently drops inside MenuBarExtra) to an `NSView`-bridged `.tooltip(...)` modifier.
- **Launcher: ProcessRunner calls dispatched off the main thread** — focus/open operations no longer stall the UI.
- **Launcher: fullscreen Space handling** — correctly raises windows that live on a fullscreen Space.
- **Swift: `Task` model renamed to `SessionTask`** so it stops shadowing Swift's built-in concurrency `Task`.

### Changed
- **Parsers split per-adapter** — format-specific transcript parsers (Claude Code `AskUserQuestion`, `TaskCreate`/`Update`) live under the agent adapter packages instead of the shared tailer.
- Cost tracker usage-map extraction and ledger hot-path simplified; history granularity parsing cleaned up; `$0` cost toggle stays visible so the timeframe cycle button remains reachable.
- Task parsing switch flattened; status constants lifted to one place.

### Tests
- History persistence round-trip (save/load/missing-file/corrupt-file/version-mismatch) on `HistoryTracker`.
- `AskUserQuestion` text fallback (short message) and long-text tail storage on the Claude Code parser.
- Integration test for `GET /api/v1/sessions/history` (response shape + bad-granularity 400).
- `SessionMetrics.formattedCost` two-decimal regression (`$12.50`, `$105.00`).
- New `SessionRowView` snapshot suite — waiting-question block and ContextBar token-count label; `NSHostingView.appearance` pinned to `.darkAqua` so snapshots are deterministic regardless of the tester's system appearance.

## [0.3.6] — 2026-04-19

### Added
- Jump to the launching terminal or IDE on session click (#170) — clicking
  a session row (or a delivered desktop notification) now brings the
  originating iTerm2 tab, Terminal.app window, or AXTitle-matched editor
  to the front. Host resolution walks the session's ppid chain; iTerm2
  sessions are matched by UUID, Terminal tabs by tty, and generic apps by
  scoring window titles against the session CWD's deepest ancestor
  segment. Daemon captures the launcher env on first PID assignment
  (`$TERM_PROGRAM`, `$ITERM_SESSION_ID`, tty) so the lookup works even
  after the agent has been running for hours.

### Fixed
- `claude-code`: gate the PID negative filter on transcript mtime (#169)
  — after `/clear`, Claude leaves `~/.claude/sessions/<pid>.json`
  pointing at the old session for up to two minutes. The detector no
  longer holds onto the dead session; once the new transcript's mtime
  exceeds the stale metadata, the PID is reassigned and the old session
  is cleaned up immediately.
- Web UI: render sessions on initial load and drop the dead gastown
  endpoint (#167) — the initial-load handler now reads the bare-array
  response from `GET /api/v1/sessions` (previously it expected a
  `groups`/`orchestrator` wrapper, so the dashboard stayed empty until
  the 30s rehydrator or a WebSocket delta arrived). Also removes three
  stale references to the removed `/api/v1/orchestrators/gastown`
  endpoint.
- macOS: restore project-group reorder chevrons (#172) — the up/down
  chevrons in top-level project group headers came back; ordering is
  derived from `apiGroups` directly so the UI state stays in sync with
  persisted order.
- CLI: `irrlicht-ls` now `go run`s from the repo root via `--workspace`
  so the command works from any subdirectory (#175, carried forward from
  v0.3.5 mid-release).

### Changed
- macOS Launcher refactored into per-host activators behind a
  `HostActivator` protocol — `iTerm`, `Terminal.app`, and an
  `AXTitleMatchActivator` for generic apps each live in their own file.
  Window raising goes through the Accessibility API to raise a *specific*
  window rather than the frontmost one.
- Web UI initial-load path dropped a dead orchestrator assignment and a
  redundant array guard now that `/api/v1/sessions` returns an array
  directly.

### Tests
- End-to-end regression for #169: drives the real
  `claudecode.DiscoverPID` with a stale `~/.claude/sessions/<pid>.json`
  and asserts the full pipeline cleans up the old session inside the
  retry window.
- Snapshot tests for the project-group reorder chevrons; developer
  defaults are restored after the snapshot run.

### Distribution / Dev
- Persistent self-signed `"Irrlicht Dev"` identity — `ir:test-mac` now
  signs dev builds with a stable designated requirement so Accessibility
  and Automation grants survive rebuilds. Run
  `scripts/dev-sign-setup.sh` once to install it.

## [0.3.5] — 2026-04-19

### Added
- Per-group cost display with switchable time frames — project group headers
  now surface day / week / month / year cost totals via a timeframe toggle
  instead of a single hard-coded window (#83, #162).
- `curl | sh` installer at `irrlicht.io/install.sh` — one-line install pulls
  the latest release zip, verifies the sha256, and registers the app with
  LaunchServices. Rerunning removes any previous install cleanly.
- Raw tab in the web UI for inspecting the `/api/v1/sessions` JSON payload
  live.

### Changed
- Capacity data: LiteLLM is now the single source of truth for model
  context windows and pricing. The hand-maintained
  `core/pkg/capacity/model-capacity.json` table is removed; lookups go
  through a process-wide singleton that hot-reloads the LiteLLM cache
  when it's refreshed, so the daemon no longer needs a restart to see
  a new model. Fixes the 200K/1M flip on Claude Opus 4.7 and enables
  1M context for Sonnet 4.6 (#165).

### Fixed
- macOS: state-transition notifications only fire on `working → waiting`
  and `working → ready`. Previously a `waiting → ready` transition also
  fired a redundant "ready" notification (#161).
- Detector: sessions that ended on a user-blocking tool whose start was
  collapsed out of the transcript now get a synthetic `waiting` emitted
  so they don't linger as `working` forever (#150, #160).
- Replay: sidecar timelines now split at `process_exited` boundaries so
  `/continue` sessions with multiple process lifetimes don't report
  spurious extra transitions (#144, #163).
- Detector: subagents stop getting stuck when their parent session emits a
  task-notification (#134, #156).
- Installer: preserves extended attributes and registers with LaunchServices
  so the first launch isn't quarantined (#158).
- Security: `irrlichd` now binds to localhost only and rejects cross-origin
  WebSocket upgrades (#94, #155).
- Site: `curl | sh` install command wraps on narrow screens; hero spacing
  cleaned up.
- Tests: three stale `SessionManagerTests` unit tests updated to match
  the current `SessionState` decoder and the abbreviated
  `RelativeDateTimeFormatter` behavior (#166).

### Distribution / CI
- ARS badge workflow pinned to v0.0.9; `GOPROXY=direct` no longer required.
- `ir:release` skill guards against stale Swift binaries and missing SwiftPM
  resource bundles — the two root causes of the broken v0.3.4 bundle.

## [0.3.4] — 2026-04-14

### Added
- Gas Town full role support with recursive group nesting — first-class role
  registry surfaces all roles (mayor, deacon, witness, refinery, polecat,
  scribe, etc.) instead of treating them as ad-hoc strings, and codebase/rig
  groups can nest recursively for richer worker hierarchies (#154).
- Desktop notifications on macOS state transitions — system notifications
  fire when sessions transition into `waiting` or `ready`, with a Settings
  toggle to opt out (#147).
- Permission-pending state surfaced via Claude Code hooks — the daemon now
  consumes `PreToolUse` / `Notification` hooks to detect modal permission
  prompts directly, instead of inferring them from transcript heuristics
  (#108).
- Landscape page: 3-month growth trend lines, head-to-head comparison page,
  and alternative agent metrics for visitors evaluating the space.

### Fixed
- Push: broadcast buffer increased so bursty session updates no longer drop
  `waiting` transitions before clients can drain them (#152).
- Tailer: user-blocking tools (Bash, AskUserQuestion, …) are preserved
  across the `turn_done` sweep so an in-flight permission prompt is not
  cleared when the assistant briefly stops streaming (#148).
- Daemon: fswatcher event drops that occasionally missed user-blocking
  tool starts have been eliminated by switching to a non-blocking event
  pump (#143).
- macOS dev workflow: `ir:test-mac` now builds a real `.app` bundle and the
  bundle identifier was migrated to `io.irrlicht.app`, so dev and
  release builds no longer share state (#149).
- macOS: corrected dev fallback path for the bundled `irrlichd` binary so
  the menu bar app finds the daemon when running outside an installed
  bundle.
- Skill: `ir:test-mac` builds from the active worktree when invoked from
  one, instead of always rebuilding from the main checkout.

### Changed
- `replay-session` and `replay-lifecycle` consolidated into a single
  `replay` tool with subcommands, removing duplicated transcript-loading
  code and giving the harness one entry point (#141).

### Docs
- README problem section tightened to lead with the concrete user pain
  rather than the architecture.
- `CHANGELOG.md` added at the repo root and wired into the `ir:release`
  skill so every release updates it.

## [0.3.3] — 2026-04-11

### Added
- Cost display toggle in the macOS menu bar, off by default (#130).
- Full session lifecycle recording & replay — `ir:test-mac` writes a sidecar
  of presession/session/tail events; `replay` replays it byte-identically
  against the production tailer + classifier and fails on drift (#107, #138).
- Curated subagent fixtures, including an 11-background-agent transcript, so
  parent/child tracking regressions are caught offline.
- Tailer open-tool tracking replaced FIFO with an id-keyed map, removing
  ordering assumptions that broke under parallel tool calls (#117).

### Fixed
- Subagent count unified at the adapter level — in-process and file-based
  counts are reconciled inside the adapter so the daemon sees one authoritative
  value, eliminating impossible `count=0 / names=[...]` states (#132).
- Subagent quiet window bumped to 30s so long tool-call gaps no longer mark
  children idle prematurely.
- Orphaned subagents are fast-forwarded to `ready` when the parent turn ends,
  instead of hanging in `working`.
- Fast-forward path guarded so subagents whose transcripts are still being
  written aren't killed mid-stream.
- Parent is re-classified immediately when the liveness sweep removes its
  last child.
- FS watcher recursively observes newly-created subtrees so new project/session
  directories don't require a daemon restart.

### Docs
- README rewritten around real user pain and the competitive landscape.
- GitHub community health files added: `CODE_OF_CONDUCT.md`, `CONTRIBUTING.md`,
  `SECURITY.md`, issue and PR templates.

## [0.3.2] — 2026-04-07

### Fixed — Claude Code session state flicker (#102)
Four distinct bugs caused long-running Claude Code sessions to bounce between
`working`, `waiting`, and `ready`. All fixed:

- Stale-tool timer disabled for Claude Code — the 15s heuristic tripped on
  every multi-second Bash invocation. Permission-pending modals and long Bash
  are indistinguishable in the JSONL stream, so the false-positive rate
  swamped the signal. Claude Code now matches Pi's behaviour.
- Tailer open-tool tracking collapsed to a single source of truth. Parallel
  integer counters and a name slice could desync on orphan `tool_result`
  events (from `--continue` resumes or compact replays), producing impossible
  `has_open=false / open_tool_names=[Bash]` states that fooled the classifier.
  Now derived solely from the name slice.
- ESC interrupts distinguished from benign tool errors. The cancellation rule
  fired on any `tool_result.is_error=true` (grep misses, failed builds). A new
  `LastWasUserInterrupt` signal only fires on the literal
  `[Request interrupted by user` marker.
- `stop_reason` allow-list — only `null` is treated as intermediate streaming;
  `max_tokens` and `pause_turn` no longer trip `IsAgentDone()` mid-turn.
  Unknown future values default to "assume streaming".

### Fixed
- OpenCode agent registry corrected to `anomalyco/opencode`, marked as planned.
- Empty-state copy updated from "Claude Code" to the generic "coding agent".

### Added — Testing infrastructure
- Offline replay harness `core/cmd/replay` — any Claude Code, Codex,
  or Pi transcript runs through the production tailer + classifier in virtual
  time. A 500-hour session replays in under a second; every transition is
  logged with reason, metric snapshot, and trigger cause.
- Regression fixtures under `testdata/replay/<adapter>/` — four Claude Code,
  one Codex, one Pi — all post-fix flicker-clean.
- Local session scanner `scripts/find-flicker-sessions.sh` ranks transcripts
  across `~/.claude/projects`, `~/.codex/sessions`, and `~/.pi/agent/sessions`
  by flicker count for harvesting new regressions.

### Docs
- README updated: cost tracking, subagent visibility, corrected state detection.
- State machine cancellation section rewritten around `LastWasUserInterrupt`.
- API reference session metrics schema updated
  (`last_tool_result_was_error` removed, `last_was_user_interrupt` added).

## [0.3.1] — 2026-04-06

### Added
- Dynamic model capacity from LiteLLM — context window sizes and pricing are
  fetched from the LiteLLM API at daemon startup, replacing hardcoded fallbacks.
- Token usage metrics surfaced in debug mode for all models; percentage kept
  next to the context bar.
- Reorderable project groups in the macOS popup and menu bar.

### Changed
- Client-side session expiry setting removed — expiry is handled entirely by
  the daemon, simplifying macOS app settings.
- Stale-tool waiting is now adapter-driven rather than globally configured.

### Fixed
- Session state flicker between tool calls — the first streaming chunk of each
  new assistant message (`stop_reason=null`, new message ID) was misclassified
  as a final message, triggering false working→ready→working transitions.
- Stale-tool timeout raised from 5s to 15s to reduce false waiting transitions
  during long-running builds.
- Codex gpt-5.3 context window mapping corrected to 256K.
- Large appended transcript lines no longer skip events.
- Wrapped Codex transcript schema parsed correctly.
- Pi compaction events treated as activity for working-state detection.
- Subagent tool tracking and debug row display preserved correctly.
- False ready state during tool calls and subagent work prevented.

### Site
- Agent landscape page added with 63 tracked agents, 3-month trends, deny list.

## [0.3.0] — 2026-04-05

### Added
- Permission-pending detection — sessions with non-blocking tool calls awaiting
  user approval transition to `waiting` after a 5-second stale-tool timeout.
- Last-question display — when an agent asks a question and enters waiting
  state, the question text is captured and exposed via the API.
- Session state dots in the macOS menu bar and popover headers for at-a-glance
  status per session.
- Gas Town educational UI — role hierarchy visualization and active tool
  display for Gas Town orchestrator sessions.
- Web dashboard redesign with compact rows, DOM reconciliation for flicker-free
  updates, and a timeline heatmap.
- Adapter-specific PID lifecycle for Codex and Pi sessions.
- `ir:agent-releases` skill — tracks upstream coding agent releases and reports
  changes that impact irrlicht monitoring.

### Changed — Architecture
- Per-adapter transcript parsers — each agent adapter (Claude Code, Codex, Pi)
  now owns its own transcript parser instead of sharing a single parser,
  enabling format-specific handling and cleaner separation.

### Fixed
- PID assignment race condition — serialized PID assignment with state
  transitions so concurrent sessions can't claim the same process.
- Orphan session cleanup after `/clear`.
- Stuck `working` state from local command events (shell escapes).
- Daemon performance degradation when monitoring many concurrent sessions.
- Git root resolution for deleted worktree directories.
- Pi nested message parsing for `role`/`stopReason`/`content` fields.
- Pi PID discovery via command-line pattern matching.
- `assistant` included in `IsAgentDone` fallback for turn detection.

### Site
- Refined hero section — removed glow, shortened copy, cleaned up labels.
- Added counter.dev analytics.

## [0.2.4] — 2026-04-04

### Fixed
- Ready sessions are preserved while their Claude Code process is still alive,
  preventing false cleanup during idle periods.

### Added — Branding
- Will-o'-the-wisp macOS app icon.
- Will-o'-the-wisp SVG/PNG favicons across the landing page and documentation.
- SEO metadata (Open Graph, Twitter Card, canonical URL) on all site pages.

### Added — Distribution
- `ir:release` skill — automated release pipeline covering DMG, PKG, universal
  binary builds, changelog updates, and GitHub release creation.
- Branded DMG background asset for the installer experience.

### Docs
- `CLAUDE.md` development guide with project conventions, build commands, and
  architecture overview.
- `.gitignore` updated for stray build artifacts.

## [0.2.3] — 2026-04-04

### Added — Subagent lifecycle
- Subagent sessions detected and tracked — background and foreground subagents
  appear as child sessions linked to their parent, with real-time state updates
  across the daemon, CLI, and macOS app.
- Purple badge on the parent session row displays a live count of working
  subagents.
- Automatic cleanup — child sessions are removed when they finish (ready),
  when their parent session ends, or when their transcript goes stale.
- Cascade deletion — when a parent process exits, all child sessions are
  cleaned up in one sweep.

### Added — Hierarchical dashboard API
- Unified `GET /api/v1/sessions` response — sessions grouped into
  Orchestrator → Group → Agent → Children hierarchy, with `SubagentSummary`
  tracking total, working, waiting, and ready counts.

### Added — Reliability & multi-instance
- PID discovery retry with backoff (500ms, 1s, 2s) plus a CWD-based fallback,
  so sessions link to their process even when the transcript file isn't
  immediately open.
- Correct session assignment with multiple instances — running two Claude Code
  sessions in the same repo no longer causes one to steal the other's PID.
- No false `waiting` state during tool execution — only truly user-blocking
  tools (`AskUserQuestion`, `ExitPlanMode`) trigger waiting; Bash, Read, and
  Agent correctly show as working.

### Added — macOS app
- Custom purple will-o'-the-wisp flame icon.
- Debug mode — set `IRRLICHT_DEBUG=1` for verbose logging.
- Dev daemon support — the app connects to an already-running development
  daemon instead of spawning its own.
- Clean shutdown — `DaemonManager` properly terminates the embedded daemon on
  quit.
- Daemon version displayed in the app's settings area.
- WebSocket keepalive with periodic pings and auto-reconnect on failure.

### Changed — Architecture
- `SessionDetector` split into focused collaborators: `StateClassifier` (pure
  state transitions), `MetadataEnricher` (git/metrics), and `PIDManager`
  (process lifecycle). Each is independently testable.
- Process scanner and process watcher merged into a single `processlifecycle`
  adapter.

### CLI
- `irrlicht-ls`: `--format json`, `--id` prefix filtering, subagent hierarchy
  with indented child sessions and agent count badges.

### Distribution
- Branded DMG installer — dark-themed drag-to-install window with Irrlicht
  corporate identity, purple wisp glow, and dot grid pattern.
- Ad-hoc code signing with resolved `Info.plist` fixes the
  "damaged or incomplete" error on macOS.
- Ships as `.dmg`, `.pkg`, and standalone `irrlichd-darwin-universal`.

### Docs
- Will-o'-the-wisp favicon (SVG + PNG + ICO) across the landing page and all
  14 docs pages.
- Changelog, API reference (`DashboardResponse` + `SubagentSummary` schemas),
  session detection (subagent lifecycle), architecture (modular collaborators),
  and CLI tools pages all updated.

## [0.2.2] — 2026-04-04

### Added
- Embedded daemon in app bundle — `Irrlicht.app` is now a single artifact
  containing both the SwiftUI menu bar UI and the Go daemon. No separate
  services or LaunchAgents needed.
- `DaemonManager` — automatically spawns, monitors, and restarts the embedded
  daemon with exponential backoff.
- Session tooltips in the menu bar popover for extra context on hover.

### Fixed
- Sessions are removed immediately when their agent process exits, instead of
  lingering as `ready`.
- Stale transcript files from previous runs are no longer picked up as new
  sessions on startup.
- Old session deleted when `/clear` reuses the same PID, preventing duplicates.
- Daemon's own PID filtered from `lsof` so it no longer tracks itself as a
  session.
- Ready-session TTL cleanup — idle ready sessions auto-delete after 30 minutes
  (configurable in app settings).
- UI: horizontal settings/quit button layout with hover states, improved
  session group label sizing and centering.

### Site & docs
- Dark forest hero background with floating wisp animation.
- Project names and signal patterns rendered in hero dots.
- Responsive layout fixes for small screens.
- Landing page and documentation links added to README.
- Troubleshooting docs updated for the new session cleanup behaviour.

### Distribution
- DMG included alongside the existing PKG installer.

## [0.2.1] — 2026-04-03

### Fixed
- Session persistence — sessions with transcripts survive daemon restarts
  (kept as `ready` instead of deleted).
- Subagent sessions linked to parents via transcript path and shown as a
  count badge.
- MCP tool detection — browser automation and other `mcp__*` tools no longer
  flip state to waiting.
- ESC cancellation correctly detected from both working and waiting states
  using `is_error` on tool results.
- Worktree awareness — project name resolved through `git-common-dir`,
  `worktree-` prefix stripped from branches, CWD changes tracked mid-session.

### Added
- Codex support — recursive directory watching, model detection from config,
  token estimation with cost calculation.
- UI: state icons (hammer/hourglass/checkmark), combined cost per project
  group, context-pressure coloring on project names.

## [0.2.0] — 2026-04-03

### Added
- Codex adapter support — recursive directory watching, transcript parsing,
  model/token extraction for OpenAI Codex sessions.
- Cost estimation — per-model pricing data with estimated session cost
  displayed per-session and per-project group.
- Git worktree awareness — resolves main repo root, strips worktree branch
  prefixes, tail-reads transcripts for latest CWD.
- UI: dark-mode Codex icon, context-pressure coloring on project names.

### Distribution
- First bundled macOS installer `Irrlicht-0.2.0-mac-installer.pkg` containing
  the daemon, menu bar app, and auto-start LaunchAgent.

[Unreleased]: https://github.com/ingo-eichhorst/Irrlicht/compare/v0.6.13...HEAD
[0.6.13]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.13
[0.6.12]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.12
[0.6.11]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.11
[0.6.10]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.10
[0.6.9]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.9
[0.6.8]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.8
[0.6.7]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.7
[0.6.6]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.6
[0.6.5]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.5
[0.6.4]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.4
[0.6.3]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.3
[0.6.2]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.2
[0.6.1]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.1
[0.6.0]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.6.0
[0.5.10]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.10
[0.5.9]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.9
[0.5.8]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.8
[0.5.7]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.7
[0.5.6]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.6
[0.5.5]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.5
[0.5.4]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.4
[0.5.3]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.3
[0.5.2]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.2
[0.5.1]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.1
[0.5.0]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.5.0
[0.4.8]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.4.8
[0.4.7]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.4.7
[0.4.6]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.4.6
[0.4.5]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.4.5
[0.4.4]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.4.4
[0.4.3]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.4.3
[0.4.2]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.4.2
[0.4.1]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.4.1
[0.4.0]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.4.0
[0.3.13]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.13
[0.3.12]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.12
[0.3.11]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.11
[0.3.10]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.10
[0.3.9]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.9
[0.3.8]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.8
[0.3.7]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.7
[0.3.6]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.6
[0.3.5]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.5
[0.3.4]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.4
[0.3.3]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.3
[0.3.2]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.2
[0.3.1]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.1
[0.3.0]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.3.0
[0.2.4]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.2.4
[0.2.3]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.2.3
[0.2.2]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.2.2
[0.2.1]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.2.1
[0.2.0]: https://github.com/ingo-eichhorst/Irrlicht/releases/tag/v0.2.0
