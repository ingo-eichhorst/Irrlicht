# Secure defaults

What Irrlicht does before anyone changes a setting. One row per default that
matters for security: its value, where it is set and the test that pins it.

Reviewed on 2026-12-23 and updated on 2026-12-24. Paths are from the repository
root, and line numbers are those of the commit that last changed this file.
"None" in the last column means that no test was found that fails when the
default changes, so a change could go unnoticed. The reasons behind these
defaults are in the [risk assessment](risk-assessment.md).

For the daemon and the relay, "None" was checked: the default was changed in a
scratch copy and the tests of its package still passed. mDNS is the exception,
where searching the tests for `IRRLICHT_MDNS` found nothing. For the macOS app,
"None" rests on searching `platforms/macos/Tests`.

## Daemon: network

| Default | Value | Set in | Pinned by |
|---|---|---|---|
| Listening address | `127.0.0.1:7837`. `IRRLICHT_BIND_ADDR` changes it. | `core/pkg/daemonaddr/daemonaddr.go:93` | `TestDefaultBindAddrIsLoopback` (`core/pkg/daemonaddr/daemonaddr_test.go:41`) |
| Malformed `IRRLICHT_BIND_ADDR` | Falls back to the default address | `core/pkg/daemonaddr/daemonaddr.go:99` | `TestResolveBindAddr` (`core/pkg/daemonaddr/daemonaddr_test.go:48`) |
| Announcement on the local network (mDNS) | Off. `IRRLICHT_MDNS=1` turns it on. | `core/cmd/irrlichd/startup_http.go:175` | None |
| WebSocket stream | Loopback peers with a loopback `Origin`, or none | `core/adapters/outbound/websocket/hub.go:25` | `TestLoopbackCheckOrigin` (`core/adapters/outbound/websocket/hub_test.go:14`), `TestGate_WebSocketRejectsForeignOrigin` (`core/cmd/irrlichd/main_test.go:205`) |
| Host names the daemon answers to | On TCP: loopback names, the address it is bound to and the IP address a request arrived on. Any other `Host` gets `403`. `IRRLICHT_ALLOWED_HOSTS` adds names. The Unix socket is not checked. | `core/adapters/outbound/httputil/hostpolicy.go:45`; applied in `core/cmd/irrlichd/main.go:211` | `TestDaemonServesKnownHostsOnly` (`core/cmd/irrlichd/hostcheck_live_test.go:15`), `TestHostPolicyAllows` (`core/adapters/outbound/httputil/hostpolicy_test.go:13`) |
| Permission answers, permission reload, hook receivers | Loopback callers only | `core/cmd/irrlichd/hostcheck.go:37`; applied in `core/cmd/irrlichd/startup_http.go:274`, line 283, line 335 | `TestConsentAndHookRoutesAnswerLoopbackOnly` (`core/cmd/irrlichd/loopback_routes_test.go:32`) |
| Profiling, diagnostics bundle, relay settings, the older `task-eta` switch | Loopback callers only | The same guard; applied in `core/cmd/irrlichd/startup_http.go:75`, lines 78–89 and 290 | `TestLocalhostOnlyGuardsDebugBundle` (`core/cmd/irrlichd/diagnostics_test.go:14`) pins the guard, not the list of routes |
| Permission answers sent from another website | Refused | `core/adapters/inbound/permissions/handlers.go:54` | `TestAnswerHandlerRejectsCrossSiteRequests` (`core/adapters/inbound/permissions/handlers_test.go:119`) |
| Time to send a request | 10 s for headers, 30 s in total | `core/cmd/irrlichd/startup_http.go:129` | None |
| Request to bring a session's window to the front | Loopback callers only, and refused when sent from another website | `core/cmd/irrlichd/startup_http.go:263`, `core/adapters/inbound/sessions/focus.go:37` | `TestFocusRouteAnswersLoopbackOnly` (`core/cmd/irrlichd/loopback_routes_test.go:78`), `TestFocusHandler_CrossOrigin` (`core/adapters/inbound/sessions/focus_test.go:68`) |
| Changing a plan price | Loopback callers only, and refused when sent from another website | `core/cmd/irrlichd/plan_prices.go:45`, line 46 | `TestPlanPrices_Refusals` (`core/cmd/irrlichd/plan_prices_test.go:120`) |
| Login on the API | None. Loopback is the protection. | — | — |

## Daemon: consent and reading

| Default | Value | Set in | Pinned by |
|---|---|---|---|
| Every permission | Pending: no agent file is read or changed. The daemon only looks for running agent processes, to know which agents to ask about (`core/application/services/permission_service.go:24`). | `core/adapters/outbound/filesystem/permission_store.go:41` | `TestPermissionServiceFreshStateIsAllPendingAndInert` (`core/application/services/permission_service_test.go:189`), `TestPermissionStoreMissingFileIsEmptySet` (`core/adapters/outbound/filesystem/permission_store_test.go:11`) |
| Permission mode | `ask` | `core/domain/config/config.go:188` | `TestDaemonStartupSmoke` (`core/cmd/irrlichd/daemon_smoke_test.go:42`) starts a real daemon and checks it |
| Permissions that need a person, in grant-all mode | Stay pending | `core/application/services/permission_service.go:412` | `TestGrantAll_LeavesAnExplicitGrantPermissionUnanswered` (`core/application/services/permission_explicit_grant_test.go:34`) |
| Grant-all with an isolated state directory, writing to the user's real agent files | Refused. `IRRLICHT_ALLOW_SHARED_CONFIG_WRITES=1` allows it. | `core/domain/config/config.go:203` | `TestSharedConfigGate_RefusesTheUsersRealConfigAndNamesIt` (`core/application/services/permission_shared_config_gate_test.go:62`) |
| Hook request without consent | Refused before the body is read | `core/adapters/inbound/agents/hookjson/decode.go:243` | `TestDecodeConfined_RefusesBeforeReadingAnything` (`core/adapters/inbound/agents/hookjson/consent_test.go:194`) |
| Hook body size | 1 MiB at most | `core/adapters/inbound/agents/hookjson/decode.go:49` | `TestDecodeConfined_OversizedBodyIsRefused` (`core/adapters/inbound/agents/hookjson/decode_test.go:237`) |
| Path in a hook body | Must stay inside the agent's own directory | `core/adapters/inbound/agents/hookjson/confine.go:308` | `TestConfine_RejectionReasons` (`core/adapters/inbound/agents/hookjson/confine_test.go:31`) |
| Agent databases | Opened read-only | `core/pkg/sqlitero/sqlitero.go:86` | `TestOpen_CannotWriteOrCreate` (`core/pkg/sqlitero/sqlitero_test.go:48`) |
| Numbers-only folders (`privacy.json`) | None listed, so sessions keep short excerpts of their text | `core/adapters/outbound/filesystem/numbers_only_folders.go:63` | `TestLoadNumbersOnlyFolders_Off` (`core/adapters/outbound/filesystem/numbers_only_folders_test.go:209`) |
| A `privacy.json` that cannot be read | Every session keeps numbers only | The same function | `TestLoadNumbersOnlyFolders_BrokenCoversAll` (`core/adapters/outbound/filesystem/numbers_only_folders_test.go:226`), `TestNumbersOnlyFolder_UnreadableSettings` (`core/cmd/irrlichd/numbers_only_live_daemon_test.go:212`) |
| A session whose folder is not known, while a folder is listed | Keeps numbers only | `core/application/services/numbers_only.go:71` | `TestNumbersOnlyGate_Reasons` (`core/application/services/numbers_only_test.go:53`) |
| Labels from Herdr panes, and state on them | Neither is read or written until its permission is granted, and grant-all mode grants neither | `core/adapters/inbound/agents/processlifecycle/herdrtokens_permission.go:35`, line 51 | `TestDaemonReadsNoLabelsUnlessGranted` (`core/cmd/irrlichd/herdr_labels_live_daemon_test.go:57`), `TestDaemonWritesNothingToHerdrUnlessGranted` (`core/cmd/irrlichd/herdr_pane_state_live_daemon_test.go:208`) |
| Record of what agents accessed (#2375) | Off until its permission is granted, and its names until theirs is. Grant-all mode grants neither. Taking one back deletes what it allowed. | `core/adapters/inbound/access/permission.go:30`, line 47 | `TestConsentCatalog_ExplicitGrantPermissionsSurviveGrantAll` (`core/cmd/irrlichd/explicit_grant_test.go:21`), `TestAccessRecord` (`core/cmd/irrlichd/access_live_daemon_test.go:124`) |
| Who can read that record | Loopback callers only, and refused when asked from another website | `core/cmd/irrlichd/access.go:55`, `core/adapters/inbound/access/handler.go:32` | `TestAccessRoutesAnswerLoopbackOnly` (`core/cmd/irrlichd/access_live_daemon_test.go:282`), `TestHandlers` (`core/adapters/inbound/access/access_test.go:44`) |
| Session recording | Off. `--record` or `IRRLICHT_RECORD=1` turns it on. | `core/cmd/irrlichd/main.go:77` | `TestRecordTrace` (`core/cmd/irrlichd/record_trace_test.go:19`) |

## Daemon: what leaves the machine

| Default | Value | Set in | Pinned by |
|---|---|---|---|
| Publishing to a relay | Off until an address is set | `core/cmd/irrlichd/startup.go:75` | `TestPublishControllerEmptyURLActsAsOff` (`core/adapters/outbound/relay/controller_test.go:95`), `TestPublishStatusEndpoint_Disabled` (`core/cmd/irrlichd/publish_status_endpoint_test.go:41`) |
| Usage history in what is published | **On** once publishing is on, by decision of the owner. Turn it off with *Share history* in the app or `IRRLICHT_RELAY_HISTORY=0`. A value that cannot be read means off. | `core/adapters/outbound/relay/history_switch.go:48` | `TestRelayHistoryWithNothingSet` (`core/cmd/irrlichd/relay_history_test.go:127`), `TestHistorySwitchStartValue` (`core/adapters/outbound/relay/history_switch_test.go:21`) |
| Quota requests with a credential | Off until their permission is granted | `core/adapters/outbound/filesystem/permission_store.go:41` | `TestPermissionServiceFreshStateIsAllPendingAndInert` (`core/application/services/permission_service_test.go:189`), `TestMistralVibeAPI_SweeperIsGatedOnTheDaemonsGrant` (`core/cmd/irrlichd/mistralvibe_effects_test.go:137`) |
| Running the user's own Claude Code to ask for its weekly limits per model | Off until its permission is granted, and grant-all mode does not grant it | `core/adapters/outbound/claudeusage/permission.go:50` | `TestClaudeModelLimits_EndToEnd` (`core/cmd/irrlichd/claudeusage_effects_test.go:238`), `TestClaudeModelLimits_GrantAllGrantsNothing` (line 330) |
| Where such a request may go | A fixed list of HTTPS addresses | `core/adapters/outbound/accountquota/transport.go:137` | `TestHTTPTransport_UnknownDestinationRefusedBeforeAnyDial` (`core/adapters/outbound/accountquota/transport_test.go:313`), `TestNewHTTPTransport_RejectsNonHTTPS` (line 338) |
| Redirects of such a request | All refused | `core/adapters/outbound/accountquota/transport.go:62` | `TestHTTPTransport_RefusesCrossHostRedirect` (`core/adapters/outbound/accountquota/transport_test.go:87`) |
| Download of the public price table | On. It is fetched from GitHub and carries no user data. | `core/pkg/capacity/remote.go:21` | — |

## Files

| Default | Value | Set in | Pinned by |
|---|---|---|---|
| Daemon log | Folder `0700`, file `0600` | `core/adapters/outbound/logging/logger.go:58`, line 66 | `TestLogger_FilePermissions` (`core/adapters/outbound/logging/logger_test.go:105`) |
| Daemon log rotation | A new file at 10 MiB, five older ones kept | `core/adapters/outbound/logging/logger.go:15`, line 16 | `TestLogger_RotatesAtTenMiB` (`core/adapters/outbound/logging/logger_test.go:53`), `TestLogger_KeepsFiveRotatedFiles` (line 83) |
| `permissions.json` | Folder `0700`, file `0600` | `core/adapters/outbound/filesystem/permission_store.go:65`, line 73 | None |
| `plans.json`: prices entered for a plan, account id and plan name | Folder `0700`, file `0600` | `core/adapters/outbound/filesystem/plan_store.go:57`, line 64 | `TestPlanStore_RoundTrip` (`core/adapters/outbound/filesystem/plan_cost_test.go:342`) pins the file |
| Log of the quota readings | Folder `0700`, files `0600`, rows kept for 400 days | `core/adapters/outbound/filesystem/quota_log.go:107`, line 201 | `TestQuotaLog_FilesAreForTheUserOnly` (`core/adapters/outbound/filesystem/quota_log_test.go:293`), `TestQuotaLog_KeepsRowsFor400Days` (line 226) |
| `finished-sessions.json`: final figures of sessions that ended in a herdr pane | Folder `0700`, file `0600`, figures kept for 10 minutes | `core/adapters/outbound/filesystem/finished_sessions.go:153`, line 156 | `TestSessionDetector_AnEndedSessionsUsageLeavesTheDiskUnasked` (`core/application/services/session_detector_finished_session_test.go:118`) pins the 10 minutes, not the file mode |
| `access/`: record of what agents accessed | Folder `0700`, files `0600`, deleted 30 days after a session's last access | `core/adapters/outbound/filesystem/access_store.go:58`, line 66, `core/application/services/access_recorder.go:18` | `TestAccessStore` (`core/adapters/outbound/filesystem/access_store_test.go:21`), `TestAccessRecorder_ExpiresAndForgets` (`core/application/services/access_recorder_test.go:292`) |
| Daemon socket folder | `0700` | `core/cmd/irrlichd/startup_http.go:139` | None |
| Session recordings (off by default) | Folder `0755`, files `0644`: other local users can read them if the folders above allow it | `core/adapters/outbound/recorder/jsonl.go:45`, line 70 | None |

## macOS app

| Default | Value | Set in | Pinned by |
|---|---|---|---|
| Address of a daemon the app starts | `127.0.0.1` | `platforms/macos/Irrlicht/Managers/DaemonManager.swift:233` | `testBundledDaemonURLNilInTestHost` (`platforms/macos/Tests/DaemonManagerTests.swift:161`) checks it on the process the app asks for |
| Relay settings inherited from the environment | Removed before the daemon starts | `platforms/macos/Irrlicht/Managers/DaemonManager.swift:107` | `testBuildDaemonEnvStripsInheritedRelayVars` (`platforms/macos/Tests/DaemonManagerTests.swift:55`) |
| Reading from a relay, and publishing to one | Both off | `platforms/macos/Irrlicht/Managers/SessionManager.swift:407`, line 409 | None |
| *Share history* when publishing | Not set, which leaves it to the daemon: on | `platforms/macos/Irrlicht/Managers/PublishClient.swift:60` | `testHistoryChoiceIsSentOnlyOnceTheUserMadeOne` (`platforms/macos/Tests/PublishClientTests.swift:34`) |
| Relay token | In the Keychain, on this device only | `platforms/macos/Irrlicht/Managers/KeychainStore.swift:242` | The attribute check in `platforms/macos/Tests/SystemKeychainBackendAttributeTests.swift:39` |
| Update checks | On, over HTTPS | `platforms/macos/Irrlicht/Resources/Info.plist:41`, line 37 | None |
| Key that updates must be signed with | Built into the app | `platforms/macos/Irrlicht/Resources/Info.plist:39`; for releases `tools/build-release.sh:653` | None |

## Relay

These are the defaults of `irrlichtrelay serve` started by hand.

| Default | Value | Set in | Pinned by |
|---|---|---|---|
| Listening address | `127.0.0.1:7839` | `core/cmd/irrlichtrelay/serve_flags.go:78` | `TestServeFlagDefaults` (`core/cmd/irrlichtrelay/serve_defaults_test.go:9`) |
| Tokens (`--auth`) | **Off.** Always turn them on with `--auth tokens-file`. | `core/cmd/irrlichtrelay/serve_flags.go:81` | `TestServeFlagDefaults` |
| Allowed browser origins (`--origin-allowlist`) | Loopback origins only, on any port. A list replaces them: to open the dashboard under another host name, put that name in it. Clients that send no `Origin`, such as the daemon, are not checked. | `core/cmd/irrlichtrelay/serve_flags.go:84`; applied in `core/cmd/irrlichtrelay/hub_admission.go:49` | `TestOriginChecker` (`core/cmd/irrlichtrelay/hub_test.go:547`), `TestDefaultFlagsAcceptLoopbackOriginsOnly` (line 586) |
| TLS | **Off.** Use a TLS proxy, or `--tls-cert` and `--tls-key`. | `core/cmd/irrlichtrelay/serve_flags.go:79` | `TestServeFlagDefaults` |
| Listening beyond loopback without tokens | Refused. `--allow-unauthenticated` permits it, with a warning in the log. | `core/cmd/irrlichtrelay/serve_flags.go:127` | `TestRelayRefusesNetworkBindWithoutTokens` (`core/cmd/irrlichtrelay/exposure_live_test.go:15`), `TestRefuseExposureWithoutAuth` (line 63) |
| Connections | 256 in total, 32 per address | `core/cmd/irrlichtrelay/hub_admission.go:30` | `TestRelayRejectsOverGlobalCap` (`core/cmd/irrlichtrelay/caps_test.go:56`) and `TestRelayRejectsOverPerIPCap` (line 68) pin the behaviour, `TestServeFlagDefaults` the numbers |
| Message size from a client | 1 MiB at most | `core/cmd/irrlichtrelay/hub_admission.go:30` | `TestRelayRejectsOversizedFrame` (`core/cmd/irrlichtrelay/caps_test.go:150`) pins the behaviour, `TestServeFlagDefaults` the number |
| Stored tokens | Hashed, file `0600` | `core/cmd/irrlichtrelay/tokens.go:85` | `TestTokensFileHashedAtRest` (`core/cmd/irrlichtrelay/tokens_test.go:95`), `TestTokensFileMode0600` (line 116) |
| History kept for the daemons | In memory only; 300,000 rows per machine, 1,000,000 in total, and 5,000,000 values for one machine in an answer | `core/cmd/irrlichtrelay/usage_store.go:34` | `TestRelayHistoryIsNeverOnDisk` (`core/cmd/irrlichtrelay/usage_log_test.go:1050`) and `TestUsageStoreLimits` (line 687) pin the behaviour, not the numbers |
| Phone notifications | Off while tokens are off | `core/cmd/irrlichtrelay/push_handlers.go:142` | `TestPushRequiresAuthGuard` (`core/cmd/irrlichtrelay/push_handlers_test.go:161`) |
| Host names answered without tokens | Loopback, the `--addr` host, the address a request arrives on, and the hosts in `--origin-allowlist` and `--public-url`. With tokens on, any name. | `core/cmd/irrlichtrelay/hostcheck.go:18` | `TestRelayServesKnownHostsOnly` (`core/cmd/irrlichtrelay/hostcheck_live_test.go:81`), `TestRelayWithTokensServesAnyHost` (line 138), `TestHostPolicyAllows` (`core/adapters/outbound/httputil/hostpolicy_test.go:13`) |

An installation with `relay.sh` differs: it turns tokens on, listens on loopback
and runs under its own restricted system user (`site/relay.sh:541`, line 536).
With `--domain` or `--tailscale` it also sets up TLS in front of the relay and
limits browser origins to the public host name (line 524).
`tools/lib/relay-install_test.sh` runs that installer.

## Companions

| Default | Value | Set in | Pinned by |
|---|---|---|---|
| VS Code extension: daemon address | Loopback only; anything else falls back to the default | `platforms/vscode/src/config.ts:8` | The reject table in `platforms/vscode/test/unit/config.test.ts:50` |
| VS Code extension: what its panel may load | The daemon's page and its own script | `platforms/vscode/src/webviewHtml.ts:23` | `platforms/vscode/test/unit/webviewHtml.test.ts:22`, line 27 |

## Weaker than they could be

Four defaults are looser than the rest: the relay's tokens and TLS, the history
that is published along with the sessions, and the file mode of recordings.
`relay.sh` tightens the first two: it always turns tokens on, and it sets up TLS
when it is used with `--domain` or `--tailscale`. Each machine can turn the third
off. The last one matters only to people who turn recording on. The rows marked
"None" are the places where a test is missing.
