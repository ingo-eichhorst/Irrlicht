---
name: ir:onboarding-factory/create-agent
description: >
  Onboard a brand-new agent CLI as a matrix COLUMN: research its identity +
  recording prerequisites, register it via `of agent add`, scaffold its
  interactive driver from the template, and predict which step types each
  scenario's recipe will need (the driver-needs punch-list). No live recording.
  Invoked as `/ir:onboarding-factory create-agent <slug>`.
---

# create-agent

> **You run as a focused subagent with no parent context.** Do the research
> yourself (web + file access). This task runs NO recording and invokes NO
> agent CLI. When done, return only the "Return contract" block.

## What this does

Adds a new agent COLUMN to the matrix — the counterpart to `create-scenario`'s
ROW. It does three things, all up front, before any cell is assessed or
recorded:

1. **Register the column** via `of agent add` — writes
   `replaydata/agents/<slug>/metadata.json` `{id, name, provider,
   prerequisites[]}` and registers the agent in the catalog `meta.min_versions`
   so `of status` and the viewer treat it as onboarded.
2. **Scaffold the interactive driver** from the template so `record` has
   something to drive.
3. **Predict driver-needs** — across the scenario catalog, name the step types
   the agent's recipes will need, so the driver gaps are known before the
   assess sweep instead of being rediscovered one `record` round-trip at a time.

## Optional input: a probe report

`of probe <slug> --argv "<launch command>"` runs the agent's CLI in an
isolated HOME through start, prompt, approve, interrupt and exit. It writes
`probe.md` and `probe.json` under the run-bundle root's `_probe/` directory, or
under `--out`. The report lists, per action, every file the agent created,
modified or deleted under HOME, the working directory and TMPDIR, with the
latency of each. It also gives the agent's process tree and the pane text at
the end of each action. When the column already has a driver, it smoke-tests
the driver's `slash`, `resume`, `restart`, `sigkill`, `exit_clean` and
`start_session` steps and reports each one as `works`, `not_implemented` or
`failed`.

The probe launches the agent, so the operator or the dispatcher runs it before
this task. When your brief names a `probe.md`, read it before step 1. Never run
`of probe` yourself. Use the report in three places:

- **transport shape** (step 1): the `prompt` action's writes show where the
  transcript lands. A file under `~/` is FilesUnderRoot. A file under `$CWD/`
  is FilesUnderCWD. A database file there, such as `*.db` or `*.sqlite`, is
  ProcessOwnedStore.
- **prerequisites** (step 1): the `start` action's pane text shows a login,
  trust or setup screen that a recording has to get past.
- **driver_needs** (step 4): the primitives the report lists as
  `not_implemented` or `failed`.

Its "What this probe cannot see" section lists what an empty result does not
rule out. Without a probe report, this task runs exactly as before.

## Prerequisite: the Go adapter (maintainer / code task)

The daemon only observes an agent it has an adapter for. Wiring a new adapter is
a Go change (a package under `core/adapters/inbound/agents/<slug>/` exporting
`Agent()`, plus one line in the `All()` slice in
`core/adapters/inbound/agents/all.go`). That
is out of scope for this skill. If no adapter exists yet, say so on the `next:`
line of your return:
the column can be registered and the driver scaffolded, but recordings can't be
observed until the adapter lands. Don't block — register what you can.

## Steps

### 1. Research the agent

Use web search + fetch on the agent's official site, changelog, and source
repo. Determine:

- **id** — kebab slug (the column key, the `replaydata/agents/<id>/` dir).
- **name** — display name (e.g. "Claude Code").
- **provider** — `anthropic` / `openai` / `google` / … (the model vendor).
- **prerequisites** — the human actions a recording needs that the subagent
  can't perform: auth mode (subscription vs API key), env vars, a local model
  server, a config file. These become `--prereq` strings and are surfaced by
  `of record prereq-check` before every recording. Be concrete — "switch the
  CLI from subscription auth to an API key (ANTHROPIC_API_KEY)" beats "set up
  auth".
- **transport shape** — does it write an append-only transcript under `$HOME`
  (FilesUnderRoot), one transcript per cwd (FilesUnderCWD), or a structured
  store / SQLite (ProcessOwnedStore)? This determines what the daemon can see
  and feeds the driver scaffold + later assessments. Read sibling adapters
  under `core/adapters/inbound/agents/` for the three variants.

### 2. Register the column

```bash
of agent add --id <slug> --name "<Display Name>" --provider <provider> \
  --min-version <x.y.z> \
  --prereq "<prerequisite 1>" --prereq "<prerequisite 2>" ...
```

`of` refuses a duplicate id and validates the slug. Then:

```bash
of validate
```

**Also register the slug in the tooling that hard-codes the adapter list.**
These files keep their own list instead of reading the daemon's registry
(`agents.All()` in `core/adapters/inbound/agents/all.go`), so a new column is
invisible to them until its slug is added by hand:

1. `tools/onboarding-factory/scripts/precheck.sh` — add `<slug>` to BOTH `case`
   tables: the adapter-validation allowlist (`claudecode|codex|…)`) and the
   CLI-bin/version table (`<slug>) CLI_BIN="<binary>"; VER_FIELD=<n> ;;`).
2. `tools/onboarding-factory/cmd/replay/main.go` — add `<slug>.Agent()` to the
   `allAgents` slice, add a `detectAdapter` case matching the agent's
   session-storage path, and — only if the adapter needs a non-default
   transcript parser — a `parserFactories` entry. A fixture under
   `replaydata/agents/<slug>/` needs no case: it resolves through
   `shard.DaemonAdapterForSlug`.
3. `tools/promote-recording.sh` — add the same CLI-bin/version row as in
   `precheck.sh`; `adapter-tables_test.sh` fails when the two tables differ.
4. `tools/onboarding-factory/scripts/lib/agent-preflight.sh` — add `<slug>` to
   `AGENT_PREFLIGHT_COLUMNS` and write its `_ap_arm_<slug>` function (dashes
   become underscores); `agent-preflight_test.sh` fails on a column without one.
5. Only when the slug differs from the adapter's `AdapterName`: add the pair to
   `columnAdapters` in `tools/onboarding-factory/internal/shard/shard.go` AND to
   `tools/onboarding-factory/scripts/lib/adapter-slug.sh`. A test keeps the two
   equal.

Until 1 and 2 are patched, `of record`'s precheck and the `replay` CLI reject
the column.

### 3. Scaffold the interactive driver

Copy the template into the agent folder and substitute the agent slug:

```bash
cp tools/onboarding-factory/scripts/templates/drive-interactive.sh.tmpl \
   replaydata/agents/<slug>/driver-interactive.sh
sed -i '' 's/__AGENT__/<slug>/g' replaydata/agents/<slug>/driver-interactive.sh
chmod +x replaydata/agents/<slug>/driver-interactive.sh
```

The template scaffolds EVERY standard step-type arm (the multi-session ones
stubbed `not_implemented`) and sources the shared `_lib/drive` slot model
(`slots.sh` + `contracts.sh`), so a new column starts ON that model instead of
needing a mid-run refactor. Fill the three agent-specific seams — launch,
turn/effect detection, and session-id + transcript resolution
(`SES_TRANSCRIPT[$ACTIVE]`) — then `record` ports each remaining multi-session
arm from a slot-model reference driver (codex / gemini-cli) when a recipe hits a
gap. Sanity-check: `bash -n replaydata/agents/<slug>/driver-interactive.sh`.

### 4. Predict driver-needs (the punch-list)

For each scenario, judge from its `process` which step types its recipe will
need, and which the freshly-scaffolded driver lacks:

```bash
of status --json | jq -r '.scenarios[] | "\(.id)\t\(.name)"'   # the row list
of scenario show --name <name>                                  # one scenario's process, per row
# from each process, infer the step types it implies (multi-session ⇒
# reset_session/restart; in-REPL picker ⇒ keys; forced kill ⇒ sigkill; …)
```

This is a prediction, not a verdict — `assess` settles each cell's **driver**
pillar (`ready` | `gap:<primitive>`) on real evidence. The punch-list just tells
the dispatcher which step types to prioritize porting into the driver.

### 5. Commit

```bash
git add replaydata/agents/scenarios.json replaydata/agents/<slug>/
git commit -m "feat(onboard): onboard <slug> agent column"
git rev-parse --short HEAD
```

> End commit messages with a `Co-Authored-By:` trailer that names the model you
> are running as. Use the trailer your harness gives you; never copy a model
> name from this file or from an older commit.

## Return contract

Return ONLY this (≤6 lines). Shared semantics + envelope rules live in
[`../return-contract.md`](../return-contract.md):

```
agent: <slug>  (name "<Display Name>")
provider: <provider>   transport: FilesUnderRoot | FilesUnderCWD | ProcessOwnedStore
prereqs: <comma-separated prerequisites, or "none">
driver_needs: <step types scenarios will need that the scaffold lacks, or "none">
commit_sha: <short sha>
next: assess <slug> <scenario>  (per scenario, to fill the column) [— Go adapter NOT yet wired, if so]
```

## Anti-patterns

- **Don't write `replaydata/` by hand.** `of agent add` registers the column;
  the driver scaffold is a script file under `replaydata/agents/<slug>/`, copied
  from the template — never hand-edit the catalog.
- **Don't record or invoke the agent CLI.** Onboarding is research + scaffold
  only. That includes `of probe`, which launches the agent: read the report
  you were given instead.
- **Don't block on the missing Go adapter.** Register the column, scaffold the
  driver, flag the adapter gap on the `next:` line.
- **Don't over-build the driver.** Sparsest grammar first; `record` grows it on
  demand.
