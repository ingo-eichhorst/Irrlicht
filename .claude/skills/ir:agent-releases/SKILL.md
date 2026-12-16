---
name: "ir:agent-releases"
description: "Check latest releases of coding agents monitored by irrlicht (Claude Code, OpenAI Codex, Pi, Gas Town, Aider, OpenCode, Gemini CLI, Kiro CLI, Antigravity, Mistral Vibe, GitHub Copilot, Hermes Agent, Junie, Muse, DeepSeek Harness) and report new features that impact session monitoring. Use when user says 'agent releases', 'check releases', 'agent updates', '/ir:agent-releases', or wants to know if upstream agent changes affect irrlicht."
---

# Agent Release Monitor for Irrlicht

Check latest releases of supported coding agents, compare against previously tracked releases, and report only new changes that impact irrlicht's session monitoring.

## Workflow

### 1. Load Context

Read these reference files (relative to this skill's directory):
- `references/monitoring-surface.md` — what irrlicht monitors and what breaks it
- `references/tracked-releases.md` — previously analyzed releases (skip these)

### 2. Fetch Latest Releases

**The release-source table is the machine-readable list.** Matrix columns' sources are in
`replaydata/agents/scenarios.json` `meta.release_sources` (#2228), as `{kind, id, major}`. On
2026-12-16 every column had an entry, but `of validate` does not require one: a column with no
entry has not been declared yet, which is a different fact from `none`.

- `kind` is `npm`, `pypi`, `github`, `brew` or `none`.
- `major` narrows a package that ships two columns. `mistral-vibe` and `mistral-vibe-v3` are one
  PyPI package, read as `2.x` and `3.x`.
- `none` marks an agent with no package or release feed to read. Where this skill has a note for
  that agent below, the note says where to look instead; Kiro IDE has none yet.

`meta.verified_versions` holds the version each column's cells were last verified against. A column
with no key there has never been verified.

```bash
jq '.meta | {release_sources, verified_versions}' replaydata/agents/scenarios.json
```

The per-agent notes below keep what a table cannot: changelog URLs, caveats, and where to confirm at
source. The ids they name are the evidence the table was transcribed from. When the two disagree, the
table is what tools read, so correct whichever is wrong in the same change. Change the table with
`of agent update --id <agent> --release-source kind:id[@major]`, never by hand. This sweep never
writes `verified_versions`. That value is meant to change only after a column's cells have been
re-verified on a newer version, through `of agent update --verified-version`. No recording step
updates it on its own. Gas Town is not a matrix column, so it has no entry.

Sources below were verified on 2026-07-15. Prefer the named URL over a search — several
agents have moved repos or have release pages that lag reality, and the guesses this skill
used to carry cost real time.

**Changelogs are a starting point, not evidence.** The 2026-07-15 run's two highest-severity
findings (vibe's in-place `messages.jsonl` rewrite, vibe's `read`→`read_file` rename) were
**undocumented upstream**, and its two most serious Claude Code findings came from inspecting
`~/.claude/projects` on this machine, not from any release note. For anything that would be
HIGH if true, confirm at source (clone + diff at tags, or `raw.githubusercontent.com`) or on
disk. Conversely, do not report a HIGH from changelog prose alone — the same run produced four
plausible-but-false findings that source/disk checks killed.

Where an agent is installed locally, **check the local install and its real files** — that is
the strongest evidence available, and it caught things no changelog mentioned. Note the version
you verified against, since it may lag the newest release.

> ⚠️ **`grep` in this repo is ugrep with `-I`** and will silently return 0 matches on
> transcript `.jsonl` files (long lines read as binary). Use `python3`, `rg -a`, or
> `git grep` when censusing transcripts — a naive `grep` nearly buried three real findings.

#### Claude Code
- Fetch: `https://raw.githubusercontent.com/anthropics/claude-code/main/CHANGELOG.md` (full, authoritative)
- Also: `https://docs.anthropic.com/en/docs/claude-code/changelog`, GitHub releases API for tag dates
- Note: version accounting is imperfect — some versions have changelog entries but no release tag, and some have a tag but **no entry** (e.g. v2.1.177). Do not guess at missing entries.
- Focus on: transcript format, tool names, permission system, process lifecycle, new agent modes, subagent changes
- **Check `~/.claude/projects` directly** — the transcript store is recursive (`<session>/subagents/`, `tool-results/`, `workflows/`, `session-memory/`), and `relocated` / `worktree-state` events are not documented anywhere

#### OpenAI Codex
- Check: `https://api.github.com/repos/openai/codex/releases` (paginated) — the releases page is authoritative
- **`CHANGELOG.md` is a stub** that only links to the releases page; there is no changelog content there
- Verify against source in `codex-rs/` (`rollout/`, `protocol/`, `features/`, `thread-store/`) rather than trusting release prose
- Focus on: transcript format, session directory structure, config file changes
- Standing watch: the `paginated_threads is not supported yet` guard in `app-server/src/request_processors/thread_processor.rs`, and `ThreadHistoryMode`'s `#[default]` — see #1067

#### Pi Coding Agent
- **Repo moved twice**: `badlogic/pi-mono` → `earendil-works/pi-mono` → **`earendil-works/pi`**
- Fetch: `https://raw.githubusercontent.com/earendil-works/pi/main/packages/coding-agent/CHANGELOG.md`
- Also: `.../packages/coding-agent/docs/session-format.md` (authoritative entry-type list), `docs/rpc.md`, `docs/sessions.md`
- npm scope: `@earendil-works/pi-coding-agent`
- ⚠️ **The GitHub releases page and npm registry render misleading 2024/2025 dates.** Trust CHANGELOG.md.

#### Gas Town
- Check: `https://github.com/gastownhall/gastown` releases + CHANGELOG (`steveyegge/gastown` redirects there)
- Diff tagged source for the polled surfaces — release prose does not mention JSON schema changes
- Focus on: the four polled `--json` surfaces (`rig list`, `polecat list --all`, `dog list`, `boot status`), roles, `GT_ROOT`
- **Additive fields are safe** (`json.Unmarshal` ignores unknowns); **new enum values are the risk** — they pass through raw and degrade silently in the UI

#### Aider
- Fetch: `https://raw.githubusercontent.com/Aider-AI/aider/main/HISTORY.md` (curl it — a summarizer returned a stale read of this file)
- **PyPI is authoritative for dates**: `https://pypi.org/pypi/aider-chat/json`. The GitHub Releases page **lags badly** (newest tag v0.86.0 from 2025-08-09 while PyPI had 0.86.2).
- Focus on: chat history file format (`.aider.chat.history.md`) — specifically its `#### ` / `> ` marker prose, which is the whole break surface — and CLI process naming. **Not config**: irrlicht never reads `.aider.conf.yml` (see `references/monitoring-surface.md` §9).
- **Aider is effectively dormant** — no release since 2026-02-12, 5 commits in the 2.5 months before 2026-07-15. Safe to check every few runs rather than every run.

#### OpenCode
- Repo: `https://github.com/anomalyco/opencode` — **`sst/opencode` redirects here** (repo transferred; same project/history)
- **Two major lines ship from this one repo, and they publish through different channels.** Sweep V1 and V2 separately; a V1-only sweep sees no V2 version at all.

**V1 (1.x)**
- Check: `https://github.com/anomalyco/opencode/releases` — authoritative for V1 only (of its 882 releases on 2026-10-25, 876 are `v0.*`/`v1.*`, two are unprefixed `0.0.x`, four are `pr-*` screenshot/video tags, and none is 2.x)
- npm package for V1 remains `opencode-ai` (`npm view opencode-ai dist-tags.latest` → `1.19.4` on 2026-10-25); V1 binary still `opencode`
- Focus on: session **SQLite DB** schema (`~/.local/share/opencode/opencode.db`), process name, config file changes
- Note: sessions have been SQLite (drizzle) since ~2026-02-14, **not** JSON files. Legacy JSON storage still exists in `packages/opencode/src/storage/storage.ts` but `session.ts` no longer routes through it — do not mistake the leftover for live storage.
- The DB filename is channel-scoped upstream (`opencode-<channel>.db`); stable channels (`latest`/`beta`/`prod`) get plain `opencode.db` — see `packages/core/src/database/database.ts`

**V2 (2.x)** — sources verified 2026-10-25
- ⚠️ **V2 has no GitHub releases.** `gh api --paginate 'repos/anomalyco/opencode/releases?per_page=100' --jq '.[].tag_name' | grep -c '^v2'` → `0` of 882 releases on 2026-10-25 (newest release v1.19.4), and `gh api repos/anomalyco/opencode/releases/tags/v2.1.4` → 404 although tag `v2.1.4` exists. Use the sources below instead.
- npm: **`@opencode/cli`** — newest: `npm view @opencode/cli dist-tags.latest` (`2.1.4` on 2026-10-25). Dates: `npm view @opencode/cli time --json | jq -r 'to_entries[] | select(.key | test("^2\\.")) | "\(.key) \(.value)"' | sort -V` (2.0.0 published 2026-09-11). Never read the newest release off the unfiltered `time` list: on 2026-10-25 it held about 1,300 `0.0.0-dev-*`/`0.0.0-beta-*` prereleases against 38 2.x versions, and its newest entry was a dev build. It installs two bins, `opencode` **and** `opencode2`, both pointing to `bin/opencode.exe`.
- Tags: `gh api repos/anomalyco/opencode/git/matching-refs/tags/v2 --jq '.[].ref' | sed 's#refs/tags/##' | sort -V` (38 tags, v2.0.0–v2.1.4, on 2026-10-25). The API returns them in lexical order — `v2.0.9` comes back after `v2.0.32` — so always pipe through `sort -V` before taking the newest. ⚠️ Do not find V2 with `tags?per_page=N`: on 2026-10-25 that endpoint listed the 14 `vscode-v*` tags first, so any page of 14 or fewer (`per_page=5`, say) showed no V2 tag at all.
- Release notes: `https://raw.githubusercontent.com/anomalyco/opencode/dev/CHANGELOG.md` ("Release notes for OpenCode V2, newest first"). Newest entry: `curl -fsS https://raw.githubusercontent.com/anomalyco/opencode/dev/CHANGELOG.md | awk '/^## v2/ && !f {print; f=1}'` → `## v2.1.4 — 2026-10-23` on 2026-10-25. Do not shorten the `awk` to `grep -m1` or `head`: they close the pipe early and curl then exits 56. Read it from `dev`, not from a tag — a tag's own copy is one release behind (the copy at `v2.1.4` stops at v2.1.3), and at `v1.19.4` the file is a 404. Coverage is partial: the file starts at v2.0.26 (2026-10-08), so 28 of the 38 tags have no entry (v2.0.0–v2.0.25, plus v2.0.31 and v2.1.1 inside its range). Do not guess at missing entries; diff the tags instead.
- Homebrew Core: `Formula/o/opencode.rb` builds from the V2 tags (its `url` was `https://github.com/anomalyco/opencode/archive/refs/tags/v2.1.4.tar.gz` on 2026-10-25). That is why a `brew upgrade` moves a Homebrew user from 1.x to 2.x with no GitHub release to announce it.
- Focus on: the store tables `session_v2`/`session_message`, the `{id, setup}` plugin API, `serve --service` + `service.json`, and the `permission.*`/`session.execution.*` events — the upstream surfaces measured live on 2.1.4 in https://github.com/ingo-eichhorst/Irrlicht/issues/2104#issuecomment-6397816103

#### Gemini CLI — ⚠️ scheduled for deprecation in irrlicht v0.7
- **Deprecation scheduled (decided 2026-08-20, at v0.5.10).** The maintainer can no longer
  authenticate against Gemini CLI at all: the account is tier-ineligible
  (`IneligibleTierError: This client is no longer supported for Gemini Code Assist for
  individuals… migrate to the Antigravity suite of products`), which blocks every live turn and
  therefore every re-recording. An adapter nobody can exercise cannot be verified, and this repo
  does not keep claims it cannot re-check. **Until v0.7 it stays in sweeps as below**; at v0.7 it
  is removed. Note what this is NOT: an upstream break, or a verdict on the adapter's quality —
  #1717 shipped its hook channel the same day, and it passes every gate. Reversible if auth is
  restored (an `aistudio.google.com` key with `security.auth.selectedType: "gemini-api-key"` is a
  separate path from the retired Code Assist OAuth, and was not tried).
- Until then, track it in sweeps like any other adapter. It carried an "unmaintained, skip by default" marking from 2026-07-15 until #1717 reversed it: the flag was about maintainer time, not viability, and #1717 shipped a hook-based state-detection pilot against it (`core/adapters/inbound/agents/geminicli/hooks.go`), which needs the same release watch every other hook-installing adapter gets.
- Check: `https://github.com/google-gemini/gemini-cli/releases` — **authoritative; the repo has no root `CHANGELOG.md`** (404s on `main`)
- Releases very frequently (nightlies + previews) — focus on stable, group the rest
- Best evidence is a local clone + `git diff <old-tag>..<new-tag>` on `packages/core/src/config/storage.ts` and `packages/core/src/services/chatRecordingService.ts`
- Focus on: session transcript format under `~/.gemini/tmp/`, process naming (`bin/gemini`), heap-bump worker re-exec behavior
- Since #1717: also watch the hook system this adapter now installs into (`packages/core/src/hooks/hookEventHandler.js` in the monorepo) — the `HookEventName` enum, `HookType` (still `{Command, Runtime, Plugin}` with no JSON-expressible `Http` as of 0.56.0 — an added HTTP delivery type would make the beacon workaround unnecessary), the exit-code-to-decision mapping in `hookRunner.js` (0/1/other → allow/allow-with-warning/deny — the reason a bare `curl` install would be unsafe), and the `NotificationType` enum (currently the single member `ToolPermission`, which this adapter's whole "waiting" signal depends on staying narrow)
- Standing watch: SEA/native binary becoming default (`argv[0] === argv[1]`, env `GEMINI_CLI_NO_RELAUNCH=true`), and the `adk.agentSessionSubagentEnabled` flag — see #1068

#### Kiro CLI
- Check: **`https://kiro.dev/changelog/cli/`** (and per-version pages like `/2-4/`) — authoritative
- ⚠️ **`https://github.com/kirodotdev/Kiro/releases` has ZERO published releases** (issues-only repo). Do not conclude "no releases" from it.
- Focus on: session transcript format under `~/.kiro/sessions/cli/`, sidecar metadata schema, process naming, session-rotation semantics (`/clear` vs `/chat new` vs `/rewind`)
- Note: the docs claim SQLite storage in `~/.kiro/`; **disk says otherwise** (`.jsonl`/`.json`, no `.db`). Treat as loose wording unless disk confirms — but re-check if sessions go missing.
- `session_created_reason` in the sidecar is a first-class rotation discriminator (observed: `subagent`, `rewind`)

#### Antigravity
- **Antigravity IS publicly documented** — fetch **`https://antigravity.google/changelog`**
- ⚠️ It is an Angular SPA: WebFetch is blocked and the static HTML is empty. The data lives in the **`main-*.js` bundle** as two arrays — `engineSections` (Antigravity CLI tab) and `ideSections` (IDE tab). Extract from the bundle.
- The changelog is entirely user-facing and **never mentions storage internals** — verify transcript/DB layout on disk instead
- Focus on: transcript path `<root>/brain/<conv-id>/.system_generated/logs/transcript.jsonl`, the sibling `conversations/<conv-id>.db` store, multi-root Source (`~/.gemini/antigravity/` + `~/.gemini/antigravity-cli/`)
- Note: `agy --version` reports a 1.x number that does **not** track the changelog's 2.x engine numbering

#### Mistral Vibe
- Fetch: `https://raw.githubusercontent.com/mistralai/mistral-vibe/main/CHANGELOG.md`; also PyPI `https://pypi.org/pypi/mistral-vibe/json`
- ⚠️ **The changelog is insufficient and has been misleading here.** Tool names derive from class names (`BaseTool.get_name()` → snake_case), so a class rename silently renames a tool — the v2.19.0 `read`→`read_file` rename appears **nowhere** in the changelog. **Verify tool names by tracing classes at tags** (blobless clone), corroborated against `CHAT_AGENT_TOOLS`.
- Focus on: transcript format under `~/.vibe/logs/session/<session-id>/messages.jsonl`, the sibling `meta.json` sidecar schema (`config.active_model`, `config.auto_compact_threshold`, `stats.context_tokens`), and process naming (a Python console-script, so the command line — not the process name — is what matches)
- Also watch `SessionLogger` write behavior — v2.19.1 introduced in-place rewrites (`os.replace()`), which is a tailer hazard, not a format change

The five agents below were added after the 2026-07-15 source verification; their sources come from each adapter's package doc (`core/adapters/inbound/agents/<name>/adapter.go`) and are not yet sweep-verified.

#### GitHub Copilot CLI
- Check: `https://github.com/github/copilot-cli` releases; baseline in `references/tracked-releases.md` (adapter name `copilot`)
- Focus on: transcript `$COPILOT_HOME/session-state/<session-id>/events.jsonl` (default `~/.copilot/session-state`), its `{id, parentId, timestamp, type, data}` envelope, turn boundaries, and the on-disk `permission.requested` / `permission.completed` pairing

#### Hermes Agent
- Check: `https://github.com/NousResearch/hermes-agent` releases
- Focus on: the shared SQLite store `$HERMES_HOME/state.db` (no transcript files) — the `sessions` and `messages` table schemas

#### Junie
- Check: `https://www.jetbrains.com/junie/`; no public changelog verified in-repo — check the local install and its on-disk layout
- Focus on: transcript `~/.junie/sessions/<session-id>/events.jsonl`, the process sidecars under `~/.junie/processes/`, and the break surface in `references/monitoring-surface.md` §11

#### Muse
- Check: no public changelog verified in-repo — check the local install (Meta's `muse` CLI) and its on-disk layout
- Focus on: transcript `~/.local/share/muse/sessions/<YYYY>/<MM>/<DD>/<session-uuid>/session.jsonl`, the per-session `.session.lock`, and `subagent/<child-id>/` child sessions

#### DeepSeek Harness
- Check: no public changelog verified in-repo — check the local install (npm `@deepseek-ai/dsh`) and its on-disk layout
- Focus on: the zstd-framed transcript `$DSH_HOME/sessions/<cwd-key>/session-<uuid>/session.v3.jsonl.zstd`

### 3. Analyze Impact

For each NEW release not already in `references/tracked-releases.md`, check every change against the monitoring surface.

⚠️ **An upstream change is not an irrlicht problem until you've checked irrlicht's own
adapter code.** The 2026-07-15 sweep reported several findings that were already fixed,
already tolerated by construction, or targeted fields no consumer reads — because it
reasoned from changelogs/monitoring-surface.md alone (see `references/tracked-releases.md`'s
"Rejected Findings" section for the specifics). Before writing up any candidate finding:
grep/read the relevant adapter source for how irrlicht actually handles the surface in
question, and cite the file:line that proves the gap is real (or that it isn't). If you
can't point at a specific line where the described behavior would break, don't report it.

**Only report a change if it falls into one of these categories:**
- Transcript path or directory structure changed
- Transcript JSONL event schema changed (new/renamed/removed event types)
- Tool system changed (tool names, tool_use/tool_result structure)
- Process binary name or CWD access method changed
- Config file path or format changed
- New session type or agent mode added
- New user-blocking tools introduced
- Permission system changed
- CLI output format changed (Gas Town)
- Subagent/child session mechanism changed

**Skip these — they do NOT impact monitoring:**
- New model releases (unless they change transcript format)
- UI/UX improvements, bug fixes, performance improvements
- New tool capabilities (unless new tool names need special handling like user-blocking)
- Documentation, pricing, or SDK changes

### 4. Generate Report

Output a markdown report:

```
# Agent Release Impact Report — <date>

## Summary
<1-2 sentences: how many agents checked, how many impactful changes found>

## Impactful Changes

### <Agent Name> — <version> (<release date>)

#### <Change Title>
- **What changed**: <concise description>
- **Why it matters**: <which irrlicht component breaks or degrades>
- **What to change**: <file(s) and rough scope of fix in irrlicht>
- **Severity**: CRITICAL / HIGH / MEDIUM / LOW

---

## No Impact
<Releases checked with no monitoring impact, one line each>

## Not Found
<Agents where no new release info was available>
```

If zero impactful changes: "No impactful changes found across all agents."

### 5. Update Tracking

After generating the report, update `references/tracked-releases.md` with all newly analyzed releases under the appropriate agent heading.

Format: `- <version> (<YYYY-MM-DD>) — <impact summary or "no impact">`

## Notes

- Be conservative: only flag changes that genuinely affect file watchers, transcript parsing, state classification, process detection, or orchestrator polling.
- When uncertain, include with note: "**Uncertain** — verify by checking <specific thing>."
- If a release page is inaccessible, note it and move on. Never fabricate release content.
- The report targets a developer who knows the irrlicht codebase. Be specific about components and files.
