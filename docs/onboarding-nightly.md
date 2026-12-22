# Nightly agent re-verification

The nightly re-drives the committed onboarding cells against the agent versions
**installed on the host**, grades each run against its committed spec, diffs the
transcript format, and writes one report. This page describes phase N1 of #2231:
over the installed versions, run by hand. Installing a newer version and
attributing a failure to it (N2), and the schedule, the alert and the
pull request on green (N3), are not built yet.

Agent preflight (which agents can run on this host at all, and why not) is
#2234's `scripts/lib/agent-preflight.sh`; its unattended-auth page is
`docs/onboarding-unattended-auth.md`, from the same issue.

## Run a night by hand

```bash
tools/onboarding-factory/scripts/nightly.sh --dry-run            # census only, writes nothing
tools/onboarding-factory/scripts/nightly.sh --agents codex --cells basic-turn
go run ./tools/onboarding-factory/cmd/of nightly report <night-dir>
```

`nightly.sh` drives and only records facts; `of nightly report` decides every
verdict. Flags:

| flag | meaning |
|---|---|
| `--agents a,b` | default: every agent column `of status` lists |
| `--cells core\|all\|<names>` | default `core`: the core-twelve cells observed for the agent in the cli-local profile (`of nightly select`); `all`: every observed cell; or a comma-separated list of scenario names, each of which must be observed |
| `--shared-host` | every `righome.Unisolatable` column (antigravity, claudecode, gemini-cli, opencode 1.x) is NOT RUN (below). Pass it on any host whose agent config files other sessions share, which is the Factory host |
| `--dry-run` | stop after detection, preflight and selection, print the census, write nothing |
| `--night-dir d` | default `${IRRLICHT_ONBOARD_NIGHTS_DIR:-$HOME/.local/state/irrlicht-onboard/nights}/<UTC timestamp>`, the sibling of the run bundles' `runs/` |

Exit codes of `nightly.sh`: 0 when the night ran to its `complete` marker (the
exit code says nothing about the cells; read the report), 2 when it refused to
start or aborted: a missing tool, a dirty `replaydata/agents/`, a missing
preflight lib, a judge answer it could not parse.

## What a night does

1. **Freeze the ref.** It records `git rev-parse HEAD` and refuses to start on a
   dirty `replaydata/agents/` (only that tree is checked at the start; the end
   check covers all of `replaydata/`, and a dirty file under `core/` or `tools/`
   is not detected). `run-cell.sh` builds `irrlichd` per cell from that
   same checkout. At the end it records HEAD and whether
   `git status --porcelain -- replaydata` is empty again. Preparing the checkout
   is the caller's job.
2. **Detect**, per agent: the installed version (the same table arm precheck.sh
   uses), `meta.verified_versions`, and the newest stable release,
   `of release latest <agent>` (npm, PyPI or GitHub, from `meta.release_sources`;
   it honours `major: <N>.x` and excludes prereleases). Latest is the most recently
   *published* stable release, not the numerically largest: the registry's own
   latest (npm `dist-tags.latest`, PyPI `info.version`) when stable and matching,
   else the newest by publish time (GitHub `published_at`). A lookup that fails is
   exit 2 and shows as `unknown (reason)` in the report; it is never "up to date".
   An agent with source kind `none` has no latest (shown as `-`).
3. **Preflight**, per agent. Any failure is NOT RUN with its reason:
   the CLI is on PATH and its version parses; a driver exists;
   `--shared-host` and the unisolatable adapters; then `agent_preflight <agent>` from #2234,
   whose contract is one stdout line, `ok` or `not_run<TAB><reason>`, with exit 0
   when it decided and 2 when it could not. An unparsable answer, or exit 2, is
   NOT RUN. If the lib is missing the night refuses to start, because a missing
   probe must not read as a pass.
4. **Select cells** (`of nightly select`) and run them serially with
   `run-cell.sh`, one attempt per cell, each with its own run-bundle root under
   `<night-dir>/runs/`.
5. **Grade** each attempt: `of record check <bundle> --json`, then, on green,
   `of shape <staged transcript> --against <the cell's newest committed
   recording>`.
6. **Retry** a red attempt once.

### Coexist mode

The production `irrlichd` may be running on the host, and `precheck.sh` refuses
to start while one is, unless `IRRLICHT_ONBOARD_HOME` and
`IRRLICHT_ONBOARD_BIND_ADDR` are set. The night sets both, unless the caller did:
a short `/tmp/irr-night.*` home (the daemon's unix socket path is capped at 104
bytes), removed at exit, and the first free loopback port from 7850.

### Unisolatable adapters on a shared host

A live cell of antigravity, claudecode, gemini-cli or opencode (1.x) writes the
recording daemon's hook or plugin config into the real home (claudecode's
`~/.claude/settings.json`, opencode's `~/.config/opencode/plugin`), which cannot
be isolated (`righome.Unisolatable`). Every other session on the same host would
then send its hooks to the recording daemon for the length of the run. So
`--shared-host` makes each of them NOT RUN (`shared config host: ...`). The list
is `of nightly unisolatable`, read from `righome.Unisolatable` itself, so a new
entry there is skipped without another edit. The opencode-v2 column has a rig-home
row and is not in it. Run these adapters on a host nothing else uses.

### Halt

A failure that leaves the host unsafe (`managed_file_restore_failed`,
`driver_session_leaked`, `driver_teardown_unverifiable`, `working_tree_dirty`) or
a timeout (run-cell is TERMed, then KILLed after 30 s, so its restore is not
guaranteed) stops all further live driving, for every agent, and the failed cell
is not retried. Every selected cell left undriven gets a `halted` line in
`cells.jsonl` and is NOT RUN with `halted after <agent>/<cell>: <code or timeout>`.
The night is red, and the `complete` marker is still written.

## The night dir

| file | holds |
|---|---|
| `night.json` | schema, host, ref and end ref, whether `replaydata/` changed, and per agent: installed, verified and latest versions, status (`ready` or `not_run`), the reason, the selected cells |
| `cells.jsonl` | one line per attempt: the raw facts (`run_rc`, the manifest's verdict and error, `classify-failure.sh`'s code, `of record check`'s exit, red axes and reason, `of shape`'s exit and reason, the bundle path relative to the night dir). No verdict is stored |
| `runs/`, `logs/` | the run bundles (run-bundle.sh) and the driver's own logs |
| `complete` | an empty marker, written last |
| `report.md`, `report.json` | written by `of nightly report` |

## Verdicts

`of nightly report <night-dir> [--json]` writes `report.md` and `report.json`
into the night dir, prints the markdown (or the JSON), and exits 0 for green or
yellow, 1 for red, 2 when the night dir cannot be read (a missing or unparsable
file, an unknown field, a line without an agent, cell and attempt).

A cell attempt is:

| verdict | when |
|---|---|
| NOT RUN | run-cell exited 1, 2, 3, 4 or 5 and left no run manifest: it refused before staging. The reason is its stderr (precheck's, recipe-lint's, the runtime block's). Not retried |
| red | the run manifest says `ERROR` (its `error` code and the classified code are named); or no manifest and any other exit code; or `of record check` exits 1 (the broken axes are named); or it exits 2 or never ran: `ungradable`, which is never green |
| yellow | the spec held, but `of shape` exits 1 (the transcript format changed: record types, key paths or tool names) or 2 or never ran (the diff could not look) |
| green | the spec held and the format is unchanged |

A red first attempt is retried once, except after a halt (above). Green on the retry is green with
`flaky: true`; red again stays red, attributed `unattributed` (N2 adds the
control run that attributes a failure to the new version). A selected cell with
no recorded attempt is red.

The **night** is red when any cell is red, when zero cells ran, when the
`complete` marker is missing, or when the ref or `replaydata/` changed during
the night or the driver recorded neither way. It is yellow when nothing is red
and a cell is yellow or flaky, and green otherwise. An agent that is NOT RUN does
not make the night red by itself; a night where nothing ran does.

The report lists each agent (installed, verified and latest versions, cell
counts, the NOT RUN reason), every cell with its verdict and reason, and each
red cell's evidence bundle, relative to the night dir. A selected cell that ends NOT RUN (a refusal before staging, for example a coexist bind failure) makes the night at least yellow; agents NOT RUN at preflight have no selected cells and do not. A report can carry the
agent's own stderr; read it before sharing it.

## Not in this phase

Installing a new version (#2230), the control run on the previous version, the
start-and-end version assertion, the Factory schedule and the dead-man alert,
push notification, LLM annotation, the pull request on green through
`of agent update --verified-version`, and anything that writes under
`replaydata/`.

## Known limits

No time bound covers the version probe, `agent_preflight`, `of record check` or
`of shape`, nor the night as a whole (only each `run-cell.sh` attempt is bounded,
`NIGHTLY_CELL_TIMEOUT`, default 1800 s). The GitHub lookup reads one page of 100
releases.
