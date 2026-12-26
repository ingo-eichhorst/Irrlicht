# Nightly agent re-verification

The nightly re-drives the committed onboarding cells, grades each run against its
committed spec, diffs the transcript format, and writes one report. It tests the
agent versions installed on the host (the default), or each agent's latest
release, installed for the night into its own prefix (`--versions latest`). It is
run by hand, or on a schedule that runs only what is due and tells somebody when
it matters: see [The scheduled night](#the-scheduled-night).

Agent preflight (which agents can run on this host at all, and why not) is
#2234's `scripts/lib/agent-preflight.sh`; its unattended-auth page is
`docs/onboarding-unattended-auth.md`, from the same issue.

## Run a night by hand

```bash
tools/onboarding-factory/scripts/nightly.sh --dry-run            # census only, writes nothing
tools/onboarding-factory/scripts/nightly.sh --agents codex --cells basic-turn
tools/onboarding-factory/scripts/nightly.sh --versions latest --dry-run   # which versions, installs nothing
tools/onboarding-factory/scripts/nightly.sh --versions latest --agents codex --cells basic-turn
go run ./tools/onboarding-factory/cmd/of nightly report <night-dir>
```

`nightly.sh` drives and only records facts; `of nightly report` decides every
verdict. Flags:

| flag | meaning |
|---|---|
| `--agents a,b` | default: every agent column `of status` lists |
| `--cells core\|canary\|all\|<names>` | default `core`: the core-twelve cells observed for the agent in the cli-local profile (`of nightly select`); `canary`: two of them, `basic-turn` and `auto-executed-tool-call`; `all`: every observed cell; or a comma-separated list of scenario names, each of which must be observed |
| `--shared-host` | every `righome.Unisolatable` column (antigravity, claudecode, gemini-cli, opencode 1.x) is NOT RUN (below). Pass it on any host whose agent config files other sessions share, which is the Factory host |
| `--versions installed\|latest` | default `installed`: test what is on PATH, install nothing, run no control. `latest`: see [Testing the latest release](#testing-the-latest-release) |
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
   else the newest by publish time (GitHub `published_at`). A lookup is tried at
   most 3 times, 20 s apart. One that still fails is exit 2 and shows as `unknown (reason)` in the report; it is never "up to date".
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
   `<night-dir>/runs/`. Every cell but claudecode's runs with
   `CLAUDE_CONFIG_DIR` at an empty folder in the night dir: the recording daemon
   reads every agent's transcripts, and on a host with a large Claude history it
   saw the cell's session late or never (#2233).
5. **Grade** each attempt: `of record check <bundle> --json`, then, on green,
   `of shape <staged transcript> --against <the cell's newest committed
   recording>`.
   Costs come from the committed price snapshot, the one the replay goldens use,
   plus the models only this host's price list has: an agent's new default model
   is newer than the snapshot (`scripts/lib/replay-prices.sh`). Before such a run
   is promoted, the model's price has to go into the snapshot, or its golden
   costs 0.
6. **Retry** a red attempt once.

7. **Control**, with `--versions latest` only: a cell that is still red is run once
   on the agent's verified version (below).

### Testing the latest release

With `--versions latest` the version under test is what `of release latest`
prints. `agent-install.sh` installs it into its own prefix, and the prefix's bin
dir goes first on PATH, with every `KEY=VALUE` line of `agent-install.sh --env`
(the self-update switches, `UV_TOOL_DIR`), for that agent's preflight and cells
only. No global install is touched.

An agent is NOT RUN, with the reason named, when its latest version cannot be
looked up, when it has no install recipe, or when the install fails. The night
never falls back to the installed version. An agent that is missing from the host
can still be tested. The checks that need no install (a driver, `--shared-host`,
the cell selection) come first, so an agent they refuse is never installed.

**opencode-v2 is always NOT RUN in this mode.** Its driver talks to a 2.x service
that is already running, so a prefix cannot change which version the cell tests.
The rule is precheck.sh's `@store` version arm, not the agent's name.

**The night has a tmux server of its own.** The drivers start the agent with
`tmux new-session`. On a server that already runs, a new pane gets the caller's
PATH but none of its other variables (measured on tmux 3.8a), so the self-update
switches would be lost. The night points `TMUX_TMPDIR` at a `/tmp/irr-tmux.*`
directory, so each cell starts a fresh server that inherits its environment. To
watch a running cell, use `TMUX_TMPDIR=<that directory> tmux attach`. The
directory is removed at exit unless a session is still alive in it; the night
then prints the command that lists it. The agent therefore also inherits every
variable of the shell the night was started from, which a pane on an older server
would not. Start a `latest` night from a plain shell, not from inside another
agent's session.

**codex and pi get a home of their own** (`scripts/lib/agent-night-home.sh`),
unless the caller set `CODEX_HOME` or `PI_CODING_AGENT_DIR`. Without one the cells
would run among the user's own sessions. It is a folder under `/tmp/irr-homes.*`:

- The login file in it is a **link** to the real one, never a copy: both agents
  refresh an expired token, and a refresh token used from a copy invalidates the
  other. Both keep the link and write the real file: read in the code of pi 0.83.0
  and 1.11.0 and of codex 0.147.0 and 0.180.0, and seen once in a live night, for
  pi 1.11.0. No codex refresh has been seen.
- codex gets `check_for_update_on_startup = false`; pi gets `openai-codex` as its
  default provider, the one the committed recordings used, and is NOT RUN when
  its login has no entry for that. No model is named: the agent's own default is
  tested.
- At the end the night checks that the link is still a link to the real login and
  that the login still parses. If not, it is red and says so.
- The home is removed at exit, and the login behind the link is not touched. A
  home whose link was replaced by a file is kept, and the night prints where,
  because that file may hold the only valid token. So is a home that codex's
  background server still runs in, and every home while a tmux session of the
  night is alive: a process that still runs may refresh the token.

**Every run must prove its version.** The run manifest carries the version read at
the start and at the end (`agent_cli_version_start`, `agent_cli_version_end`).
Unless both equal the requested one, the attempt is red with `version mismatch:
...` or `version unreadable: ...`, whatever its spec check said.

### The control run

A cell that is red on both attempts is run once more on the agent's entry in
`meta.verified_versions`, installed the same way when it is first needed. The
result attributes the red. It never changes it: the cell and the night stay red.

| control | attribution |
|---|---|
| the spec held (green or yellow) | `drift`: attributed to the agent version, naming both versions |
| red, which includes a run that ended in ERROR | `not_attributable`: a flake, a server-side change or the daemon |
| not possible, or no evidence about its version | `unattributed`, with the reason |

The last row covers: no verified version; the version under test is itself the
verified one; no recipe; a failed install; a preflight that is not ready; a
refusal before staging; a control that did not prove its own version; a control
stopped at the time limit.

Which red cells get a control:

- **A run that ended in ERROR does.** A changed TUI or a moved transcript shows up
  as ERROR, and that is drift the control can show.
- **An attempt off the requested version does not.** It says nothing about that
  version, so there is nothing to attribute.
- **A cell whose retry did not run does not** (a halt, or a refusal before
  staging). Its red is not confirmed.

`drift` rests on one control run against two red runs. A cell that is flaky on
both versions can still land there, so read the control's bundle before acting on
it.

### Cost and disk

Each run is a paid model turn. A green cell costs one run. With `--versions
latest` a red cell costs up to three: two attempts and the control. A flaky cell
costs two and no control.

The prefixes accumulate in `${IRRLICHT_AGENT_PREFIX_ROOT:-$HOME/.local/share/irrlicht-onboard/agents}/<agent>/<version>/`,
one per version ever tested or used as a control. **Nothing deletes them.** Remove
a version's directory by hand when it is no longer needed; the next night that
wants it installs it again.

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

Control runs are covered both ways. After a halt, a control that was due is not
run and is recorded as `halted`. A control that ends in one of those failures, or
in a timeout, halts the night like any other run.

## The night dir

| file | holds |
|---|---|
| `night.json` | schema (3; the older 1 and 2 are still read), `versions` (the mode), host, ref and end ref, whether `replaydata/` changed, `halted` (why live driving stopped, or empty), and per agent: installed, verified and latest versions, `tested` (the version under test, empty in the default mode), status (`ready` or `not_run`), the reason, the selected cells, `login` (for an agent in a home of its own: `ok`, `unchecked`, or what was wrong; else empty) |
| `cells.jsonl` | one line per attempt: the raw facts (`run_rc`, the manifest's verdict and error, `classify-failure.sh`'s code, `of record check`'s exit, red axes and reason, `of shape`'s exit and reason, the bundle path relative to the night dir, the version requested and the ones read at the start and the end). A control run is a line with `role: "control"`; one that never started carries `not_run` or `halted` instead of run facts. No verdict is stored |
| `runs/`, `logs/` | the run bundles (run-bundle.sh; a control's is under `runs/<agent>-<cell>-control/`) and the driver's own logs, with each prefix's environment in `logs/env-<agent>-<version>` |
| `complete` | an empty marker, written last |
| `report.md`, `report.json` | written by `of nightly report` |

## Verdicts

`of nightly report <night-dir> [--json]` writes `report.md` and `report.json`
into the night dir, prints the markdown (or the JSON), and exits 0 for green or
yellow, 1 for red, 2 when the night dir cannot be read (a missing or unparsable
file, an unknown field, a line without an agent, cell and attempt, a schema newer
than the judge, a `latest` night that names no version under test).

A cell attempt is:

| verdict | when |
|---|---|
| NOT RUN | run-cell exited 1, 2, 3, 4 or 5 and left no run manifest: it refused before staging. The reason is its stderr (precheck's, recipe-lint's, the runtime block's). Not retried |
| red | the run manifest says `ERROR` (its `error` code and the classified code are named); or no manifest and any other exit code; or `of record check` exits 1 (the broken axes are named); or it exits 2 or never ran: `ungradable`, which is never green |
| yellow | the spec held, but `of shape` exits 1 (the transcript format changed: record types, key paths or tool names) or 2 or never ran (the diff could not look) |
| green | the spec held and the format is unchanged |

A red first attempt is retried once, except after a halt (above). Green on the retry is green with
`flaky: true`; red again stays red. In the default mode it is attributed
`unattributed`; with `--versions latest` the control run attributes it (above). A selected cell with
no recorded attempt is red.

The **night** is red when any cell is red, when zero cells ran, when the
`complete` marker is missing, or when the ref or `replaydata/` changed during
the night or the driver recorded neither way, or when the login of an agent in a
home of its own was damaged or not checked. It is yellow when nothing is red
and a cell is yellow or flaky, and green otherwise. An agent that is NOT RUN does
not make the night red by itself; a night where nothing ran does.

The report lists each agent (installed, verified and latest versions, cell
counts, the NOT RUN reason), every cell with its verdict and reason, and each
red cell's evidence bundle, relative to the night dir. A `latest` night also shows
the version under test and the control version per agent, and each red cell's
attribution with the control's verdict and bundle. A selected cell that ends NOT RUN (a refusal before staging, for example a coexist bind failure) makes the night at least yellow; agents NOT RUN at preflight have no selected cells and do not. A report can carry the
agent's own stderr; read it before sharing it.

A cell that was accepted only because its spec is marked `known_failing` (read from
`logs/<agent>-<cell>-<attempt>.check.json`) keeps its verdict and its place in the
counts above, but the report and the pull request text below name it with the phases
that passed. That text does not count it as held, and a version is not offered as
verified when no core cell held or one of these files is lost.

## The scheduled night

`tools/onboarding-factory/scripts/nightly-scheduled.sh --agents a,b` is the night
that runs unattended. It decides with fixed rules and calls no LLM. `--agents` is
required and has no default, so an agent that happens to be ready on a host never
spends a quota because nobody listed it. With `--dry-run` it prints what is due
and the census, and writes and sends nothing.

### Start it from a schedule

`tools/nightly-agents-run.sh <repo> --agents a,b` fetches `origin/main`, makes a
worktree of it, runs the night there and removes the worktree. The schedule starts
the version `origin/main` has, whatever the checkout it runs from is on:

```bash
R=<a checkout of this repository>
git -C "$R" fetch -q origin main &&
  S=$(git -C "$R" show origin/main:tools/nightly-agents-run.sh) &&
  /bin/bash -c "$S" nightly-agents-run "$R" --agents codex,pi
```

The night gets HOME, USER, LOGNAME, TMPDIR and, when set, `IRRLICHT_NIGHTLY_NOTIFY`,
`IRRLICHT_NIGHTLY_ANNOTATE`, `IRRLICHT_ONBOARD_NIGHTS_DIR` and
`IRRLICHT_AGENT_PREFIX_ROOT`. No other variable reaches it, so an agent that takes
its key from the environment (aider, gemini-cli) is NOT RUN there.

Exit codes, of both scripts:

| exit | meaning |
|---|---|
| 0 | idle, green or yellow. A night that only opened a missing pull request is green |
| 1 | red. It wins over 2, so a second problem never hides a finding |
| 2 | could not look or could not run: a blocked agent, a night that did not start, aborted or was not concluded, a pull request that could not be opened, a notifier that failed, no worktree, wrong usage |

### What is due

`of nightly due --agents a,b [--json]` answers per agent. It reads the nights that
are already in the nights dir, the ones run by hand included, and keeps no state of
its own.

| situation | answer |
|---|---|
| the latest version could not be looked up, or the catalog has no answer for the agent | `blocked`; the night is exit 2, never "nothing to do" |
| no concluded core night on the latest version, and it is not the verified one | `core` |
| the last concluded core night on the latest version is red, no red cell is attributed to the version (`drift`), the version is not the verified one, and it has had fewer than 3 core nights | `core`, naming the red cells |
| the last concluded run of the agent is 7 days old or older, or there is none | `canary` |
| otherwise | `skip`, naming the verdict and date it rests on |

- A run is **concluded** when the night finished and no selected cell is NOT RUN,
  halted or without an attempt. A night that was not concluded is due again, and
  is told as a problem even when the cells that ran were green.
- A **core night** on a version is a `--versions latest` night that selected every
  core cell. All of them count towards the 3, concluded or not. A night over the
  installed versions counts as a run of the agent, never as proof of a version.
- A core night is **red** for an agent when one of its cells is, and also when the
  ref or `replaydata/` changed under the night or the agent's own login was
  damaged. Green cells of such a night prove nothing. Another agent's login does
  not count.
- Days are calendar days in UTC.
- A night that cannot be read is no evidence. It is named on stderr.

The night is **idle** only when every listed agent got a `skip` and no pull request
is missing (below). `nightly.sh --versions latest --shared-host` runs at most
twice, first for the agents due their core cells, then for the canary cells. After
a halt or an abort the second run does not start.

### What it leaves

Everything of one night is in `<nights dir>/<UTC timestamp>-scheduled/`:
the night dirs `core/` and `canary/` of the runs that were due, and
`scheduled.json`. That file is written first without an end time and completed
last. It holds the start and end, host and ref, the due answers with their
reasons, the verdict per agent, the reasons for red, the problems, the pull
requests (each with the night whose cells it rests on), the annotation, what was
sent, the outcome (`idle`, `green`, `yellow`, `red`, `could_not_run`) and the exit
code.

### The pull request for a verified version

When a core night verifies an agent's version that is not the verified one (all core
cells driven, none red, and at least one that held its spec), the script runs `of agent
update --verified-version` on a branch `nightly/verified-<agent>-<version>`, runs
the mutation suites that commit selects (`tools/preflight.sh --changed --chunk
1/1`; the push looks for their pass and starts none), pushes the branch with
`tools/push-attested.sh` and opens a **draft** pull request. Its text lists every
known failing cell, format change and flaky cell, the host, the ref and the date (`of nightly outcome
<night-dir> --body <agent>`).

It is a draft because `/ir:pr-merge` merges ready ones of trusted authors by
itself, and this record needs a person. Nothing here merges, or marks one ready.
When a pull request for the branch already exists, in any state, nothing is done.
A night without a red cell whose version is still not recorded (a damaged login, a
moved ref, only known failing cells) is a problem, with the reason.

A pull request that could not be opened is a problem too, and the next night tries
again, from the directory of the night whose cells held. It drives no cell for
that. `of nightly due --json` names that directory as `held`: the last scheduled
night whose core cells held on the latest version, while that version is not the
verified one. So a night that was killed between its cells and its pull request is
made up for as well. It waits while the last core night on the version, or the
last run of any cells on it, is red (tonight's canary included). It stops when a
scheduled night has opened or found the pull request, merged or not. A try that
fails is told every night. Three things stay manual, and the first two are told
every night too:

- The branch is on origin and never had a pull request, because opening it failed
  after the push. The night does not know what the branch holds and leaves it
  alone. Open the pull request by hand, or delete the branch and the next night
  starts over.
- A local branch of that name exists and is not on origin. A night that is killed
  in the gates before the push leaves one, checked out in its worktree under
  `.claude/worktrees/`. Remove the worktree, then delete the branch.
- The version held in a night that was started by hand. The night does not open a
  pull request for that one.

One draft goes untold: when a night is killed right after it opened the pull
request, the next night records it as `exists` and tells nobody.

### Telling somebody

`IRRLICHT_NIGHTLY_NOTIFY` names a program (a path or a name on PATH, not a command
line) that gets one argument, a text of at most 900 characters. It is called at
most once a night: for a red night, a night that could not look or run, and a new
pull request; not for an idle or a plain green or yellow one. The text names
agents, cells, versions, which runs had no red cell, and the judge's reasons. It holds no
agent output, and the home folder is replaced by `~`. Unset, nothing is sent and
the output says so. A notifier that fails makes the run exit non-zero.

`IRRLICHT_NIGHTLY_ANNOTATE` names a program that is called with the night's
directory when a cell is red, once the record is complete. It starts in the
background and nothing reads its result, so it cannot change a verdict; its output goes to `annotate.log`. The brief
for whoever annotates is
[onboarding-nightly-annotation.md](onboarding-nightly-annotation.md).

### The dead-man check

A schedule that stopped tells nobody. A second one checks the first:

```bash
S=$(git -C "$R" show origin/main:tools/onboarding-factory/scripts/nightly-scheduled.sh) &&
  /bin/bash -c "$S" nightly-scheduled --check
```

It is exit 0 only when the newest `scheduled.json` has an end time within the last
26 hours (`--max-age-hours`). No directory, no file, no end time, an end time in
the future or a file that does not parse is exit 1 and a notification. Give it the
same `IRRLICHT_NIGHTLY_NOTIFY` and `IRRLICHT_ONBOARD_NIGHTS_DIR` as the night. It
also finds the case that the night itself cannot tell: that no worktree could be
made.

### Not done by any of this

Creating the schedule, deleting old night dirs or prefixes, filing issues, and
merging.

## Known limits

No time bound covers an install, the version probe, `agent_preflight`, `of record
check` or `of shape`, nor the night as a whole (only each `run-cell.sh` attempt is
bounded, `NIGHTLY_CELL_TIMEOUT`, default 1800 s). The GitHub lookup reads one page of 100
releases.

codex gives a night and the user's own session no common lock on the login, so both
could refresh the token at the same moment: 0.147.0 locks only inside its own
process, and 0.180.0 locks `auth.lock` in its `CODEX_HOME`, which is the night's
own. pi has one: 0.83.0 and 1.11.0 lock the real file behind the link before they
write it (the `realpath: false` in 0.83.0 is on the lock it reads with).

The manifest's versions are read by run-cell from its PATH, not from inside the
agent's pane. That the pane resolves the same binary rests on tmux handing it the
caller's PATH; no live latest-mode night has confirmed it yet.

An agent that updates itself inside its prefix turns every later cell of that
agent red with a version mismatch, at two runs per cell. codex, gemini-cli, aider,
copilot, deepseek-harness and hermes have no known switch against that
(`agent-install.sh --env`).

codex from 0.179.0 runs its sessions in a background server, one per
`CODEX_HOME`, that replaced itself with the newest release 5 minutes after its
start while `codex` on PATH stayed the version under test (measured 2026-12-23:
15 of 20 runs asked for 0.179.0 were written by 0.180.0). Its driver pins the
server to the `codex` under test before a run and stops it when the run ends
(`replaydata/agents/codex/app-server.sh`), and the judge holds the version in the
transcript to the requested one (`session-versions.sh`; only codex has one). In
`~/.codex` the driver pins nothing, and a server that was already running is
never stopped. A `--versions latest` night gives codex a home of its own (above).
A night over the installed versions does not, and can end red with `a session was
written by <version>`.
