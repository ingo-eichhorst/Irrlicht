# Security risk assessment

| | |
|---|---|
| Product | Irrlicht after release 0.6.11: the code at the commit that last changed this file |
| Reviewed | 2026-12-23, updated on 2026-12-24 |
| Next review | by 2027-12-23, or earlier after one of the [triggers](#next-review) below |
| Method | Reading the code and its tests. Likelihood and impact are judgments, not measurements. |
| Drafted by | An AI coding agent. The maintainer accepts it by merging it. |

Paths are from the repository root. Line numbers are those of the commit that
last changed this file; if one has moved since, search for the name next to it.
A test named here pins the statement it stands beside. A statement marked
**Intended** is a plan and nothing enforces it.

Weaknesses that are known but not fixed yet are not described here.
[SECURITY.md](../../SECURITY.md) asks for private reports, and that applies to
our own findings too. This document therefore never says that no open finding
exists.

Related documents: [secure defaults](secure-defaults.md),
[security logging](security-logging.md), [advisories](advisories.md).

## Product and intended use

Irrlicht shows one person what the coding agents on their own computer are
doing. It is free and open source and has no user accounts. Session data leaves
the machine only when the user turns on publishing to a relay, which they run
themselves ([SECURITY.md](../../SECURITY.md), "Threat model, briefly"). The usage
history then goes along, unless it is turned off.

| Part | What it does | Where |
|---|---|---|
| Daemon `irrlichd` | Reads agent transcripts and process data, serves state over HTTP and WebSocket | `core/cmd/irrlichd` |
| macOS app | Menu bar display and settings; starts the daemon; updates itself | `platforms/macos` |
| Command-line tools | `irrlicht-ls` lists sessions, `irrlicht-focus` brings one to the front | `core/cmd/irrlicht-ls`, `core/cmd/irrlicht-focus` |
| Web dashboard | The same state in a browser, and as an installable phone page | `platforms/web` |
| Relay `irrlichtrelay` | Optional, run by the user: collects several daemons and sends phone notifications | `core/cmd/irrlichtrelay` |
| VS Code extension | Shows the dashboard and frames agent terminals | `platforms/vscode` |
| Claude Code panel | Shows sessions inside Claude Code | `platforms/claude-code` |
| Herdr mod | Shows sessions inside Herdr | `platforms/herdr` |

Not intended: monitoring other people, running the daemon for several users of
one machine, or making the daemon reachable from the internet.

## Assets

| ID | Asset | Why it matters |
|---|---|---|
| A1 | Agent transcripts | They hold prompts, source code and whatever the agent printed, which can include secrets. |
| A2 | Session and account metadata | Project paths, models, cost, account id, plan type, how full each usage limit was, and the plan price the user entered. If the user turned it on, also the record of which files, hosts, databases and secrets each session used. |
| A3 | Provider credentials | The Muse OAuth token, and the Z.ai, MiniMax, Kimi, DeepSeek or OpenRouter key, and the GitHub login the GitHub CLI stores, read to fetch a quota or balance reading. |
| A4 | Browser session cookies | The Mistral console cookies, and the Chrome Safe Storage key that decrypts them. |
| A5 | Relay secrets | Bearer tokens, the Web Push signing key, push subscriptions, one-time codes. |
| A6 | Agent configuration files | Irrlicht writes hook entries into them. A wrong write can break an agent or change what it runs. |
| A7 | Consent state | `permissions.json` decides what the daemon may read or change. |
| A8 | Release keys and accounts | The Developer ID certificate, the Sparkle signing key, the GitHub account and the domain. Whoever holds them can ship code to every user. |

## Trust boundaries

1. **Agent to daemon.** Transcripts, hook bodies and agent databases contain
   text that a model, a web page or a repository wrote. The daemon treats them
   as untrusted input.
2. **Local programs to daemon.** The API on `127.0.0.1:7837` has no login.
   SECURITY.md puts attackers who already run code as the user out of scope.
3. **Browser to daemon and relay.** A web page the user visits runs on the same
   machine as the API.
4. **Local network to daemon.** Closed by default, opened with
   `IRRLICHT_BIND_ADDR`.
5. **Daemon to relay to phone.** Data leaves the machine here, and only after
   the user turns publishing on.
6. **Daemon to providers.** Credentials leave the machine here, for a fixed
   set of addresses.
7. **Project to user.** Installers, updates and dependencies.

## Threats and mitigations

Likelihood (L) and impact (I) are rated low, medium or high *with* the listed
mitigations in place.

### T1. Someone reaches the daemon's API who should not

L medium, I high.

- The daemon binds to loopback unless told otherwise:
  `core/pkg/daemonaddr/daemonaddr.go:93` (`TestDefaultBindAddrIsLoopback`,
  `core/pkg/daemonaddr/daemonaddr_test.go:41`). A malformed value falls back to
  loopback (`TestResolveBindAddr`, `core/pkg/daemonaddr/daemonaddr_test.go:48`).
- When the macOS app starts the daemon, it passes a loopback address:
  `platforms/macos/Irrlicht/Managers/DaemonManager.swift:233`.
- Over TCP, the daemon answers only requests whose `Host` names it: a loopback
  name, the address it is bound to, the IP address the request arrived on, or a
  name listed in `IRRLICHT_ALLOWED_HOSTS`. Any other gets `403`:
  `core/adapters/outbound/httputil/hostpolicy.go:45`, applied to every route in
  `core/cmd/irrlichd/main.go:211` (`TestDaemonServesKnownHostsOnly`,
  `core/cmd/irrlichd/hostcheck_live_test.go:15`; `TestHostPolicyAllows`,
  `core/adapters/outbound/httputil/hostpolicy_test.go:13`).
- The WebSocket stream accepts only loopback peers with a loopback `Origin` or
  none: `core/adapters/outbound/websocket/hub.go:25`
  (`TestLoopbackCheckOrigin`, `core/adapters/outbound/websocket/hub_test.go:14`;
  `TestGate_WebSocketRejectsForeignOrigin`, `core/cmd/irrlichd/main_test.go:205`).
- Answering a permission prompt and sending a hook event work from loopback
  only: `core/cmd/irrlichd/startup_http.go:274`, line 335
  (`TestConsentAndHookRoutesAnswerLoopbackOnly`,
  `core/cmd/irrlichd/loopback_routes_test.go:32`). An answer is also refused when
  the browser marks the request as coming from another site:
  `core/adapters/inbound/permissions/handlers.go:54`
  (`TestAnswerHandlerRejectsCrossSiteRequests`,
  `core/adapters/inbound/permissions/handlers_test.go:119`).
- Profiling, the diagnostics bundle, relay settings and permission reload
  answer loopback callers only: `core/cmd/irrlichd/hostcheck.go:37`
  (`TestLocalhostOnlyGuardsDebugBundle`,
  `core/cmd/irrlichd/diagnostics_test.go:14`).
- Bringing a session's window to the front is for loopback callers only, and is
  refused when the browser marks the request as coming from another site:
  `core/cmd/irrlichd/startup_http.go:263`
  (`TestFocusRouteAnswersLoopbackOnly`,
  `core/cmd/irrlichd/loopback_routes_test.go:78`),
  `core/adapters/inbound/sessions/focus.go:37`
  (`TestFocusHandler_CrossOrigin`,
  `core/adapters/inbound/sessions/focus_test.go:68`).
- Changing a plan price is refused the same way, for other machines and for
  requests from other sites: `core/cmd/irrlichd/plan_prices.go:45`
  (`TestPlanPrices_Refusals`, `core/cmd/irrlichd/plan_prices_test.go:120`).

Residual risk: every program on the machine that can open a loopback
connection can read session state, including programs of other local users. The
API has no login.

### T2. The user opens the daemon to a network

L low, I high.

- It takes an explicit setting, `IRRLICHT_BIND_ADDR`
  (`core/pkg/daemonaddr/daemonaddr.go:73`). Announcing the daemon with mDNS is a
  second one, `IRRLICHT_MDNS=1` (`core/cmd/irrlichd/startup_http.go:175`).
- The configuration page warns that the daemon has no authentication and
  belongs only on trusted networks (`site/docs/configuration.html:390`).

- A daemon on a network address answers to its IP address. It answers to a host
  name other than `localhost` only when `IRRLICHT_ALLOWED_HOSTS` lists it
  (`core/cmd/irrlichd/hostcheck.go:17`).
- Permission answers and hook events stay limited to loopback, see T1.

Residual risk: there is no login and no TLS on that listener, and the `Host`
check is not a login. Anyone who can reach the address can read session state.
Use a relay with tokens, or a private overlay network, instead.

### T3. Irrlicht reads or changes something without consent

L low, I high.

- Each agent's reads and changes belong to declared permissions that start as
  pending. While one is pending or denied, it has no effect
  (`TestPermissionServiceFreshStateIsAllPendingAndInert`,
  `core/application/services/permission_service_test.go:189`).
- One thing happens before consent: the daemon looks for running agent
  processes, so that it knows which agents to ask about. It creates no session
  from this (`core/application/services/permission_service.go:24`).
- Revoking undoes the effect (`TestPermissionServiceGrantAppliesAndDenyRemoves`,
  `core/application/services/permission_service_test.go:228`).
- If the consent file cannot be read, every permission counts as pending:
  `core/application/services/permission_service.go:333`.
- A reload never grants what the file does not say
  (`TestReloadNeverGrantsWhatTheStoreDoesNotSay`,
  `core/application/services/permission_reload_test.go:120`).
- Contract tests hold each adapter to this rule. They are listed in
  [testing-contracts.md](../testing-contracts.md).
- The grant-all mode for test rigs needs an environment variable
  (`core/domain/config/config.go:189`) and never answers a permission that
  requires an explicit grant (`TestGrantAll_LeavesAnExplicitGrantPermissionUnanswered`,
  `core/application/services/permission_explicit_grant_test.go:34`).

Residual risk: consent is per agent and per permission, not per project. A user
who grants transcript access grants it for every project of that agent.

### T4. A credential leaks or is sent to the wrong place

L low, I high.

- What is read, and why:

  | Source | What is read | Used for |
  |---|---|---|
  | Codex `auth.json` | `auth_mode` and `tokens.account_id` only (`core/adapters/inbound/agents/codex/account.go:23`; `TestAccountReader_AllowlistKeepsOnlyTheNamedFields`, `core/adapters/inbound/agents/codex/account_test.go:167`) | Naming the account a quota belongs to |
  | `~/.claude.json` | Account id and plan type only (`core/adapters/inbound/agents/claudecode/account.go:30`; `TestAccountReader_AllowlistKeepsOnlyTheNamedFields`, `core/adapters/inbound/agents/claudecode/account_test.go:74`) | The same |
  | Pi `auth.json` | Entry type and account id (`core/application/services/quotainherit.go:400`) | The same |
  | OpenCode `auth.json` | Entry type, and the account id claim inside the access token; the token is decoded and dropped (`core/application/services/quotainherit.go:438`) | The same |
  | Muse `auth.json` or Keychain item | The OAuth token (`core/adapters/outbound/museaccountapi/credential_keychain_darwin.go:59`) | Sent to `api.meta.ai` |
  | Claude Code settings file that routes to Z.ai | The Z.ai key (`core/adapters/outbound/routedkey/routedkey.go:240`) | Sent to `api.z.ai` |
  | Claude Code settings file that routes to MiniMax | The MiniMax plan key (the same code) | Sent to `api.minimax.io` or `api.minimax.cn`, whichever the file and the route both name |
  | Claude Code settings file that routes to Kimi | The Kimi key (the same code) | Sent to `api.kimi.com` or `api.kimi.ai`, whichever the file and the route both name |
  | Pi `auth.json`, the `zai` entry of a session on that provider | The Z.ai key (`core/adapters/inbound/agents/pi/login.go:104`) | Sent to `api.z.ai` |
  | Pi `auth.json`, the `kimi-coding` entry of a session on that provider | The Kimi key, or the access token of a sign-in (the same code) | Sent to `api.kimi.com` |
  | Pi `models.json` | The addresses of those two providers, and whether a header replaces the login (`core/adapters/inbound/agents/pi/login.go:162`) | Deciding that the login is not sent: it is used somewhere else |
  | Claude Code settings file that routes to DeepSeek | The DeepSeek key (the same code) | Sent to `api.deepseek.com` |
  | Claude Code settings file that routes to OpenRouter | The OpenRouter key (the same code) | Sent to `openrouter.ai` |
  | Chrome cookie store and Safe Storage key | The Mistral console session cookies (`core/adapters/outbound/chromecookies/store.go:74`) | Sent to `console.mistral.ai` |
  | The GitHub CLI, by running `gh auth token --hostname github.com` | The GitHub login it stores (`core/adapters/outbound/copilotaccountapi/ghlogin.go:109`) | Sent to `api.github.com` |

- Each credential from the Muse one down has its own permission. Those of Pi's two
  logins also cover its `models.json`. Two of them can only be granted
  by a person: the Copilot one
  (`core/adapters/outbound/copilotaccountapi/permission.go:53`;
  `TestCopilotPlan_GrantAllGrantsNothing`,
  `core/cmd/irrlichd/copilotaccountapi_effects_test.go:354`) and the Mistral one
  (`core/adapters/outbound/mistralvibe/permission.go:69`;
  `TestMistralVibeAPI_GrantAllBootReadsNothing`,
  `core/cmd/irrlichd/mistralvibe_effects_test.go:173`). The Mistral text asks the
  user to choose *Allow* and not *Always Allow* in the Keychain dialog
  (`core/adapters/outbound/mistralvibe/permission.go:40`).
- The Keychain is read through Apple's `security` tool, found in fixed
  directories and not through `PATH`:
  `core/pkg/keychainlookup/keychainlookup_darwin.go:33`.
- `gh` is found in fixed directories too, not through `PATH`
  (`core/adapters/outbound/copilotaccountapi/ghlogin.go:65`;
  `TestInstalledGH_NeverSearchesPATH`,
  `core/adapters/outbound/copilotaccountapi/ghlogin_test.go:183`). It runs
  without `GH_TOKEN`, `GITHUB_TOKEN` and `COPILOT_GITHUB_TOKEN`, for at most
  15 seconds, once per grant and per start of the daemon, and again after GitHub
  refused the login. What
  it writes to its error output is not read
  (`core/adapters/outbound/copilotaccountapi/ghlogin.go:95`).
- `agy`, the Antigravity CLI, is run for the plan quota, and Irrlicht reads no
  login of it: `agy` asks Google itself. It too is found in fixed directories and
  not through `PATH` (`core/adapters/outbound/antigravityusage/installed.go:24`;
  `TestInstalledAgy_LooksInFixedFoldersOnly`,
  `core/adapters/outbound/antigravityusage/program_test.go:223`). It gets a fixed list of
  environment variables, no API key among them
  (`core/adapters/outbound/antigravityusage/program.go:51`;
  `TestProgram_RunsTheOneCommand`,
  `core/adapters/outbound/antigravityusage/program_test.go:64`). Of its answer only the
  limits are kept, and nothing it prints is in an error
  (`TestRedact_KeepsOnlyWhatTheParserReads`,
  `core/adapters/outbound/antigravityusage/answer_test.go:141`;
  `TestProgram_FailuresAreClassifiedAndRepeatNothing`,
  `core/adapters/outbound/antigravityusage/program_test.go:109`). Only a person can grant
  this permission (`TestAntigravityPlan_GrantAllGrantsNothing`,
  `core/cmd/irrlichd/antigravityusage_effects_test.go:270`).
- `claude`, the user's own Claude Code, is run for the weekly limits per model, and
  Irrlicht reads no login of it: Claude Code asks Anthropic itself. It is found in
  fixed directories and not through `PATH`
  (`core/adapters/outbound/claudeusage/installed.go:23`;
  `TestInstalledClaude_LooksInFixedFoldersOnly`,
  `core/adapters/outbound/claudeusage/program_test.go:315`). It gets a fixed list of
  environment variables, no API key among them, and a fixed command line with which it
  loads no settings, no hook and no tool
  (`core/adapters/outbound/claudeusage/program.go:38`, line 72;
  `TestProgram_AsksOneQuestion`,
  `core/adapters/outbound/claudeusage/program_test.go:82`). It starts in an empty folder
  below Irrlicht's own. Of its answer only the limits for single models are kept, and
  nothing it prints is in an error (`TestKeep_TheRecordedAnswer`,
  `core/adapters/outbound/claudeusage/answer_test.go:32`;
  `TestProgram_FailuresSayWhyAndRepeatNothing`,
  `core/adapters/outbound/claudeusage/program_test.go:171`). Only a person can grant
  this permission (`TestClaudeModelLimits_GrantAllGrantsNothing`,
  `core/cmd/irrlichd/claudeusage_effects_test.go:330`).
- The cookie query selects the named cookies and nothing else
  (`TestRead_SelectsOnlyTheSelectedCookies`,
  `core/adapters/outbound/chromecookies/store_test.go:66`;
  `TestSelector_RefusesToSelectEverything`, same file, line 213). The Keychain
  is read last (`TestRead_NeverReadsTheKeychainBeforeItHasTo`, line 134).
- Credentials travel through one transport with a fixed list of addresses. It
  refuses unknown destinations before connecting
  (`TestHTTPTransport_UnknownDestinationRefusedBeforeAnyDial`,
  `core/adapters/outbound/accountquota/transport_test.go:313`), anything but
  HTTPS (`TestNewHTTPTransport_RejectsNonHTTPS`, line 338) and every redirect
  (`core/adapters/outbound/accountquota/transport.go:62`;
  `TestHTTPTransport_RefusesCrossHostRedirect`,
  `core/adapters/outbound/accountquota/transport_test.go:87`). A response is
  read up to 1 MiB (`core/adapters/outbound/accountquota/transport.go:46`).
- Errors carry neither the secret nor the response body
  (`TestHTTPTransport_AuthRejectedNeverAttachesBodyOrSecret`,
  `core/adapters/outbound/accountquota/transport_test.go:160`), and the raw
  value is taken out in one place only (`TestCredential_RevealHasOneCallSite`,
  line 390).

Residual risk: if the user picks *Always Allow*, macOS remembers it for the
`security` tool and not for Irrlicht, and the item is the key to every Chrome
cookie (`core/adapters/outbound/mistralvibe/permission.go:29`). Other programs
could then use the same grant. The Safe Storage key also stays in the daemon's
memory while the permission is granted
(`core/adapters/outbound/chromecookies/keycache.go:26`).

The GitHub login is not a key for the quota alone. It can do whatever the user
allowed `gh` to do, which usually includes writing to their repositories, and it
stays in the daemon's memory while the permission is granted. The permission text
says so (`core/adapters/outbound/copilotaccountapi/permission.go:32`).

### T5. Hostile content in transcripts, hooks or agent databases

L medium, I medium.

- Hook bodies are read in one place
  (`TestNoDirectRequestBodyReadsInAgentAdapters`,
  `core/architecture_hookbody_test.go:170`) and capped at 1 MiB
  (`TestDecodeConfined_OversizedBodyIsRefused`,
  `core/adapters/inbound/agents/hookjson/decode_test.go:237`).
- A path in a hook body must stay inside the agent's own directory after
  symbolic links are resolved
  (`TestConfine_SymlinkEscapeResolvedBeforeContainment`,
  `core/adapters/inbound/agents/hookjson/confine_test.go:106`).
- A hook without consent is refused before its body is read
  (`TestDecodeConfined_RefusesBeforeReadingAnything`,
  `core/adapters/inbound/agents/hookjson/consent_test.go:194`).
- One transcript line may be 64 MiB at most; a longer one is skipped
  (`core/pkg/tailer/line_reader.go:12`;
  `TestReadLineCapped_OversizedLineSkipped`,
  `core/pkg/tailer/large_line_test.go:133`). Compressed frames have a limit on
  their unpacked size too (`core/pkg/tailer/zstd.go:117`).
- Agent databases are opened read-only through one package
  (`core/pkg/sqlitero/sqlitero.go:86`; `TestOpen_CannotWriteOrCreate`,
  `core/pkg/sqlitero/sqlitero_test.go:48`;
  `TestOpen_RefusesToSetJournalMode`, line 88).
- The dashboard escapes text before it builds markup
  (`platforms/web/formatters.js:354`). For the daemon error banner, a test
  feeds in markup and checks that it stays text
  (`platforms/web/sessionError.test.js:344`). The VS Code panel limits itself
  with a content security policy (`platforms/vscode/src/webviewHtml.ts:23`).

- Labels on a Herdr pane (#2373) can be written by any program that can talk to
  that Herdr server, and Herdr does not say which one did. So a label never
  decides anything: it is shown, stored with its source, and used to filter
  costs. Only names with a listed beginning are taken over, at most 16 labels of
  80 characters each (`core/domain/session/refs.go`). The path of the server comes
  from the environment of an agent's process, so Irrlicht talks only to a socket
  in Herdr's own directory
  (`core/adapters/inbound/agents/processlifecycle/herdrtokens.go:91`;
  `TestHerdrTokensOnlyInHerdrsDirectory`,
  `core/adapters/inbound/agents/processlifecycle/herdrtokens_test.go:81`).
- In the other direction Irrlicht writes numbers, times and words from a fixed
  list to the pane, and no text of an agent, a user or a provider
  (`core/application/services/panestate_tokens.go`;
  `TestDaemonShowsTheStateOnTheHerdrPane`,
  `core/cmd/irrlichd/herdr_pane_state_live_daemon_test.go:111`). Both directions
  have a permission of their own, which only a person can grant
  (`TestConsentCatalog_ExplicitGrantPermissionsSurviveGrantAll`,
  `core/cmd/irrlichd/explicit_grant_test.go:21`).
- Five fuzz targets look for input that breaks a reader: the transcript parsers
  of every adapter, compressed transcripts, hook bodies, the installer that
  edits a user's settings file, and the providers' quota answers
  (`FuzzTranscript`,
  `core/adapters/inbound/agents/transcript_fuzz_test.go:73`;
  `FuzzDecodeConfined`,
  `core/adapters/inbound/agents/hookjson/fuzz_test.go:20`; `FuzzQuotaResponse`,
  `core/adapters/outbound/accountquota/responses_fuzz_test.go:64`). Their seeds
  run in every `go test`; `.github/workflows/fuzz.yml` mutates them every night
  for four minutes each. An adapter without a seed fails the test. The first runs
  on 2026-12-27, between 20 and 70 seconds per target, found nothing.

Residual risk: a few minutes a night find shallow defects, not every one, and
the readers of the agents' databases are not fuzzed. The dashboard has no
content security policy of its own (`git grep -il content-security-policy --
core platforms/web` finds none), and not every place that shows agent text has a
test like the banner's.

### T6. Irrlicht damages an agent's configuration

L low, I medium.

- Test and recording daemons refuse to write into the user's real configuration
  (`TestSharedConfigGate_RefusesTheUsersRealConfigAndNamesIt`,
  `core/application/services/permission_shared_config_gate_test.go:62`).
- Uninstalling with `install.sh --uninstall` removes the hook entries before it
  deletes the program (`site/install.sh:266`;
  `tools/lib/install-uninstall_test.sh:229`).
- Which files each permission manages, and the tests behind it, are described
  in [testing-contracts.md](../testing-contracts.md).

- `brew uninstall --zap` removes the hook entries and the block in `CLAUDE.md`
  while the app is still there (`tools/homebrew-tap/Casks/irrlicht.rb:30`;
  `tools/lib/cask-zap_test.sh`). The cask says so when it is installed.

Residual risk: dragging the app to the Trash runs none of this, and neither does
`brew uninstall` without `--zap`. Homebrew runs the same steps for an uninstall
and for an upgrade, so a clean-up there would switch the hooks off at every
upgrade. The hook entries then stay behind. `irrlichd --uninstall-hooks` removes
them if it is run first, and the
[installation page](../../site/docs/installation.html) says so.

### T7. The relay

L low with tokens on and medium without, I high.

- Nothing is published until the user sets a relay address
  (`core/cmd/irrlichd/startup.go:75`; `TestPublishControllerEmptyURLActsAsOff`,
  `core/adapters/outbound/relay/controller_test.go:95`).
- With publishing, the daemon also sends its usage history of up to 400 days
  (#2385). This is on by default, by decision of the owner, and each machine can
  turn it off; a value that cannot be read means off
  (`core/adapters/outbound/relay/history_switch.go:48`; `TestHistorySwitchStartValue`,
  `core/adapters/outbound/relay/history_switch_test.go:21`). What is sent is a fixed
  set of columns without a folder path, an account or text from a conversation
  (`core/ports/outbound/usage_log.go:7`). A new column of the cost log is not sent
  until somebody adds it there (`TestUsageRowHasEveryColumn`,
  `core/adapters/outbound/filesystem/usage_log_test.go:140`). The history does
  not carry what the cost log knows about a subscription account
  (`TestRelayHistoryNeverNamesTheAccount`,
  `core/cmd/irrlichd/relay_history_test.go:150`), and no label of a session. The
  live session frames do: a session's state names its account, its share of the
  plan (`core/domain/session/session.go:225`) and, where labels are read from
  Herdr panes, those labels (line 263). An older app that
  does not know the switch cannot turn it on again (`TestPutPublishHistorySwitch`,
  `core/cmd/irrlichd/relay_history_test.go:204`), and neither can a newer one whose
  switch nobody has used (`testHistoryChoiceIsSentOnlyOnceTheUserMadeOne`,
  `platforms/macos/Tests/PublishClientTests.swift:34`).
- The relay keeps that history in memory only, drops it with the connection, and
  bounds it (`core/cmd/irrlichtrelay/usage_store.go:34`; `TestRelayHistoryIsNeverOnDisk`,
  `core/cmd/irrlichtrelay/usage_log_test.go:1050`;
  `TestRelayHistoryDropsRowsWithTheConnection`, line 621;
  `TestUsageStoreLimits`, line 687).
- Its answer tells a client not to store it
  (`core/cmd/irrlichtrelay/history_handler.go:23`; `TestRelayHistoryRoute`,
  `core/cmd/irrlichtrelay/usage_log_test.go:936`), and the macOS app asks without a
  cache, so its token is not written to a cache file
  (`platforms/macos/Irrlicht/Managers/HistoryMachinesClient.swift:41`;
  `testTheRelayIsAskedWithoutACacheAndWithALimitForTheWholeAnswer`,
  `platforms/macos/Tests/HistoryMachinesTests.swift:165`).
- The relay listens on loopback by default: `core/cmd/irrlichtrelay/serve_flags.go:78`
  (`TestServeFlagDefaults`, `core/cmd/irrlichtrelay/serve_defaults_test.go:9`).
- Without tokens it refuses to start on any other address, unless it is given
  `--allow-unauthenticated` (`core/cmd/irrlichtrelay/serve_flags.go:127`;
  `TestRelayRefusesNetworkBindWithoutTokens`,
  `core/cmd/irrlichtrelay/exposure_live_test.go:15`). With that flag it starts
  and logs a warning.
- Browser pages may connect from loopback origins only, or from the hosts in
  `--origin-allowlist` when it is set: `core/cmd/irrlichtrelay/hub_admission.go:49`
  (`TestOriginChecker`, `core/cmd/irrlichtrelay/hub_test.go:547`;
  `TestDefaultFlagsAcceptLoopbackOriginsOnly`, line 586). The same rule decides
  which page may read the history (`core/cmd/irrlichtrelay/history_handler.go:32`;
  `TestRelayHistoryOrigins`, `core/cmd/irrlichtrelay/usage_log_test.go:980`).
- A refused token leaves a line in the relay's log, without the token
  (`TestRefusedTokenIsLoggedWithoutTheToken`,
  `core/cmd/irrlichtrelay/refusal_log_test.go:53`).
- `relay.sh` installs it with tokens on, on loopback, as its own restricted
  system user (`site/relay.sh:541`).
- Without tokens it answers only to host names it knows: loopback, its own
  address and the names it was started with
  (`core/cmd/irrlichtrelay/hostcheck.go:18`; `TestRelayServesKnownHostsOnly`,
  `core/cmd/irrlichtrelay/hostcheck_live_test.go:81`).
- Tokens are stored as hashes (`TestTokensFileHashedAtRest`,
  `core/cmd/irrlichtrelay/tokens_test.go:95`) in a file only its owner can read
  (`TestTokensFileMode0600`, line 116). Revoking one closes the live connection
  (`TestAuthRevokeClosesLiveDaemon`, `core/cmd/irrlichtrelay/hub_test.go:441`).
- A token sees its own workspace only (`TestWorkspaceIsolation`,
  `core/cmd/irrlichtrelay/hub_test.go:476`). That holds for the history and the
  names of machines too (`TestRelayHistoryOneWorkspaceNeverSeesAnother`,
  `core/cmd/irrlichtrelay/usage_log_test.go:541`).
- Pairing and enrollment codes expire after 10 minutes, and 10 wrong tries in a
  minute lock redemption (`core/pkg/onetimecode/onetimecode.go:53`, line 63;
  `TestEnrollRedeemFailureWindowAnswers429ThroughRoute`,
  `core/cmd/irrlichtrelay/enroll_handlers_test.go:307`).
- Web Push needs tokens (`TestPushRequiresAuthGuard`,
  `core/cmd/irrlichtrelay/push_handlers_test.go:161`). Notifications are
  encrypted for the phone; the implementation is checked against the example in
  RFC 8291 (`TestEncrypt_RFC8291AppendixA`, `core/pkg/webpush/kat_test.go:33`).
- The app only accepts HTTPS enrollment addresses
  (`platforms/macos/Irrlicht/Managers/RelayEnrollmentClient.swift:72`) and keeps
  its token in the Keychain
  (`platforms/macos/Irrlicht/Managers/KeychainStore.swift:242`).

Residual risk: a relay started by hand has tokens and TLS off. On loopback that
lets every program on the machine read it, and `--allow-unauthenticated` lets
everyone who can reach the address do so. The container examples in `examples/`
use that flag behind a port that is published on loopback only. Start a relay
that others reach with `--auth tokens-file`. An address without a scheme becomes
unencrypted `ws://` (`core/adapters/outbound/relay/forwarder.go:65`). Whoever
runs the relay sees full session state, with an excerpt of about 200 characters
from the agent's latest message ([SECURITY.md](../../SECURITY.md)), and so does
everyone with a token for the same workspace. They also see the usage history of
each machine that shares it: what was worked on, when, and at what cost, for up to
400 days. A machine that published before #2385 starts to send its history with
the update, without being asked again; the settings text, the documents and the
release notes say so. What somebody has already seen cannot be taken back by
turning the switch off. The phone
vendor's push service cannot read a notification, but it sees when one is sent,
which kind it is and a stable key per session
(`docs/mobile-notifications-arc42.md:375`).

### T8. A malicious or broken update

L low, I high.

- The app checks one HTTPS feed and carries the public key that updates must be
  signed with: `platforms/macos/Irrlicht/Resources/Info.plist:37`, line 39.
  Every entry in the feed carries a signature (`site/appcast.xml:17`; 26 of 26
  entries on 2026-12-23, by `grep -c '<item>'` and
  `grep -c 'sparkle:edSignature'`). Sparkle does the checking. This assessment
  did not test Sparkle.
- The app and the disk image are signed with a Developer ID, and the disk image
  is notarized (`tools/build-release.sh:708`, line 776).
- `install.sh` and `relay.sh` allow HTTPS only, for redirects too
  (`site/install.sh:71`, `site/relay.sh:59`), and stop when a SHA-256 checksum
  does not match (`site/install.sh:523`, `site/relay.sh:437`;
  `tools/lib/install-verify_test.sh`, `tools/lib/relay-install_test.sh:219`).
- On a Mac, `install.sh` also checks that the app is signed by Irrlicht's
  developer and unchanged (`site/install.sh:338`, line 537). It does so before it
  removes the installed app, and stops if the check fails
  (`tools/lib/install-verify_test.sh`). A hijacked GitHub account can replace a
  file and its checksum, but cannot make this signature. Releases up to v0.4.6
  are unsigned, so it refuses them.
- The Homebrew cask pins the checksum of the signed disk image
  (`tools/homebrew-tap/Casks/irrlicht.rb:3`).

Residual risk:

- The checksums come from the same GitHub release as the files. They catch a
  damaged download, not a hijacked GitHub account. For Linux downloads there is
  nothing else, and neither for the standalone Mac daemon up to v0.6.12, which is
  unsigned: `install.sh` says so and goes on (`site/install.sh:434`).
- `curl … | sh` trusts `irrlicht.io` and GitHub Pages. The scripts themselves
  are not signed, so whoever controls the domain or the repository can leave the
  signature check out. Only the settings of the accounts help against that.
  Still for the maintainer to do: two-factor login with a hardware key or passkey
  for every account with write access, and GitHub's immutable releases, which
  keep a published file from being replaced.
- `install.sh` removes the quarantine mark, so Gatekeeper does not ask at the
  first start (`site/install.sh:553`). It does not check that the app is
  notarized.
- The `.pkg` installer is built without an installer signature
  (`tools/build-release.sh:875`). The app inside it is signed.
- An old release is validly signed too. Whoever controls the GitHub account could
  present one as the newest, and `install.sh` would install it.
- The feed itself is not signed. Someone who controls it could hide an update,
  but could not sign one.

### T9. The supply chain

L medium, I high.

- Dependabot proposes updates every week for npm, Go modules and GitHub Actions
  (`.github/dependabot.yml:31`, line 67, line 95).
- `tools/security-scan.sh` runs before every release. It checks Dependabot and
  CodeQL alerts, `govulncheck`, `gosec` and `npm audit`, and high or critical
  findings stop the release (`.claude/skills/ir:release/SKILL.md:393`,
  `tools/security-scan.sh:30`). A check that cannot run counts as a failure
  (`tools/security-scan.sh:52`).
- `govulncheck` reports findings by their OSV id (`tools/security-scan.sh:264`).
  There is no separate OSV scanner in this repository.
- CodeQL scans Go, JavaScript/TypeScript and the workflows on `main`. The last
  results were from 2026-12-23
  (`gh api repos/ingo-eichhorst/Irrlicht/code-scanning/analyses`).
- Every GitHub Action is pinned to the commit of a released version, so moving a
  tag changes nothing here (`tools/lib/workflow-action-pins_test.sh`). Dependabot
  proposes the next version.
- The VS Code extension is packaged without running install scripts of its
  dependencies (`tools/build-release.sh:113`).

Residual risk: a new version of an action or a dependency can be malicious when
its Dependabot pull request is merged, and the actions can load further code
themselves. The local scan runs before a push and before a release, and is not
part of CI (`tools/preflight.sh:42`). Swift code is not covered by CodeQL. The
daemon also downloads a public price table from the LiteLLM project on GitHub
(`core/pkg/capacity/remote.go:21`). It sends nothing personal, but a tampered
table would show wrong costs.

### T10. Provider terms of use

L medium, I medium. This is a legal and account risk rather than an attack.

Five quota readings call addresses that Irrlicht took from other open source
tools and not from a provider's API documentation. Their documentation was
searched on 2026-12-25 (GitHub), 2027-01-01 (Kimi) and 2026-12-27 (the others),
and the address was not in it. Of Kimi's documentation, only that of its coding
agent was searched:

| Provider | Address | Where it is set |
|---|---|---|
| Mistral | `console.mistral.ai`, the web console's own query | `core/adapters/outbound/mistralvibe/destination.go:30` |
| Meta | `api.meta.ai/muse-code/key`, which the Muse CLI calls itself | `core/adapters/outbound/museaccountapi/destination.go:17` |
| Z.ai | `api.z.ai/api/monitor/usage/quota/limit`, which Z.ai's own plugin for Claude Code calls itself | `core/adapters/outbound/zaiaccountapi/destination.go:26` |
| GitHub | `api.github.com/copilot_internal/user`, which VS Code calls itself | `core/adapters/outbound/copilotaccountapi/destination.go:26` |
| Kimi | `api.kimi.com/coding/v1/usages` and the same path on `api.kimi.ai`, which Kimi's own coding agent calls itself | `core/adapters/outbound/kimiaccountapi/destination.go:51`, line 52 |

MiniMax, DeepSeek and OpenRouter are not in the table, because their addresses
are documented for this use:
`api.minimax.io/backend/account/token_plan/remains_percent` and the same path on
`api.minimax.cn` (`core/adapters/outbound/minimaxaccountapi/destination.go:59`,
line 60), `api.deepseek.com/user/balance`
(`core/adapters/outbound/deepseekaccountapi/destination.go:45`), and
`openrouter.ai/api/v1/key` and `openrouter.ai/api/v1/credits`
(`core/adapters/outbound/openrouteraccountapi/destination.go:47`, line 56).
OpenRouter's `/key` answer also carries a shortened form of the key and names
who created it and the organization and workspace it belongs to. Those fields
are dropped when the answer is read (`core/adapters/outbound/openrouteraccountapi/parser.go`;
`TestOpenRouterAccountAPI_ReadingReachesTheSessionJSON`,
`core/cmd/irrlichd/openrouteraccountapi_effects_test.go`).

Antigravity is not in the table either: Irrlicht runs `agy usage --json`, which
Google documents for scripts, and sends nothing itself. Google's terms allow
running `agy` from other tools. Answers in Google's forum in November 2026
nevertheless called reading the quota this way from an app unsupported and a
risk, and one of December 2026 called running `agy` from another tool permitted.
One of them warns about polling, so `agy` runs only while a conversation is in
use (`TestAntigravityUsageSweep_AnIdleConversationDoesNotRunAgy`,
`core/application/services/antigravityusagesweep_test.go:88`), and once for one
that is only open, after the grant and after each start of the daemon.
The links are in the [provider catalog](../providers/catalog.md), "Antigravity,
for #2366".

Claude's weekly limits per model are not in the table for the same reason: Irrlicht
runs the user's own Claude Code and sends nothing itself. Anthropic's terms forbid
other programs to handle Claude Code's login, which Irrlicht never sees. Anthropic
calls the request experimental, and says that the address behind it is rate limited,
so `claude` runs at most every 5 minutes for one account, also after a failure, and
only while a session of that account is in use
(`TestClaudeModelLimits_TheIntervalHoldsAfterAFailureAndAGrant`,
`core/application/services/claudemodellimits_test.go:305`;
`TestClaudeModelLimits_ClaudeRunsOnlyWhileASessionIsInUse`, line 284). Its permission
names the command and says that the request is experimental
(`core/adapters/outbound/claudeusage/permission.go:23`). The source is in the
[provider catalog](../providers/catalog.md), "Claude's weekly limits per model, for
#2410".

A provider could change or block the address, or treat the call as a breach of
its terms and act against the user's account. The terms were read on the same
days, by a coding agent and not by a lawyer; of Kimi's, only the community
guidelines, on 2026-12-25. None names these reads. Meta's come closest to
forbidding one: the key of a coding subscription is for use only with the coding
tool. Kimi's guidelines say that its subscriptions are for interactive use only.
The passages are in the
[provider catalog](../providers/catalog.md), "Terms of the undocumented
addresses".

Mitigation: each reading is off until the user grants a permission that names
the address, or for Antigravity the command, and says that the provider may block
the read or act against the account (`core/adapters/outbound/mistralvibe/permission.go:49`,
`core/adapters/outbound/museaccountapi/permission.go:39`,
`core/adapters/outbound/zaiaccountapi/permission.go:35`,
`core/adapters/outbound/copilotaccountapi/permission.go:27`,
`core/adapters/outbound/kimiaccountapi/permission.go:35`,
for the two plans on Pi `core/adapters/outbound/zaiaccountapi/permission_pi.go:36`
and `core/adapters/outbound/kimiaccountapi/permission_pi.go:38`,
`core/adapters/outbound/antigravityusage/permission.go:33`). Revoking it stops the
calls. Whoever granted one before this text was added is not asked again.

### T11. Text from a confidential project leaves the daemon

L low, I high.

This is about people who list numbers-only folders, for example because of a
promise to a customer. Without a list, short excerpts of every session are in
the state that T1 and T7 describe.

- For a covered session the daemon drops the text at the end of each read,
  before the session is stored, sent or recorded:
  `core/application/services/metadata_enricher.go:182`. What is left is a fixed
  list of fields, and a field added later fails a test until someone decides
  about it (`TestDropText_LeavesNoUnlistedText`,
  `core/domain/session/numbers_only_test.go:111`; for the ledgers on
  disk `TestDropText_LeavesNoUnlistedLedgerText`,
  `core/adapters/outbound/metrics/ledger_text_test.go:43`).
- A real daemon is run with one listed and one open folder and the same
  session in each. Every text field holds a marker word. The listed folder's
  words are in no route, stream, recording, log, stored file, diagnostics
  bundle, message to a relay, history answered by a relay or state on a Herdr
  pane, and the numbers of both sessions are equal
  (`TestNumbersOnlyFolder_TextReachesNoOutput`,
  `core/cmd/irrlichd/numbers_only_live_daemon_test.go:26`).
- What stays of a session and its subagents after their end is a fixed list of
  figures with the names of the models
  (`TestUsageSnapshot_TakesNoUnlistedText`,
  `core/domain/session/numbers_only_test.go:151`).
- Doubt counts as covered: a folder that is not known yet, a parent session
  that cannot be found and a list that cannot be read
  (`TestNumbersOnlyGate_Reasons`,
  `core/application/services/numbers_only_test.go:53`).
- Subfolders, symbolic links, letter case and git worktrees are followed
  (`core/adapters/outbound/filesystem/numbers_only_folders_test.go:64`). A
  worktree that cannot be followed to its checkout counts as not known.
- A session that enters a listed folder and leaves it between two reads is
  covered as well (`TestDetector_NumbersOnly_VisitWithinOneRead`,
  `core/application/services/numbers_only_test.go:295`).
- Text stored before a folder was listed is removed at the next start, before
  the daemon answers anything (`TestNumbersOnlyFolder_ListedLater`,
  `core/cmd/irrlichd/numbers_only_live_daemon_test.go:172`).
- The state does not depend on the dropped text: over every recorded session in
  `replaydata`, the state and the numbers are the same with and without it
  (`TestDropText_ChangesNoVerdictOnRecordedSessions`,
  `core/adapters/inbound/agents/agentwiring/numbers_only_replay_test.go:61`),
  also when the daemon restarts after every line and has only the ledger to go
  on (`TestLedgerWithoutText_ChangesNoVerdictAcrossRestarts`,
  `core/adapters/inbound/agents/agentwiring/numbers_only_replay_test.go:122`).

Residual risk: folder, branch and project names, file paths and the ids of tasks
and tools stay, and a name can say something too. So do the labels that another
program wrote on the session's Herdr pane (T5): they are not text from the
conversation, but what they say is up to that program. The usage history that
goes to a relay (T7) has the covered sessions in it, with project and branch
name, until *Share history* is turned off. The daemon still reads the transcript
and holds its text in memory while it does. Older logs, recordings and a relay's
earlier copy are not cleaned. A visit to a listed folder is missed when it was
over before the folder was listed, when the link or worktree that led there has
been deleted since, and when the agent does not write it down (Hermes and
OpenCode store one folder per session). The marker test uses Claude Code; the
other agents share the same code after their parsers, and the test over recorded
sessions covers them, except Aider.

### T12. The record of what agents accessed tells too much, or is trusted too much

L medium, I medium.

The record is for a person, or a program that starts agents, who wants to see
what an agent used. It is a new collection of sensitive names: a path can name a
customer, and the name of a secret says where to look.

- Nothing is recorded until the user grants it, names have a permission of their
  own, and grant-all mode grants neither
  (`TestConsentCatalog_ExplicitGrantPermissionsSurviveGrantAll`,
  `core/cmd/irrlichd/explicit_grant_test.go:21`).
- Content has no field in the record. Each parser takes only the fields that name
  a file, a URL or a command, and of a URL only the host is kept
  (`core/domain/access/access.go:164`). Of a command, only words in a place where
  the program takes a file, a host, a database or the name of a secret are meant
  to be kept. As a second barrier, a word with a sign that scripts, queries and
  web addresses have, such as `=` or `?`, is not taken for a file
  (`core/domain/access/command.go:223`). A test puts a marker word in the other
  places (`TestAddCommand_ContentIsNeverAName`, `core/domain/access/command_test.go:274`).
  The id of a call is kept as a hash, and a tool's name only when it looks like one
  (`TestRecord_KeepsNoTextAsIDOrTool`, `core/domain/access/record_test.go:235`).
- A real daemon is run with a marker word in each text and in each name. The texts
  are nowhere in the record, and the names are in no other route, stored file, log
  or diagnostics bundle (`TestAccessRecord`,
  `core/cmd/irrlichd/access_live_daemon_test.go:124`).
- A session in a numbers-only folder (T11) has counts only. When a folder is
  listed after a session in it has ended, the next start deletes the names of that
  session (`TestConnectAccess_AsksTheFolderList`,
  `core/cmd/irrlichd/access_live_daemon_test.go:314`).
- Taking a permission back deletes what it allowed at once, and a record is
  deleted 30 days after the session's last access
  (`core/application/services/access_recorder_test.go:104`, line 292).
- It is never in a message to a relay, and only programs on this machine can ask
  for it (T1).

Residual risk: every program on the machine can read the record, including
programs of other local users. The record is made from what the agent writes down,
so a hostile agent can leave things out or make them up, and what a script does by
itself is not seen. It is no proof that something was not used, and it blocks
nothing. Every answer counts the calls that could not be read, and the
documentation says what is missing. What the words of a command mean is taken from
a list of programs and their options. Where that list is wrong for a version of a
program, or a secret is put where a name is expected, it is recorded as a name.

## Residual risks in short

The handling below is a proposal. The maintainer decides by merging or changing
it.

| Risk | Proposed handling |
|---|---|
| Local programs can read the API without a login (T1) | Accept for a single-user machine |
| No login or TLS on a network bind (T2) | Accept: off by default, with a warning in the documentation |
| *Always Allow* in the Keychain dialog reaches further than Irrlicht (T4) | Accept: the permission text warns |
| A fuzz run finds shallow defects only, and database readers are not fuzzed (T5) | Accept: it runs every night |
| Hook entries stay behind when the app is only deleted (T6) | Accept: `brew uninstall --zap`, `install.sh --uninstall` and `irrlichd --uninstall-hooks` remove them, and the documentation says so |
| A hand-started relay has tokens off (T7) | Accept on loopback. Beyond it the relay refuses to start unless told otherwise |
| A hijacked GitHub account or domain could ship code to `curl` installs (T8) | Reduce: Mac downloads must carry the developer's signature. Open: account settings and immutable releases |
| An update of an action or a dependency could be malicious (T9) | Accept: actions are pinned to commits, and updates come as pull requests |
| A provider may object to a quota read it does not document (T10) | Accept: off until granted, and the permission text says so. No lawyer has read the terms |
| Names, paths and Herdr labels of a numbers-only session stay, and older logs and recordings keep their text (T11) | Accept: the documentation says so |
| The record of accesses can be read by local programs, and misses what a script does by itself (T12) | Accept: off until granted, and the answer and the documentation say what it does not show |

## Next review

The next review is due by 2027-12-23. **Intended:** review earlier when a
release

- changes a default bind address or adds a listener,
- reads a new kind of credential or adds a provider address,
- changes how updates are signed or delivered, or
- follows a published [advisory](advisories.md).
