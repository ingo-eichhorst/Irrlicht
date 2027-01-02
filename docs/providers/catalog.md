# Provider billing-product census

Part of epic #1977 (bounded attribution track). This is #2006's deliverable:
the candidate catalog of billing products, built by importing six pinned OSS
repositories' provider lists, plus the command that recounts it from the
same committed data every time. Nothing here is a roadmap commitment — a
census entry is not a decision to integrate that provider (#1977 §5).

**Non-goals** (from issue #2006): no provider implementation, no credential
read, no outbound request to any provider, no parser, no change under
`core/` or `platforms/`, and no change under `replaydata/agents/`. This
catalog intentionally lives under `docs/`, not `replaydata/providers/` — see
"Why `docs/`, not `replaydata/providers/`" below.

## How to regenerate the count

```sh
tools/provider-census.sh
```

The command reads every file in [`docs/providers/sources/`](sources/), one
per pinned source below, validates each one's schema, confirms every
source's pinned revision still answers at its `check_url` (skip with
`--offline`), and sums entry counts across `kind: "provider-list"` sources
into one total. **The count is never hand-typed here or anywhere else in
this file** — `tools/lib/provider-census_test.sh`'s vacuity guard greps this
document's stated figure and fails the `tools` preflight gate if it and the
command's live count ever disagree.

Real run, captured 2026-09-20 against the pinned revisions listed below
(network reachability check included, i.e. NOT `--offline`):

```
provider-census: sources read from docs/providers/sources
provider-census:   aiquokka             provider-list  entries=9    (counted)
provider-census:   codexbar             provider-list  entries=68   (counted)
provider-census:   herdr-agent-quota    provider-list  entries=10   (counted)
provider-census:   herdr-agent-usage    reference      entries=6    (excluded from total — see notes)
provider-census:   llm-usage            provider-list  entries=5    (counted)
provider-census:   openusage            provider-list  entries=36   (counted)
provider-census: TOTAL candidate billing-product mentions across provider-list sources: 128
```

**128** candidate billing-product mentions across 5 `provider-list` sources
(9 + 68 + 10 + 5 + 36), from `tools/provider-census.sh`, 2026-09-20. This is
raw mentions, not deduplicated distinct products: the same underlying
product (e.g. "claude", "codex", "grok") appears under multiple sources by
design — #1977 itself notes "one provider can sell several products [and]
one model family can be served through several billing providers." A
dedup/cross-reference pass needs human judgment neither this ticket nor its
command performs; the per-candidate table below tags every row with its
source instead, so a reader can see the overlap directly.

## Result states

Four, kept distinct (#1977 §5, issue #2006 §1.2): `unassessed`,
`fixture-verified`, `live-verified`, `source-specific unavailable`. **Every
entry in this census is `unassessed`.** Nothing in this ticket (#2006) is
`fixture-verified` or `live-verified` — no probe of any kind ran here.
Reading a public repository at a pinned revision, which is all this ticket
did, is *source-verified* at best, a label for evidence quality, not one of
the four result states — it belongs in a candidate's evidence trail, not in
its `state` column. A blocked or failed probe is not a capability verdict
either; this census makes no such claim, positive or negative, about any
candidate.

## Coding plans looked at for #2010, 2026-12-25

Issue #2010 names four coding plans. Three are built, and their evidence is in
their manifests: Z.ai ([`zai`](../../replaydata/providers/zai/manifest.json)),
MiniMax ([`minimax`](../../replaydata/providers/minimax/manifest.json), from its
documentation only) and, since #2367, Kimi
([`kimi`](../../replaydata/providers/kimi/manifest.json), only from published
clients and from answers that others published). Qwen is not built. This section
says what is open for Kimi, and why Qwen is not built; their census rows below
stay `unassessed`.

**A blocked probe is not a statement that the provider has no quota source.**
It says what was asked, how, and what was missing.

Every probe below ran at 2026-12-25T11:27:56Z with curl 8.7.1, one GET per
address, without a key or a cookie. They show that a route exists and how it
refuses, not what an account would get:

```sh
curl -q -sS --max-time 15 --max-redirs 0 \
  -A "Mozilla/5.0 (compatible; route-probe/1.0)" -H "Accept: application/json" <url>
```

### Kimi (Kimi Code)

| | |
|---|---|
| Route | `GET https://api.kimi.com/coding/v1/usages` (China), `GET https://api.kimi.ai/coding/v1/usages` (overseas), bearer token |
| Source, with version | Kimi's own CLI only: [`MoonshotAI/kimi-code`](https://github.com/MoonshotAI/kimi-code) at `fb9d7e33f5c6e99e42efe91226c3baefe047495a`, `packages/account/src/managed-usage.ts`. Its documentation, the `docs/` folder there, does not name the route. Kimi's other pages were not searched |
| Probe | Both addresses: 401, `{"error":{"message":"Invalid Authentication","type":"invalid_authentication_error"}}` |
| Seen here | No real answer: nobody here had a plan. Everything about the answer is `fixture-verified` |
| Seen by others | Three users of CodexBar published the answer that their Kimi Code API key got: [3694](https://github.com/steipete/CodexBar/issues/3694) on `api.kimi.com`, 2026-09-16, [3754](https://github.com/steipete/CodexBar/issues/3754) and [4306](https://github.com/steipete/CodexBar/issues/4306) on `api.kimi.ai`, 2026-09-19 and 2026-10-06. Each has used ratios and counters. In each the 5-hour ratio is 0 while the counter says 25, 1 and 100 of 100. The second says that the counters agree with Kimi's website |
| What the answer holds | Used ratios: `usages.{limit_5h, limit_7d, limit_month_total, limit_month_code}`, each with `used_ratio` and `reset_time`. The current CLI reads only these. Counters: `usage` (weekly) and `limits[]`. The archived CLI (`MoonshotAI/kimi-cli` at `9ab1286b8fe4e6bcd116949a27ce5e0ac3389c82`, `src/kimi_cli/ui/shell/usage.py`) and [codeburn](https://github.com/getagentseal/codeburn) (`src/quota/kimi.ts` at `6c231cd0`) read only these. What the server sends today is open |
| What Irrlicht shows | The ratio or the counter, whichever the answer has for a limit, and the higher one when it has both. CodexBar does the same. A limit whose two figures cannot both be read, or reset more than a minute apart, is left out. An answer with neither is refused |
| Key | Open: whether the console API key in a Claude Code settings file works here today. It did for the three users above, CodexBar recommends it for this route (`docs/kimi.md` at `4fe80b9893462a85ea3a472f76afdcba2d913a27`), and the contributor of [getagentseal/codeburn#1211](https://github.com/getagentseal/codeburn/pull/1211) reports the same. The current CLI sends its OAuth token |
| What would settle it | One GET of the route with a console API key. The command is in the manifest |
| Terms | See "Terms of the undocumented addresses" below |

Kimi's pay-as-you-go platform is a separate product on other hosts
(`api.moonshot.ai`, `api.moonshot.cn`), and its balance is not the plan's quota.

### The Z.ai and Kimi plans on Pi, for #2396

[Pi](https://github.com/earendil-works/pi) has both plans as providers of its
own, `zai` and `kimi-coding`, so a Pi session needs no changed address. The
quota addresses and the answers are the ones above. What is new is which session
gets a reading, and where its login comes from.

| | |
|---|---|
| Source, with version | The installed package of Pi 1.12.0, read on 2027-01-02, and one run of it per provider on that day, with made-up logins and a loopback stand-in for the provider |
| Session | One whose own transcript names the provider. Pi writes `provider` into each `model_change` line and into each answer, and the later one counts. The name of the agent is never enough |
| Login | The entry of that provider in Pi's `auth.json`. For `zai` an API key. For `kimi-coding` an API key or a sign-in, whose access token is used until the time in `expires`. Irrlicht renews nothing, so an expired sign-in shows no quota until Pi has renewed it |
| Address | Pi sends `zai` to `https://api.z.ai/api/coding/paas/v4` and `kimi-coding` to `https://api.kimi.com/coding/v1`. When `models.json` names another address for the provider or one of its models, or a header that replaces the login, nothing is sent and no quota is shown. That includes `api.kimi.ai` and the pay-as-you-go path of `api.z.ai` |
| Seen here | No real answer with a login that Pi stores: nobody here had a plan. This path is `fixture-verified` |
| Not seen by Irrlicht | An address that a Pi extension sets in its code, and a key given with `--api-key`. The quota shown is then the one of the stored login |
| Not read | A key that Pi takes from an environment variable or from a command, the provider `zai-coding-cn`, and sessions kept outside the `sessions` folder of Pi's own directory |
| What would settle it | One run of the test that each manifest names, by a person with the plan |

### Qwen (Alibaba Cloud Model Studio: Coding Plan, Token Plan)

| | |
|---|---|
| Route | None that Alibaba documents or its own CLI uses with the plan key (`sk-sp-`), the one a Claude Code settings file holds. One third-party lead, below |
| Source, with version | Alibaba's own CLI, [`modelstudioai/cli`](https://github.com/modelstudioai/cli) at `69a899146aa3089bcf399953cc527ef7f6772957`, reads both plans' usage with a console login (`auth: "console"`, `packages/commands/src/commands/usage/coding-plan.ts` and `token-plan.ts`). The Token Plan API takes AccessKey signatures and [says it does not support a bearer API key](https://help.aliyun.com/zh/model-studio/token-plan-api-authentication) |
| Probe | The console gateway behind the CLI, `https://modelstudio.console.alibabacloud.com/data/api.json?action=zeldaEasy.broadscope-bailian.codingPlan.queryCodingPlanInstanceInfoV2&product=broadscope-bailian&api=queryCodingPlanInstanceInfoV2`, and the same query on `bailian.console.aliyun.com`: 200, `"code":"ConsoleNeedLogin"`. The CLI sends a POST, so this shows only that the gateway wants a login |
| Third-party lead | CodexBar (`steipete/CodexBar` at `4fe80b9893462a85ea3a472f76afdcba2d913a27`, `docs/alibaba-coding-plan.md`) has a secondary mode that sends an API key as a bearer token to the same console gateway. It says that some China accounts still get `ConsoleNeedLogin` there. Not tried here |
| Why it is not built | Every quota source of Alibaba's own that was found needs a console login or an AccessKey, and Irrlicht reads neither. Whether the gateway takes a plan key is unproven, and the terms below speak against trying one |
| What would settle it | A documented route for the plan key, an answer of the gateway to a plan key that its owner chose to send, or a decision to read the console through a browser session, as #2012 did for Mistral |
| Terms | The [Coding Plan page](https://www.alibabacloud.com/help/en/model-studio/coding-plan) says "API calls are strictly prohibited: The plan can only be used in coding tools". So the plan key was not to be tried on undocumented routes |

## GitHub Copilot, for #2011, 2026-12-25

Built. The evidence is in its manifest,
[`github-copilot`](../../replaydata/providers/github-copilot/manifest.json). Its
three census rows below stay `unassessed`, like those of the other built
providers: the table repeats what the pinned sources listed.

| | |
|---|---|
| Route | `GET https://api.github.com/copilot_internal/user`, bearer token of a GitHub login. GitHub does not document it |
| Source, with version | Two published clients of GitHub and Microsoft type the answer, read on 2026-12-25: [`microsoft/vscode`](https://github.com/microsoft/vscode) at `6fe227983f68a2701f50dec21349805b388c7958` (`src/vs/base/common/defaultAccount.ts`, `src/vs/workbench/services/chat/common/chatEntitlementService.ts`) and [`github/copilot-sdk`](https://github.com/github/copilot-sdk) at `a2431e0a31acfc89785111a7027234228e41f463` (`nodejs/src/generated/rpc.ts`) |
| Probe | One answer for **Copilot Free**, 2026-12-25 11:38 UTC, by the maintainer with `gh api` and their own login. [The record](../../core/adapters/outbound/copilotaccountapi/testdata/live_probe_2026-12-25_copilot_free.json) names its gaps: the list of all field names is missing, one part of the paste was cut, and nothing had been used. `live-verified` therefore means Copilot Free. Every paid plan is `fixture-verified`, from the published types |
| Product | From `access_type_sku` and `copilot_plan` together. `copilot_plan` alone said `individual` for Copilot Free, and VS Code reads the same word as Copilot Pro. The skus of the paid plans come from a table of answers that VS Code makes up for its own testing. That table has `free` as the `copilot_plan` of Copilot Free, where the recorded answer had `individual`, so it can be wrong about the others too. An unknown pair shows nothing |
| Unit | From `token_based_billing`: AI credits, or premium requests, which GitHub's documentation keeps for older yearly plans. The bucket `premium_interactions` keeps its name when it counts AI credits, so the name says nothing |
| Payer | Shown only for a plan the user bought, or Copilot Free. A Business or Enterprise allowance is pooled, so its figure can be about colleagues. Whether to show one is the maintainer's to decide |
| Session | Shown only while the session's transcript has Copilot's own cost counter (`totalNanoAiu`) rise after the last model change, with no subagent at work since the reading before: the counter is the whole session's, and a subagent can run on another model. A session on the user's own model key leaves it at 0. A plan billed in premium requests may not raise it either; it would then show nothing |
| Account | Not proven. Irrlicht reads the login the GitHub CLI stores. The Copilot CLI uses that login only when it has nothing before it: [its order](https://docs.github.com/en/copilot/how-tos/copilot-cli/set-up-copilot-cli/authenticate-copilot-cli) is `COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN`, its own stored login, then `gh auth token`. No transcript says which one a session used. So the link is the user's word, given with the grant, and recorded as `user-asserted` |
| What can stop it | VS Code's source asks for a login with `read:user` or `user:email`, and says that the route answers 404 to one without. The probe's login worked, but its scopes were not recorded. A login that lacks them shows no quota, and the log says `status 404` |
| Not used | GitHub's [documented billing API](https://docs.github.com/en/rest/billing/usage) returns usage only: no allowance, no plan and no reset. The Copilot SDK documents a quota call, `account.getQuota`, marked experimental, that keeps the login inside the CLI. It needs a running `copilot` process, and names no plan and no payer |
| Terms | GitHub's [Terms of Service](https://docs.github.com/en/site-policy/github-terms/github-terms-of-service), section H, allow API use through a third party's product and forbid excessive requests. No clause that names this route was found. The terms for Business and Enterprise were not read |

## Antigravity, for #2366, 2027-01-01

Built. The evidence is in its manifest,
[`google`](../../replaydata/providers/google/manifest.json). The census rows for
`antigravity` below stay `unassessed`, as for the other built providers.

| | |
|---|---|
| Route | The user's own `agy usage --json`. `agy` asks Google with its own login; Irrlicht sends no request and reads no credential |
| Source, with version | agy's documentation, [`/usage`](https://antigravity.google/docs/cli/commands/usage), "Checking usage from your shell", read on 2027-01-01. It says "For scripts, add `--json`", and that the models of a group share a weekly and a five-hour limit |
| Probe | `agy` 1.6.7 on macOS with a **Starter** account, 2027-01-01: exit 0, one JSON object of 931 bytes, one bucket (`gemini-weekly`). Without a login: exit 1 and nothing on standard output |
| Paid plans | Not seen. The ids `gemini-5h`, `3p-weekly` and `3p-5h` are from an answer that [codeburn](https://github.com/getagentseal/codeburn) recorded (`tests/fixtures/antigravity-quota-216/summary.json` at `6c231cd0`, MIT). That answer came from the local server of Antigravity 2.16.0, which uses other field names, so those windows are `fixture-verified` |
| Side effects | `agy` rewrote its token file and `cache/onboarding.json` below `~/.gemini`. No file of a conversation changed. Each run writes a log that names the account into `~/.gemini/antigravity-cli/log`, unless `--log-file` sends it elsewhere; Irrlicht sends it to `/dev/null` |
| Session | One that is open in an `agy` process, by the model it uses: the `gemini-` limits for a Gemini model, the `3p-` ones for a Claude or GPT model, none for any other. Each of the two groups is a chip of its own. A conversation of the desktop app shows none, because nothing shows that the app uses the same login |
| Account | Not proven. The answer names no account and no plan. The link is the user's word, given with the grant, and recorded as `user-asserted` |
| Terms | The [terms](https://antigravity.google/terms) forbid using Antigravity's login "directly within third-party software" and permit "running the unmodified Antigravity harness through its supported interfaces", with "calling it as a tool or subagent from another harness" and headless mode as examples. The [FAQ](https://antigravity.google/docs/faq) says the same |
| Against it | Two answers in Google's forum on 2026-11-23 say that an app which runs `agy -p /usage` is "not supported under consumer plans" ([1](https://discuss.ai.google.dev/t/203283), [2](https://discuss.ai.google.dev/t/203369)); the second adds that polling it "carries risk under our Terms of Service and automated abuse protections". [A third](https://discuss.ai.google.dev/t/208545), of 2026-12-09, calls running `agy -p` from another harness permitted. `agy usage` gives the same output as `agy -p "/usage"`. The permission text names this risk |
| When it runs | While a conversation that can show a reading is in use: it appeared, or its transcript grew, within about the last 10 minutes. At most every 5 minutes after a good answer. A limit changes when it is used, and one of the forum answers warns about polling, so a conversation that is only open gets one run after the grant and one after each start of the daemon, and keeps its reading. When a window of that reading resets, the clients draw it dimmed and say that it is older than the current window |

## Claude's weekly limits per model, for #2410, 2027-01-02

Built, as a second source beside Claude Code's status line, which names only the
5-hour and the general weekly limit. The evidence is in the manifest
[`anthropic`](../../replaydata/providers/anthropic/manifest.json). The census
rows for `claude` below stay `unassessed`, as for the other built providers.

| | |
|---|---|
| Route | The user's own `claude`, in the mode in which another program drives it (`-p --input-format stream-json --output-format stream-json`), and one control request, `get_usage`. Claude Code asks Anthropic with its own login; Irrlicht sends no request and reads no credential |
| Source, with version | The types of Anthropic's own SDK, `@anthropic-ai/claude-agent-sdk` 0.3.358, read on 2027-01-02. They mark the request as experimental. They also have a list `model_scoped` of the same limits, which Irrlicht does not use, because it has no kind to tell a weekly limit by |
| Probe | Claude Code 2.1.358 on macOS with a subscription, 2027-01-02: exit 0 after 0.5 s, an answer of 3364 bytes with three limits (`session`, `weekly_all`, and one `weekly_scoped` for Fable). In an empty configuration folder: exit 0, and `rate_limits` is `null` |
| Names | The server's own, in `scope.model.display_name`. No list of them is kept. The older fields `seven_day_opus` and `seven_day_sonnet` were `null` |
| Side effects | No transcript, no project entry, and hooks in the settings file of the configuration folder did not run. Claude Code writes files of its own: in an empty configuration folder its first `.claude.json` with a backup, and it may renew its login. The permission text says so |
| Session | One on a model whose id has the limit's name in it, word for word: `Fable` is for `claude-fable-5-2`. Its own status line must have shown that the subscription pays, and its account must be confirmed. Any other session shows no limit of a model |
| Account | The answer is not read for it. Irrlicht compares the login of the configuration folder before and after the run with the account of the session |
| Seen here | One account with one limit for a model. Two limits, and a name of more than one word, are `fixture-verified` |
| Terms | Anthropic's [legal page](https://code.claude.com/docs/en/legal-and-compliance), as quoted in #2410, says that developers "may not collect, store, or intermediate Claude.ai credentials or session tokens". That rules out sending the login to Anthropic's usage address, as some other tools do. The page does not restrict a user who runs the unmodified Claude Code with their own subscription |
| Not used | `claude -p "/usage"`, which gives the same limits in a documented form. It took 10 to 18 seconds, because it also reads the local transcripts |
| When it runs | At most every 5 minutes for one account, also after a failure, and only while a session of that account is in use, which is until 10 minutes after its transcript last grew. Claude Code's documentation says that the address behind the request is itself rate limited |
| What would settle the rest | One run of the test that the manifest names, by a person whose plan has limits for two models |

## Terms of the undocumented addresses, 2026-12-27

Five quota readings use an address that the provider's documentation does not
list. This is what the providers' terms say about it, read by a coding agent and
not by a lawyer. No passage names the read itself. The permission text of each
reading tells the user that the provider may block it or act against the account.

| Provider | What its terms say | Documentation searched |
|---|---|---|
| Mistral | Forbidden is to "use any method to extract any content from the Mistral AI Products other than as permitted through the Mistral AI Products" (the [consumer terms for the EU](https://legal.mistral.ai/terms/eu-consumers-terms-of-service), item (f); the consumer terms for other countries and the commercial terms have the same item) | `docs.mistral.ai/llms-full.txt`: no `api-ui`, no `vibeUsage` |
| Meta | The key of a coding subscription "is for use only with the coding harness" and "may not be used to access the Services outside the coding harness or to circumvent your subscription's usage limits or billing" ([Meta Model API terms](https://dev.meta.ai/legal/terms-of-service), section 3.2, last updated 2026-12-02). Irrlicht sends the login that Muse Code stores, and the answer it reads holds that key, which it drops | The 204 pages in `dev.meta.ai/llms.txt`: no `muse-code/key` |
| Z.ai | Forbidden are "automated means to access this service [...] for the purpose of accessing, obtaining, or monitoring any unauthorized data" ([terms of use](https://docs.z.ai/legal-agreement/terms-of-use)). The quota of the GLM Coding Plan is for use in supported tools. In favour of the read: Z.ai's [usage plugin for Claude Code](https://docs.z.ai/devpack/extension/usage-query-plugin) calls the same address (`zai-org/zai-coding-plugins` at `0446d0bb0bc5`, `query-usage.mjs`), and its coding agent describes it with an API key as the login (`zai-org/ZCode` at `82a618d43999`, `docs/coding-plan-quota-remaining-api.md`) | `docs.z.ai/llms-full.txt`: no `quota/limit` |
| GitHub | See "GitHub Copilot, for #2011" above | As above |
| Kimi | "Kimi Code subscriptions are for interactive use only" ([community guidelines](https://www.kimi.com/code/docs/en/kimi-code/community-guidelines.html), read on 2026-12-25). Whether a usage query counts is not established. Kimi's terms of service were not read. In favour of the read: Kimi's own coding agent calls the same address | Only the documentation of its coding agent, the `docs/` folder of `MoonshotAI/kimi-code` at `fb9d7e33f5c6`, on 2027-01-01: no `usages` |

## Why `docs/`, not `replaydata/providers/`

Issue #2006 §9 raised this as an open question; the triage comment settled
it: `replaydata/providers/` did not exist at the epic's inspected revision
(`6427a2c55`), and `prov(factory)` (#2008) is the ticket that designs that
manifest's layout — committing to it here would have fixed the shape before
its owner existed. A document plus a machine-readable list under `docs/` is
reversible. `replaydata/agents/` is untouched by this ticket, and this
catalog is deliberately kept separate from the agent scenario matrix there —
a provider limitation is not an agent capability, and vice versa
(`prov(muse-claims)` is the ticket that corrects a place this was
conflated).

**Correction, #2008.** The paragraph above originally also said that
`replaydata/providers/` "is covered by the replaydata deletion guard (#268),
which makes creating it here close to irreversible in CI terms." That was
not true of the guard as it was written. Its classification `case` in
[`.github/workflows/replaydata-deletion-guard.yml`](../../.github/workflows/replaydata-deletion-guard.yml)
had arms for `replaydata/agents/scenarios.json`,
`replaydata/orchestrators/*/scenarios/*`, `replaydata/agents/*/regressions/*`
and three `replaydata/agents/*/scenarios/*` arms (one of which, for
`assessment.json`, is itself an allow) — and nothing else; every other path
fell through to `*) : ;;`, the allow arm. So a deletion anywhere
under `replaydata/providers/` would have triggered the workflow (its `paths:`
filter is `replaydata/**`) and passed it. #2008 added the missing arm and the
matching fixture line in
[`tools/lib/replaydata-deletion-guard_test.sh`](../../tools/lib/replaydata-deletion-guard_test.sh),
so the claim is now true; it was an unverified dismissal when written.

The tree itself now exists — `replaydata/providers/` holds one manifest per
billing provider, read by `of provider verify` / `of provider status` and by
the `of validate` gate. **This census does not move into it.** The two answer
different questions: the census is an import of six pinned upstream provider
*lists*, every entry `unassessed`, and it is a research input; a manifest is a
declaration about a route Irrlicht has actually looked at, and it has to carry
evidence. The manifests reference this document rather than absorbing it —
which is exactly what #2008's triage decided. See
[`replaydata/providers/README.md`](../../replaydata/providers/README.md).

## Sources

Every source's licence was read directly at the pinned revision (not the
default-branch licence GitHub's API reports), by fetching
`raw.githubusercontent.com/<repo>/<revision>/LICENSE` — all six are MIT.
Copyright lines are preserved in [`THIRD_PARTY_NOTICES.md`](../../THIRD_PARTY_NOTICES.md).
No source code was copied into this repository; only provider/product
*names*, which this ticket's non-goals permit (`docs/providers/sources/*.json`
records names and repo paths, not upstream source text).

| id | repo | revision | kind | licence | evidence date | inspected paths |
|---|---|---|---|---|---|---|
| [`codexbar`](sources/codexbar.json) | [steipete/CodexBar](https://github.com/steipete/CodexBar) | [`b6e65a83dc47`](https://github.com/steipete/CodexBar/tree/b6e65a83dc471817b7ff7678e68e0204c9dd604f) | provider-list | MIT | 2026-09-20 | `Sources/CodexBar/Providers/`, `docs/provider.md` |
| [`openusage`](sources/openusage.json) | [janekbaraniewski/openusage](https://github.com/janekbaraniewski/openusage) | [`4f042bcbd286`](https://github.com/janekbaraniewski/openusage/tree/4f042bcbd286832a00993012f379507f66b8ea8c) | provider-list | MIT | 2026-09-20 | `internal/providers/`, `docs/site/docs/providers/` |
| [`herdr-agent-quota`](sources/herdr-agent-quota.json) | [levi-qiao/herdr-agent-quota](https://github.com/levi-qiao/herdr-agent-quota) | [`530c94b721b8`](https://github.com/levi-qiao/herdr-agent-quota/tree/530c94b721b823a480072000012984ac8660cb2e) | provider-list | MIT | 2026-09-20 | `src/providers/` |
| [`llm-usage`](sources/llm-usage.json) | [denysvitali/llm-usage](https://github.com/denysvitali/llm-usage) | [`4c6f4e8544eb`](https://github.com/denysvitali/llm-usage/tree/4c6f4e8544eb68d19b3e4416b7d83112f45077a4) | provider-list | MIT | 2026-09-20 | `providers/` |
| [`aiquokka`](sources/aiquokka.json) | [McKean/aiquokka](https://github.com/McKean/aiquokka) | [`def6ca814d8d`](https://github.com/McKean/aiquokka/tree/def6ca814d8da68aa36394a189c1bd2d918d3357) | provider-list | MIT | 2026-09-20 | `internal/`, `cmd/` |
| [`herdr-agent-usage`](sources/herdr-agent-usage.json) | [senna-lang/herdr-agent-usage](https://github.com/senna-lang/herdr-agent-usage) | [`cfd84237738c`](https://github.com/senna-lang/herdr-agent-usage/tree/cfd84237738c3e653274b4f0090cf1ab779234e8) | **reference** | MIT | 2026-09-20 | `internal/providers/`, `internal/limits/billingmode.go` |

`herdr-agent-usage` is `kind: "reference"`, not `provider-list`, and
contributes 0 to the total by design. Per issue #2006 §1.1 what this source
has to import is "its separation of agent identity and billing mode," not a
provider-billing list: `internal/limits/billingmode.go`, read at the pinned
revision, classifies each pane as `BillingSubscription` or
`BillingPayAsYouGo` from account/session evidence (e.g. for `claude`:
`~/.claude.json` `oauthAccount.billingType`, or
`CLAUDE_CODE_USE_BEDROCK`/`VERTEX`/`FOUNDRY` env flags; for `codex`: rollout
`token_count` with vs. without `rate_limits`; for `opencode`: the assistant
message's `providerID`; for `grok`: `auth.json`'s `auth_mode`). Its six
`internal/providers/` modules (claude, codex, cursor, grok, omp, opencode)
are recorded as reference entries, not counted candidates — see
[`sources/herdr-agent-usage.json`](sources/herdr-agent-usage.json)'s
`notes` field for the full evidence, including that `omp/provider.go`
registers two agent identities (`omp` and `pi`) from one module.

Per-source exclusions, all source-verified at the pinned revision (never a
copy of upstream source, only directory/package names read via the GitHub
tree API):

- `codexbar`: excludes `Sources/CodexBar/Providers/Shared/` (a shared helper
  package, not a provider).
- `openusage`: excludes `internal/providers/providerbase/` and
  `internal/providers/shared/` (helper packages, not providers).
- `aiquokka`: excludes `internal/httpx/` and `internal/usage/` (shared
  helpers, not providers).

## Per-candidate table

Generated by `tools/provider-census.sh --offline --markdown` — one row per
imported entry, tagged by source, rather than a deduplicated view (see
"How to regenerate the count" above for why). Every `state` is `unassessed`;
`next research action` names the exact source path and revision a fixture-
or live-verification probe would start from. This table is data for the
follow-on provider tickets (#2009–#2013 per the triage comment) — it is not
itself a probe, a capability declaration, or a roadmap commitment.

| product | source | kind | revision | evidence date | state | next research action |
|---|---|---|---|---|---|---|
| antigravity | aiquokka | provider-list | def6ca814d8d | 2026-09-20 | unassessed | Fixture-verify against `McKean/aiquokka`@`def6ca814d8d`: internal/; cmd/ |
| claude | aiquokka | provider-list | def6ca814d8d | 2026-09-20 | unassessed | Fixture-verify against `McKean/aiquokka`@`def6ca814d8d`: internal/; cmd/ |
| codex | aiquokka | provider-list | def6ca814d8d | 2026-09-20 | unassessed | Fixture-verify against `McKean/aiquokka`@`def6ca814d8d`: internal/; cmd/ |
| copilot | aiquokka | provider-list | def6ca814d8d | 2026-09-20 | unassessed | Fixture-verify against `McKean/aiquokka`@`def6ca814d8d`: internal/; cmd/ |
| deepseek | aiquokka | provider-list | def6ca814d8d | 2026-09-20 | unassessed | Fixture-verify against `McKean/aiquokka`@`def6ca814d8d`: internal/; cmd/ |
| grok | aiquokka | provider-list | def6ca814d8d | 2026-09-20 | unassessed | Fixture-verify against `McKean/aiquokka`@`def6ca814d8d`: internal/; cmd/ |
| kimi | aiquokka | provider-list | def6ca814d8d | 2026-09-20 | unassessed | Fixture-verify against `McKean/aiquokka`@`def6ca814d8d`: internal/; cmd/ |
| kiro | aiquokka | provider-list | def6ca814d8d | 2026-09-20 | unassessed | Fixture-verify against `McKean/aiquokka`@`def6ca814d8d`: internal/; cmd/ |
| zai | aiquokka | provider-list | def6ca814d8d | 2026-09-20 | unassessed | Fixture-verify against `McKean/aiquokka`@`def6ca814d8d`: internal/; cmd/ |
| Abacus | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| AiAnd | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Alibaba | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Amp | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Antigravity | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Augment | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| AzureOpenAI | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Bedrock | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Chutes | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Claude | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| ClawRouter | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| ClinePass | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Codebuff | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Codex | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| CommandCode | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Copilot | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Crof | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Cursor | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Deepgram | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| DeepInfra | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| DeepSeek | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Devin | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Doubao | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| ElevenLabs | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Factory | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Fireworks | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Gemini | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Grok | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Groq | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| IBMBob | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| JetBrains | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Kilo | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Kimi | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Kiro | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| LiteLLM | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| LLMProxy | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| LongCat | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Manus | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| MiMo | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| MiniMax | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Mistral | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Moonshot | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| NeuralWatt | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Notion | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Ollama | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| OpenAI | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| OpenCode | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| OpenCodeGo | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| OpenRouter | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Perplexity | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Poe | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Qoder | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| QwenCloud | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Sakana | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| StepFun | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Sub2API | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Synthetic | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| T3Chat | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Venice | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| VertexAI | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Warp | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Wayfinder | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Windsurf | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| XAI | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Zai | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| Zed | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| ZenMux | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| ZoomMate | codexbar | provider-list | b6e65a83dc47 | 2026-09-20 | unassessed | Fixture-verify against `steipete/CodexBar`@`b6e65a83dc47`: Sources/CodexBar/Providers/; docs/provider.md |
| agy | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| claude | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| codex | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| cursor | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| devin | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| grok | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| muse | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| omp | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| opencode_go | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| statusline | herdr-agent-quota | provider-list | 530c94b721b8 | 2026-09-20 | unassessed | Fixture-verify against `levi-qiao/herdr-agent-quota`@`530c94b721b8`: src/providers/ |
| claude | herdr-agent-usage | reference | cfd84237738c | 2026-09-20 | n/a (reference, not a billing candidate) | n/a — see herdr-agent-usage's notes field |
| codex | herdr-agent-usage | reference | cfd84237738c | 2026-09-20 | n/a (reference, not a billing candidate) | n/a — see herdr-agent-usage's notes field |
| cursor | herdr-agent-usage | reference | cfd84237738c | 2026-09-20 | n/a (reference, not a billing candidate) | n/a — see herdr-agent-usage's notes field |
| grok | herdr-agent-usage | reference | cfd84237738c | 2026-09-20 | n/a (reference, not a billing candidate) | n/a — see herdr-agent-usage's notes field |
| omp | herdr-agent-usage | reference | cfd84237738c | 2026-09-20 | n/a (reference, not a billing candidate) | n/a — see herdr-agent-usage's notes field |
| opencode | herdr-agent-usage | reference | cfd84237738c | 2026-09-20 | n/a (reference, not a billing candidate) | n/a — see herdr-agent-usage's notes field |
| claude | llm-usage | provider-list | 4c6f4e8544eb | 2026-09-20 | unassessed | Fixture-verify against `denysvitali/llm-usage`@`4c6f4e8544eb`: providers/ |
| codex | llm-usage | provider-list | 4c6f4e8544eb | 2026-09-20 | unassessed | Fixture-verify against `denysvitali/llm-usage`@`4c6f4e8544eb`: providers/ |
| grok | llm-usage | provider-list | 4c6f4e8544eb | 2026-09-20 | unassessed | Fixture-verify against `denysvitali/llm-usage`@`4c6f4e8544eb`: providers/ |
| kimi | llm-usage | provider-list | 4c6f4e8544eb | 2026-09-20 | unassessed | Fixture-verify against `denysvitali/llm-usage`@`4c6f4e8544eb`: providers/ |
| minimax | llm-usage | provider-list | 4c6f4e8544eb | 2026-09-20 | unassessed | Fixture-verify against `denysvitali/llm-usage`@`4c6f4e8544eb`: providers/ |
| alibaba_cloud | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| amp | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| anthropic | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| antigravity | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| azure_openai | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| claude_code | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| codebuff | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| codex | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| copilot | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| crush | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| cursor | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| deepseek | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| droid | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| gemini_api | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| gemini_cli | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| goose | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| groq | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| hermes | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| kilocode | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| kimi_cli | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| kiro | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| mistral | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| moonshot | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| mux | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| ollama | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| openai | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| openclaw | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| opencode | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| openrouter | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| perplexity | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| pi | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| qwen_cli | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| roocode | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| xai | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| zai | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
| zed | openusage | provider-list | 4f042bcbd286 | 2026-09-20 | unassessed | Fixture-verify against `janekbaraniewski/openusage`@`4f042bcbd286`: internal/providers/; docs/site/docs/providers/ |
