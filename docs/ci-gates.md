# CI Gates — What Runs, Why It's Trustworthy, and How to Reproduce It Locally

Referenced from [AGENTS.md](../AGENTS.md)'s Testing section. This file
carries the detailed write-up for every gate that isn't a permission/hook
contract family (those live in
[testing-contracts.md](testing-contracts.md)) or a replay/Swift-specific
suite (those live in [replay-testing.md](replay-testing.md) and
[swift-testing.md](swift-testing.md)): the core `go test` + architecture +
ARS score gates, and the two code-health scans that are run by hand; the
skill-file, static-site, POSIX-shell, and bash linters and
the recording-driver teardown tripwire and the sourced-shell-library and
shell-lib-suite-runner tripwires; the
extract-and-execute harnesses over the ARS badge job, the coverage
badge job, the replaydata deletion guard, the Swift snapshot-evidence copy
step, and the Swift test-harness source step; the "which bash a workflow step
gets" derivation; the web test suites; and `tools/preflight.sh`'s full Local
CI parity section (chunking, the budget, and what it makes visible).

- Unit + e2e: `go test ./core/... -race -count=1` (includes the headless
  daemon startup smoke test — boots a real `irrlichd` on an ephemeral port
  under `t.TempDir()`, so it never touches the production daemon).
- Architecture: `core/architecture_test.go` (runs automatically as part of
  `go test ./core/...`) statically enforces the hexagonal import direction
  from Key Conventions — `domain/` may not import `ports/`, `adapters/` or
  `application/`, `ports/` may not import `adapters/`, `application/services/`
  may only reach `adapters/inbound/` through `ports/`, and `pkg/` — the
  shared leaf layer depended on from domain, adapters, application and
  cmd alike — may not import `adapters/` or `application/` at all. It checks
  **direct** imports only, so a rule constrains the edges a package declares,
  not what those edges drag in transitively. `pkg/` was unbound until #1391,
  where the natural fix for a decode shared between `pkg/tailer` and the
  `hookjson` adapter was an import that no rule in the table forbade; the
  shared code went to a new leaf (`core/pkg/jsonc`) and the missing rule was
  added with it.
  A second architecture rule lives beside it in
  `core/architecture_hookbody_test.go` (#1389) and is deliberately a separate
  file: the layering table asks a question about the IMPORT GRAPH, while that
  one asks which EXPRESSIONS a function may contain, and needs
  `NeedSyntax|NeedTypes|NeedTypesInfo` over a narrow pattern rather than
  `NeedName|NeedImports` over the module. It enforces that inside
  `core/adapters/inbound/agents/...` an inbound `*http.Request`'s body may be
  read only by `hookjson.readBody`, the single decode both of that package's
  entry points (`DecodeConfined`, `DecodeSealed`) funnel through — see "Hook
  path confinement" in [testing-contracts.md](testing-contracts.md) for why. Its corpus is `core/architecture_hookbody_shapes_test.go`: one file
  per spelling (decoder in a variable, `io.ReadAll`, an aliased body, a helper
  in another file, `r.FormValue`, a request stashed in a struct field) pinned
  to the verdict the detector must return, plus two `want:false` cases —
  `*http.Response.Body` and `r.Method` — that pin the false positives a
  name-based rule would produce. Every case asserts the construct it plants is
  actually present in its own source before any verdict is checked, because a
  corpus that quietly stops containing its own test cases reads as a pass.
- Architecture score: `tools/ars-gate.sh` flags it when the Agent Readiness
  Score (composite or any category) regresses vs `origin/main` — advisory,
  not a merge gate: it runs as a PR check (`.github/workflows/ars-gate.yml`,
  not required by branch protection) and is mirrored locally by
  `tools/preflight.sh`'s `arch` gate (see "Local CI parity" below). A
  red result is a prompt to look closer, not a block — use judgment on
  whether the regression is worth addressing before merging. Deterministic
  and workflow-agnostic: it fires on any push, not tied to a specific agent
  skill.
  **What IS required is stated here positively**, because "not required by
  branch protection" appears twice in this section and nothing said what is —
  the sentence #1432 filed as the one creating the false impression. Measured
  with `gh api repos/ingo-eichhorst/Irrlicht/rulesets/15993081`: the "Protect
  Main" ruleset is active on `main` with **zero** bypass actors and carries
  `pull_request`, `required_linear_history`, `deletion`, `non_fast_forward`
  and `required_status_checks`, whose required contexts are exactly **`go-test`
  and `build-test`**. Classic branch protection on `main` is empty
  (`.required_status_checks.contexts` is `[]`), so the ruleset is the whole of
  it. When #1432 was filed (2026-08-09) that ruleset carried no
  `required_status_checks` rule at all, so this is a behaviour CHANGE, not a
  restatement. Its consequence is #1432's own scope item 3: a **CONFLICTING**
  PR dispatches no `pull_request` workflows, so those two checks come back
  ABSENT rather than red — and an absent required check reads as "waiting for
  status to be reported", i.e. indistinguishable from still-queued. That is
  correct behaviour with a confusing symptom; rebase the PR and the checks
  appear.
  The ARS score is also what the README's ARS badge shows, and since #1654 it
  is published the way the coverage one is: `.github/workflows/ars.yml`
  PATCHes a shields.io endpoint payload into the badges gist on every push to
  `main` and writes nothing to the repository. It used to commit a rewritten
  README.md and push it to `main` — which the `pull_request` rule above refused
  on every run from 2026-04-26 onward, silently until #1647.
- Code health is no PR check. Two tools look at `main` instead, both from the
  build host, by hand or in the monthly clean-up, never in CI: SonarQube Cloud
  for concrete findings and repowise for a score (the next two bullets).
  CodeScene did this job until #2364 (owner decision 2027-01-01) took it out of
  the repo; its GitHub App posted its last PR check on #2257 (2026-12-21). Its
  name is off the advisory list in `tools/pr-merge-candidates.sh`, which now
  holds only `ars-gate`. If the app ever posts again, a red one counts like any
  other red check, and the PR waits.
- SonarQube Cloud is not a CI check (owner decision 2026-12-28, #2352): no
  workflow scans, and the project's automatic analysis is off, because the
  server refuses a local scan while it is on. `tools/sonar-scan.sh` scans a clean
  copy of `origin/main` on the build host and publishes it, and findings are
  fixed in batches. So a finding counts as gone only after the merge and the next
  scan: on this project's plan the server answers 403 for the results of any
  other branch. Exclusions, and the one rule that is off (`shell:S7679`), are in
  `sonar-project.properties`; a commit without that file is refused.
  `tools/sonar-scan.sh --trial` scans `HEAD` under a throwaway Sonar branch and
  deletes it, which proves the scan and its server-side task and nothing about
  findings. `tools/lib/sonar-scan_test.sh` drives each way a run can fail.
  `/ir:sonarqube-report` reads the published findings (rule, message, file:line,
  fix effort) through `tools/sonarqube-report.sh`, which needs `SONAR_TOKEN` in a
  local `.env` — see `.env.example`.
- repowise (#2364) gives a code-health score, and is no CI check either: the
  owner decided on 2027-01-01 that it runs like Sonar.
  `tools/repowise-scan.sh [--top N]` scans a fresh clone of `origin/main` on the
  build host (macOS only, about two minutes) and prints the score for production
  code, the hotspot score and the weakest files. Production code is repowise's
  own choice: no tests, and nothing under `tools/` or `examples/`, so a weak script
  there is never in the list. It installs the pinned repowise
  0.66.0 from `tools/repowise-requirements.txt` by hash into
  `~/.cache/irrlicht/repowise`, and runs it without network and with writes only
  into the run's own temporary directory. It covers Swift, which
  `tools/ars-gate.sh` does not: that one scans `core/`. **The score is a hint, not
  a target.** In the trial (#2364) it did not find the files with later bug fixes
  better than the number of commits or the file size did, so a low score is a
  reason to read a file, and alone no reason to refactor it.
  **Never run a plain `repowise init` in a checkout**: it installs Git hooks and
  edits Claude Code and VS Code settings. The script is the way to run it.

- Skill files: `tools/skill-lint.sh` reads every `.md` under
  `.claude/skills/` plus any other tracked `SKILL.md` (there is one under
  `tools/irrlicht-design-system/`) — the files that tell agents how to triage,
  plan, implement and review, and which had no mechanical coverage at all
  until #1209 (PR #1204 changed two of them, `preflight.sh --changed` skipped
  all ten gates, and thirteen PR checks went green having read nothing that
  changed). Unresolved conflict markers, leftover `{{TOKEN}}` / `REPEAT:` /
  `OPTIONAL:` template scaffolding and an unbalanced code fence are hard
  failures; the internal-reference, list-count and frontmatter checks are
  heuristics and only warn until their noise floor is known (`--strict`
  promotes them, which is how one gets hardened). The fence and frontmatter
  checks exist because skipping is how the linter tells "documents a marker"
  from "has one" — so an unbalanced delimiter would otherwise silence the rest
  of the file. That is the parse-failure rule at the top of this section in its
  local form. Runs as
  its own `skill-file lint` gate in `tools/preflight.sh` (scoped to skill
  markdown plus the linter itself) and unscoped as test.yml's "Lint skill
  files" step — first in the job, before `setup-go`. Its own tests are
  `tools/lib/skill-lint_test.sh`, over the fixture corpus under
  `tools/lib/testdata/skill-lint/` — so the assertions never move when a real
  skill file is edited, and `testdata/` is excluded from the gate's own walk
  because those fixtures are deliberately corrupt.
- Static site: `tools/site-lint.sh` (#1894) checks every page under `site/`
  for a dead local `href`/`src`, an unclosed block element, a missing `<title>`
  or canonical link, and a sitemap URL naming no file (errors), plus a docs page
  absent from `site/sitemap.xml` (a warning; `--strict` promotes it). Runs as
  linux.yml's "Lint the static site" step and as `tools/preflight.sh`'s `site`
  group; its mutation corpus is `tools/lib/site-lint_test.sh`.
- Third-party notices: `tools/third-party-notices.sh --check` fails when a
  component compiled into a release has no entry, or an entry without its
  version, licence id or licence text, in `THIRD_PARTY_NOTICES.md`. The
  components are the Go modules `go list -deps ./cmd/...` links in `core/`, the
  Go standard library, the Swift packages the app's non-test targets use, and
  the npm packages `platforms/vscode/src` imports, which esbuild copies into the
  `.vsix`. The release build checks that last list against the finished bundle.
  The fix is always `tools/third-party-notices.sh`, which rewrites the section;
  never edit it by hand. A version bump that leaves an entry behind prints a
  note and passes, so a dependency PR stays green. `tools/build-release.sh` runs
  the stricter `--check --exact` before it builds, and the release skill
  regenerates the file first. Runs as linux.yml's "Check the third-party
  notices" step and in `tools/preflight.sh`'s `tools` group. Its tests,
  `tools/lib/third-party-notices_test.sh`, remove entries from a copy of the
  committed file and require the check to name each one.
- POSIX shell scripts: `tools/posix-lint.sh` checks every file git knows
  about — tracked, plus **untracked and not gitignored** (#1611) — whose
  **first line** is a `#!/bin/sh` shebang; today eight, by the
  `posix-lint: N file(s)` line it prints on every run: `site/install.sh`,
  `site/relay.sh`, `tools/linux-replay-entrypoint.sh`, `tools/git-hooks/shim`,
  `platforms/herdr/irrlicht-usage/usage.sh`, and `examples/vm-pool/guest/`'s
  `entrypoint`, `report-state` and `stub-agent`
  (#1591 brought the shim into scope, which is the whole reason that file was written in
  POSIX sh rather than bash). Line 1 only, because
  `tools/lib/install-uninstall_test.sh` is a bash file that writes `#!/bin/sh`
  stubs inside a heredoc, and a content grep would try to lint it as POSIX sh.
  The untracked half is #1611 and it is #1591's own consequence one layer
  down: once `changed_files_vs_origin_main` counted untracked files, a brand
  new `#!/bin/sh` script DID put this gate in scope, and a gate walking
  `git ls-files` then could not see the file that summoned it — `ALL PASS`
  over a file it never read, this gate's founding incident arriving through
  file selection. Untracked paths join the SAME stream and the SAME loop as
  tracked ones rather than getting a second walk, so the `testdata/` exclusion
  and the line-1 rule cannot apply to only half the set; the mis-implementation
  is not hypothetical — measured, a second walk lints the deliberately-corrupt
  fixture corpus and the linter's own bash source.
  It runs two different kinds of check on each file: a real POSIX shell's
  parser (`dash -n`) and **every** static bashism linter installed —
  `shellcheck --shell=sh` filtered to its POSIX-compatibility codes
  (`SC3xxx`, plus `SC2039` and `SC2112`/`SC2113`, so general style debt stays
  out of scope) and `checkbashisms`. Both kinds, because the parser alone is
  far weaker than it looks: measured one bashism per file, `dash -n` catches
  **3 of 8** — it flags arrays, process substitution and the `function`
  keyword, and accepts `[[ ]]`, `${v,,}`, `+=`, `echo -e` and `source`, where
  either static linter catches all eight of those. *Every* installed linter
  rather than the first one found, because the two disagree beyond that
  sample: `checkbashisms` accepts `local`, `set -o pipefail` and `echo -n`,
  which `shellcheck` rejects (SC3043/SC3040/SC3037) and which an installer
  accretes. CI has shellcheck and not checkbashisms, so preferring the other
  one locally would let a developer's preflight pass a diff CI rejects —
  running both is monotone, and a run without shellcheck says out loud that
  it is weaker than CI. That gap is #1423: `site/install.sh` reaches users as
  `curl … | sh`, which on Debian and Ubuntu is dash, so a bashism lands on a
  new user's first command before anything is installed that could report it.
  The gate lives in **`linux.yml`**, not test.yml, and the placement is the
  decision rather than an accident — ubuntu-latest is the only runner where
  `/bin/sh` is genuinely dash *and* the image ships shellcheck (0.9.0); the
  macos image ships none, and test.yml's `go-test` job is pinned to macOS for
  the runtime paths in `go test ./core/...`. Mirrored locally by
  `tools/preflight.sh --only posix`. **Three ways out are hard failures, not
  skips** — no POSIX shell, no static linter, and an empty file set — because
  a gate whose absence reads as a pass is the exact defect it was built to
  remove. Its tests are `tools/lib/posix-lint_test.sh` over the corpus under
  `tools/lib/testdata/posix-lint/`: one deliberately-broken fixture per
  bashism class, committed rather than improvised so the mutation evidence
  outlives the PR, plus a clean `good-clean.sh` as the vacuity guard,
  `noisy-but-posix.sh` (POSIX-clean but SC2086-noisy) pinning the severity
  filter in the one direction the `bad-*` files cannot reach, and two cases
  pinning the refusals. That suite runs in `linux.yml`, **not** in test.yml's
  `tools/lib/*_test.sh` loop — it needs a linter the macOS image lacks, and
  the loop skips it by name for that reason. One of those cases exists because the first
  draft of the linter reproduced #1423 inside itself — it piped into `grep`
  and tested the capture for emptiness, so a linter that failed to run came
  back empty, empty read as clean, and it printed `ALL PASS` over an installer
  carrying a deliberate `[[ ]]`. `testdata/` is excluded from the gate's own
  walk, the same split `skill-lint.sh` draws. Separately,
  `install-uninstall_test.sh` now *executes* the installer under `dash` rather
  than `sh` (macOS ships `/bin/dash`), which is the runtime half — it reaches
  only the lines a case runs, where the linter reads every line.
- Bash scripts: `tools/bash-lint.sh` runs `shellcheck --shell=bash
  --severity=warning` over every file git knows about — tracked, plus untracked
  and not gitignored — whose **first line** is a bash shebang. The live count
  is the `bash-lint: N of M bash file(s)` line the script prints on every run
  (83 files at #1684, plus the 34 #1687 brought in; a hand-kept total here
  went stale as scripts were added), and until #1684 **no static
  linter read one of them**: the bullet
  above selects on `#!/bin/sh` line 1, deliberately (#1611), so every bash file
  fell through — including the bounded gate runner (`gate-budget.sh`), the
  pre-push hook's own scoping rules (`changed-files.sh`), the shared suite
  runner and every extract-and-execute workflow lock, i.e. the machinery
  deciding whether the other gates pass. Same file-selection blindness class as
  #1423 and #1611. It found 26 findings, all fixed or annotated.
  Four decisions are load-bearing and each was measured rather than preferred.
  - **DEFAULT-IN, opt-out with a reason.** The scope is not a prefix list — it
    is everything, minus the declared `EXCLUDE` globs each carrying its
    justification, and an exclusion that matches NOTHING is a hard refusal
    (exit 2) rather than a no-op, the same both-directions existence check
    `TW_EXEMPT_KEYS` and `nilTolerant` get. So a bash file added anywhere is
    covered by existing. Since #1687 **exactly one** family is out — the
    deliberately-corrupt `testdata/` corpora — which puts more weight on that
    refusal than it carried before: it is now the only proof the existence
    check works, so a second exclusion owes its own arm in the suite.
    #1687 brought in the other two, the recording rig's per-agent drivers
    (`replaydata/**`, 33 files) and the `.tmpl` they are generated from: 89
    findings, all fixed or annotated, and **byte-identical on 0.9.0 and
    0.11.0**, which extends the version-agreement measurement below to that
    corpus rather than assuming it carries. Why they were worth it beyond the
    count: #1388/#1694 found codex's driver had ROTTED against codex-cli
    0.147.0 and produced a healthy-looking fixture — `driver.exit-reason: ok`,
    zero rollouts — from a run that did nothing. Ten drivers steer live TUIs by
    grepping literal strings, and no static analyser had read one of them.
    Of the 78 SC2034s, 77 were verified cross-file seams and annotated per
    site; the one with no consumer anywhere (`SKILL_DIR` in the gastown driver)
    was deleted rather than annotated, which is the distinction the rule turns
    on.
  - **A severity FLOOR, not posix-lint's named code set**, and the reason the
    precedent was not followed is that SC3xxx is a closed family by definition
    while "bugs in bash" is not: an opt-in code list is not enforced on a code
    shellcheck adds later. The floor is `warning` because that is where the
    VERSION SPLIT vanishes. Measured per-file over the whole corpus with 0.9.0,
    0.10.0 and 0.11.0 binaries side by side: at `warning` all three are
    **byte-identical** (26 findings, same line:col); at `style` they are not,
    and the asymmetry runs in BOTH directions with the damage on the CI side —
    138 findings CI's 0.9.0 reports which a local 0.11.0 cannot produce
    (137 × SC2317) against 25 the other way (SC2329). A `style` floor would
    make `preflight --only bash` pass a diff linux.yml rejects, the exact
    round-trip posix-lint's monotonicity argument exists to prevent. `-x`
    (external sources) is off, also measured: these libraries source through
    variable paths, so it changed the count by zero.
  - **ONE FILE PER INVOCATION.** Measured: shellcheck given several files at
    once suppresses SC2034 for a name used in ANY of them — one file alone
    reports 2 findings, the same file beside `await-gone.sh` reports 0. A
    multi-file gate's verdict would depend on which other files shared the
    command line, which `--changed` scoping makes differ between a push and
    CI's full run. It is also why the count is 26 where a single multi-file run
    over the same tree says 15.
  - **A comment line whose FIRST word is the linter's name is a DIRECTIVE**, and
    an unparseable one makes shellcheck ABANDON the file — every later finding
    silently disappears. That is inside the floor (SC1072/SC1073 are `error`)
    for the same reason `posix-lint.sh` refuses to filter its parse-abort codes
    into silence, and it is the gate's most valuable rule: it caught the
    construct **four times in this PR's own new prose**, and
    `replaydata/_lib/drive/contracts.sh` carried it from #508 until #1687 —
    for that whole time shellcheck's ONLY output for that file was the two
    parse errors. **No extra guard was added for it in #1687, because the floor
    already refuses it**: with the file in scope the gate goes red on
    SC1073/SC1072, measured on 0.9.0 and 0.11.0 alike. Note the correction to
    #1687's own framing while quoting it — "rewording that one line surfaces an
    SC2005" is true at shellcheck's DEFAULT severity and false at this gate's,
    since SC2005 is `style`; at `--severity=warning` the reworded file reports
    nothing. What the floor buys is not the hidden finding but the end of the
    abandonment, i.e. that any finding a future edit introduces is visible at
    all. The
    sibling SC1125 is the `# shellcheck disable=SCxxxx — <prose>` spelling; the
    disable IS still honoured (measured on both versions), but the reason must
    go behind a second `#`.
  The sanctioned escape hatch is a per-SITE `# shellcheck disable=SCxxxx  #
  <reason>` naming its consumer's `file:line` — the 94 SC2034s those two PRs
  added are all that (17 at #1684, 77 at #1687), each verified then to have a
  real reader — and never a code
  removed from the gate.
  A directive covers only the NEXT command, so four adjacent knob assignments
  need four. Two consequences #1687 measured and had to work around: a `;`-
  joined declaration line (`A=(); B=(); C=()`) takes a directive only on its
  FIRST assignment, so such lines are split one per line rather than left with
  a directive that appears to cover three and covers one; and a directive
  placed before the file's first COMMAND applies file-wide, which is a blanket
  disable wearing a per-site shape and is not used.
  It lives in **`linux.yml`** beside `posix-lint.sh`, but for a DIFFERENT
  reason, and the difference is the decision: posix-lint needs ubuntu because
  `/bin/sh` must genuinely BE dash there — a property of the runtime — whereas
  shellcheck is a static analyser that reads no interpreter, so neither the OS
  nor the arch enters the verdict (the 0.9.0 measurement above was taken from an
  x86_64 binary under Rosetta on arm64 macOS and agrees byte-for-byte with a
  native arm64 0.11.0). What picks the host is only that the ubuntu image ships
  shellcheck and macos-latest ships none. Mirrored locally by
  `tools/preflight.sh --only bash`. Its tests are `tools/lib/bash-lint_test.sh`
  over the committed corpus under `tools/lib/testdata/bash-lint/` — one
  deliberately-broken fixture per rule class, `good-clean.sh` as the vacuity
  guard, `style-noisy-but-warning-clean.sh` pinning the floor in the one
  direction the `bad-*` files cannot reach, and the abandonment fixture proved
  by REWORDING its directive line and asserting the hidden SC2115 appears.
  That suite runs in `linux.yml` for the same reason posix-lint's does
  (above) — it is the loop's SECOND skip
  argument. `shell-lib-suite_test.sh` now derives that list from the workflow
  step and existence-checks every name, because the one-file check it had would
  have gone on passing while saying nothing about the new entry.

- Recording-driver teardown: a Go tripwire,
  `tools/onboarding-factory/internal/driverteardown`, over every
  `replaydata/agents/*/driver-interactive.sh` enumerated from disk, so a new
  adapter is covered the day it lands rather than the day someone remembers it.
  It grades four invariants — a `tmux kill-session` in the EXIT-trap handler or
  at top level is never gated on a liveness flag (INV-1), a driver that launches
  tmux installs a `trap … EXIT` whose handler tears the session down (INV-2),
  every session name it mints carries the driver's own `$$` as a `-`-delimited
  field (INV-3), and a handler that writes `driver.exit-reason` cannot write the
  verdict variable's INITIAL value on an abort path (INV-4).
  INV-4 is the one guarding a regression the #1825 fix would otherwise have
  shipped, so it is the one most easily weakened by accident: before that fix an
  aborting driver wrote no `driver.exit-reason` at all and `run-cell.sh` read the
  absence as `unknown`, but a trap writing `"$EXIT_REASON"` unconditionally turns
  that absence into the initialiser — `ok` — reporting SUCCESS for a run that
  never formed a verdict. Nine drivers had that hole, six of them before the trap
  work started. A handler writing a literal rather than a variable has no
  initial-value hazard and is exempt BY DERIVATION, not by an allowlist
  (opencode, whose inline trap writes no verdict at all).
  INV-1 says "at top level", not "the end-of-run sweep", and the two are not the
  same set: a driver whose step dispatch is a top-level `while … case` — copilot
  today — has its per-step kills classified as teardown. They are ungated, so it
  passes; the note matters because a kiro-cli-shaped step guard would read as a
  violation there.
  It is the STATIC half of a pair: the runtime half is
  `tools/onboarding-factory/scripts/lib/tmux-teardown-check.sh`, which
  `run-cell.sh` calls after the driver returns to assert no session carrying
  that run's `driver.pid` survived. That runtime check matches on the pid
  alone, so it is only sound while INV-3 holds — which is exactly why INV-3 is
  enforced rather than assumed, and why the two halves are named in each
  other's headers.
  Structure, not text, separates a teardown site from a legitimate step-level
  guard: both spellings of the gate are byte-identical, so INV-1 grades a
  `kill-session` inside the EXIT-trap handler or at top level, and leaves one
  inside an ordinary function alone (kiro-cli's `step_exit_clean` /
  `step_sigkill` entry guards are correct — `reset_session` aliases a retired
  slot number onto a live slot's pane). The accepted blind spot is a driver
  that moves its end-of-run sweep into a helper function; INV-2 still binds
  there. Every structural assumption is a refusal rather than a best-effort
  parse — an unclosed function, an unbalanced `if`/`fi`, a `tmux new-session`
  with no `-s`, an empty file, or a driver where INV-1 graded nothing all
  return errors, so "found no violation" and "could not look" never produce
  the same output. #1825 is the incident: `step_exit_clean` signalled a
  graceful exit, slept a second, and marked the slot dead without observing
  it; the teardown loop was gated on that flag and skipped the only session
  that needed killing. Nine recordings in one morning each leaked a live
  `claude` and its tmux session.

- Sourced shell libraries: not a contract family — a tripwire,
  `tools/lib/shell-lib-errexit_test.sh`, over every `tools/lib/*.sh` that is
  not a `*_test.sh`. Each function it can drive must, under a caller's
  `set -e`, return what its library DOCUMENTS rather than aborting the caller,
  and must leave the caller's shell options byte-identical. It exists because
  three issues in a row were the same defect in a different file — #1629 (a
  workflow step reading `$?` on a line GitHub's implicit `-e` never reached),
  #1633 (`swift_suite_run`'s post-timeout kill sequence aborting before
  `return 124`), #1635 (`budget_run`'s backgrounded child inheriting errexit
  and dying before writing the status file that is its "it finished" signal,
  so a gate that failed instantly was reported as a TIMEOUT that burned the
  whole budget) — and each sibling was found only because someone happened to
  look. These files are SOURCED, so they run with whatever options their caller
  has, and none of them said anything about that. Four things are load-bearing:
  - **Bare statement position is the whole point.** Every other calling shape —
    `if f`, `f || x`, `x=$(f)` — makes bash ignore errexit for the whole
    function body, and (measured on 3.2.57) for a subshell that body
    backgrounds as well. The very call that came back 1 instead of 3 against
    the unfixed `gate-budget.sh` returns 3 written as `budget_run … || rc=$?`,
    so a lock written that way is green against a broken library.
  - **`$(set +o)` cannot capture the options.** bash 3.2 reports errexit and
    nounset as OFF inside a command substitution regardless of the parent —
    measured, same shell, same instant: `$( )` gives `set +o errexit` where a
    redirect to a file gives `set -o errexit`. A probe built the obvious way is
    byte-identical before and after any leak and can never fail. The redirect
    spelling is used, and `tw_fixture_leaks` is its committed guard.
  - **No function is blind-called.** Each has a named setup+call recipe;
    expected statuses are chosen DISTINCTIVE (0, 2, 3, 124) because a documented
    1 is indistinguishable from an errexit abort, which also exits 1. Anything
    undrivable is named in `TW_EXEMPT_KEYS` with its reason:
    `swift_suite_run` on a non-Darwin host, inactive on macOS where the suite
    actually runs; `assert_mutation_is_red` (#1839), which drives
    `tools/mutate.sh` against a real tracked file and needs a clean worktree;
    `assert_swift_test_goes_red` (#2164), the same against a tracked Swift
    file plus a full `swift test` build; `judge` of `nightly-mutation-rig.sh`
    (#2231) and the functions of `kiro-ide-mutations.sh` (#2192), two files
    whose sourcing is already a run; and the `lpv_*` functions of
    `local-preflight-verify.sh` (#2264), which is executed, never sourced.
    Recipe keys and exemption keys are existence-
    checked against the walk in BOTH directions, so a library that stopped
    being walked surfaces as its recipes naming nothing rather than as silence.
  - Its own mutation evidence is committed (`tw_fixture_correct` /
    `tw_fixture_aborts` / `tw_fixture_leaks`, four synthetic bijection cases,
    and a real walk over a directory holding three of the libraries,
    swift-suite.sh deliberately not among them — phrased that way rather than
    as "three of the four" because #1639 added a fifth and made that count
    stale). The
    fixtures matter in both directions: a leaked `set +e` is a *working* fix for
    the return value, so obligation (a) passes it and only (b) objects.
  What it buys over a hand-written lock was measured on this repo: deleting
  `_budget_kill_tree`'s own guard reddens the tripwire and leaves
  `gate-budget_test.sh`'s whole `-e` block green, because that helper is only
  ever reached through a region `budget_run` guards separately.
- Two defaults for shell logic, both learned the hard way and both re-broken
  inside the very PR that documented them (#1825, caught at review):
  - **A suite under a `lib/` directory is DISCOVERED, never listed.**
    `shell_lib_suite_run <dir>` globs `*_test.sh`, so a hand-written
    "run this suite" block beside it does not add coverage — it re-runs a suite
    the glob already found, and it re-creates the membership-by-hand problem the
    glob exists to remove. #1803 added two suites that a hand-typed list did not
    notice; #1825 then added two blocks four lines below the glob that had
    already picked them up, and each of those suites ran twice.
  - **Shell logic that needs a RUNTIME test gets marker-extracted, not
    re-implemented in the test.** Wrap the block in `# BEGIN <name>` /
    `# END <name>`, have the test extract and `eval` it against stubs, and make a
    missing marker a loud REFUSAL rather than an empty pass — a test that
    reimplements the code under test passes while the real code is broken, which
    is the same "graded nothing" failure a vacuity guard exists to catch.
    `tools/onboarding-factory/scripts/lib/run-cell-multi-teardown_test.sh` is the
    reference; the drivers' `cleanup()` handlers use it to prove INV-4's guard
    actually rewrites an aborted verdict, which the static checker cannot see.

- The shell-lib suite runner: `tools/lib/shell-lib-suite.sh` is the ONE
  implementation behind test.yml's "Test the shared shell libs" step and
  `tools/preflight.sh`'s `tools` gate. Before #1639 those were two copies of
  the same loop that disagreed about the only thing that matters: preflight's
  collected every file's status, CI's had no `|| rc=1` and — test.yml declaring
  no `shell:` and no `defaults:`, so GitHub's `bash -e {0}` applies (errexit
  only; see "Which bash a workflow step gets" below) — aborted on the FIRST
  failing file with every later file
  in glob order never run and nothing in the log saying so. One round trip per
  red file, on suites that take seconds each. The sharing follows
  `macos-swift.yml`'s own reason for sharing `swift-suite.sh`: CI and the
  pre-push hook judge a run by the same rules rather than by two
  implementations that can disagree. Three things about it are load-bearing.
  It prints a **census** — found / skipped / ran / failed — because "they all
  passed" and "the loop stopped early" had no distinguishing line in either
  predecessor. An **empty corpus is a named refusal** (status 2, distinct from
  1) rather than either predecessor's answer, both measured: CI's loop iterated
  once with the literal unexpanded pattern (nullglob is off by default and
  neither invocation changes it) and died with `No such file or directory`,
  while preflight's `[[ -e "$t" ]] || continue` filtered that out and returned
  0, passing silently. And the two callers' one remaining scope difference —
  CI skips `posix-lint_test.sh` and `bash-lint_test.sh`, which need linters the
  macos image lacks — is a list of **arguments**, each validated against the
  corpus before anything runs,
  so a skip that stops matching a real file is a refusal instead of a `case`
  pattern quietly matching nothing. Its tests are
  `tools/lib/shell-lib-suite_test.sh`, which grades the runner in BARE
  STATEMENT position as well as under `|| rc=$?`: bash suppresses errexit for a
  function's whole body when the call sits in a `||` position, so a runner that
  ran its files as bare `bash "$f"` statements is invisible from the `||` shape
  and from the CI step itself. Both predecessors are emitted verbatim there and
  re-measured on every run, which doubles as the vacuity guard — if bash ever
  stopped aborting, the fix would be protecting nothing and would pass for the
  wrong reason.
  A file that cannot run on the host at all has its own answer, distinct from
  pass, fail and refusal: it exits `SHELL_LIB_SUITE_SKIP_STATUS` (77) after
  writing one line of reason into `$SHELL_LIB_SUITE_SKIP_NOTE`, and the census
  gains a `self-skipped N (names)` column (absent when N is 0, so the line is
  otherwise unchanged). 77 without a reason is a FAILURE, because a status a
  file can exit by accident is not evidence of a skip. When
  `$SHELL_LIB_SUITE_SKIP_LOG` names a file, each self-skip is appended there;
  that is how preflight's tools gate prints its own `SKIP` row and closing note
  for them, since under `--budget` the gate runs in a background subshell. The
  one user today is the no-XCTest skip of the Swift mutation fixtures
  ([swift-testing.md](swift-testing.md)). Tests:
  `tools/lib/shell-lib-self-skip_test.sh`, with mutations in
  `tools/lib/swift-fixture-xctest-skip-mutations_test.sh`.
- The ARS badge job: `tools/lib/ars-badge-push_test.sh` EXTRACTS each of
  three of `.github/workflows/ars.yml`'s four `run:` steps (`Run ARS scan`,
  `Extract ARS badge`, `Update Gist with ARS score`) out of the workflow
  file and EXECUTES it against a stub, under the invocation that step
  actually gets — DERIVED from the workflow, today `bash -e` (see "Which bash a
  workflow step gets" below; this bullet claimed
  `bash --noprofile --norc -e -o pipefail` until #1650). Behavioural rather
  than a text scan, because a scan pins one spelling of a guard where running
  the block pins the property. The FILENAME now describes nothing in the file
  and is kept deliberately: it was written for a "Commit badge update" step
  (#1641), and #1654 deleted that step, so there is no push left anywhere in
  this workflow. Its header is the description instead.
  **The job could never do what it was built to do, and was green about it for
  four months** (#1654). It pushed the badge commit straight to `main`, which
  the "Protect Main" ruleset refuses — `GH013: Repository rule violations
  found` — and a rule violation is not a transient condition, so none of the
  five retries could ever clear it. Every run since 2026-04-26 computed a
  score, rewrote README.md on the runner and threw it away: README read
  `8.1/10` while the scan returned `7.9/10`. Before #1647 made the failure
  loud, it did that behind a green check. The fix is the other gist badges'
  shape — the extract step builds a shields.io ENDPOINT payload, a new "Update
  Gist with ARS score" step PATCHes it into the same badges gist coverage.yml
  already writes to (no new secret: `GIST_SECRET` and
  `COVERAGE_GIST_ID` were already configured), and README's badge became an
  `img.shields.io/endpoint?url=…` pointing at `ars.json` in that gist. Nothing
  is committed, so nothing can be refused, and the job dropped from
  `contents: write` to `contents: read` — a real reduction, since that grant
  existed only for the push and this job runs a third-party CLI (pinned by
  commit, but still) next to the workflow token.
  **What that deleted is a real loss and is named rather than glossed**:
  #1641's four obligations (the pre-fix retry loop replayed verbatim, five
  failed pushes exiting 0; the exhausted case failing loudly; the
  third-attempt arm proving the retry is still a retry; the clean paths) and
  #1655's six (the same loop against REAL git in a throwaway repo — the
  mid-rebase wreckage, the ordinary rejected push, the committed rejected
  `git rebase --abort` spelling, the unabortable-rebase refusal). "A rewritten
  guard replays its predecessor's cases" is about a guard being REWRITTEN;
  here the mechanism was REMOVED, and contorting those obligations into
  passing against a step that does not exist is the vacuous green this whole
  family is about. The retry-loop defect they fixed is now covered nowhere,
  because no retry loop remains in this repo's workflows — if one is written
  again, they are in git history at `ae85182f`. `workflow-step_test.sh` moved
  its real-workflow row and its `shell:` mutation target from
  'Commit badge update' to 'Run ARS scan' for the same reason.
  **The two steps that PRODUCE the badge are #1644's and they survived the
  deletion**: `ars scan … || true` followed by a `cat` that succeeds, then an
  extract step whose `if [ -n "$ARS_BADGE" ]` skipped in silence — three green
  steps and a frozen badge. The `|| true` was **not** protecting a legitimate
  low-score exit, and that had to be checked rather than assumed because the
  issue proposed leaving it in place: pinned v0.0.9 returns `ExitError{Code: 2}`
  only under `if p.threshold > 0`, this invocation passes no `--threshold`, and
  there is no `.arsrc.yml` to supply one — measured, the pinned binary scoring
  `./core` at 7.9/10 exits 0. So the scan's status is read (`|| scan_status=$?`,
  never a bare `; rc=$?`, the line #1629's implicit `-e` never reaches) and
  three outcomes are distinguished where there were two. A failed scan **fails
  the job**, because this workflow gates nothing: it runs post-merge on `main`,
  no PR and no merge depends on it, and its own "Install ARS CLI" step already
  fails the job for the likeliest transient cause (a `go install` outage) — a
  scan that could not run was the one failure here that was silent.
  Each refusal asserts EVERY other refusal's WORDING is ABSENT — nine of them
  now, across three steps, driven from one table rather than pairwise by hand —
  because a shared non-zero is satisfied by refusals that all fire together.
  Re-measured against the new extract step: deleting the missing-badge refusal
  leaves it exiting 1 via the URL refusal, so every status arm stays green and
  only the wording arms go red, exactly as #1644 measured on its predecessor.
  **The gist step is entirely new, so every one of its obligations passes the
  moment it is written**, and the two mutations worth carrying are the ones
  that do NOT simply flip a status. Dropping `|| curl_status=$?` makes a
  transport failure abort the step under the implicit `-e` with an EMPTY log —
  no annotation, no diagnosis, "could not be attempted" going silent — while
  the status arm stays green. And replacing the numeric-shape check on
  `%{http_code}` with a bare `[ -z … ]` lets a non-numeric code print
  `integer expression expected` twice, evaluate FALSE, and reach the SUCCESS
  line: a failed publish reported as a publish. Both spellings were
  coverage.yml's, noted here rather than changed there — which is what #1710 was
  filed about and has since fixed; the bullet below is where that step now lives.
- The coverage badge job: `tools/lib/gist-badge-guards_test.sh` is the
  same extract-and-execute treatment for `coverage.yml`'s "Update Gist with
  coverage" (#1710) — the step the bullet above found the defects in and left
  alone. (A second workflow with the same step sat beside it until #2364.)
  **Both defects were LIVE, on a badge that was working.** A transport
  failure never reached its own refusal (errexit aborts at an assignment from
  a failing command substitution, so `http_code=$(curl …)` ended the step
  before the `echo` — measured, exit 6 with no `HTTP …` line and no
  annotation), and a non-numeric `%{http_code}` reported SUCCESS (`[ "" -lt
  200 ]` errors and evaluates FALSE, both disjuncts do, and errexit exempts a
  failing command in an `if` condition — measured, exit 0 with the badge
  reported published on a run where the gist was never written). The second is
  #1654's own failure class, a silently frozen badge behind a green job, one
  workflow over. ars.yml's guards were ported rather than redesigned, so the
  two gist-writing workflows carry ONE shape.
  Three things are worth knowing. **The refusal table spans both gist-writing
  workflows**, six needles rather than three: this step's own, and ars.yml's for
  the same three failures, read back out of ars.yml so that a reworded one is an
  error and not a check that cannot fail. So a step that grew the other badge's
  sentence is caught, in either direction — that copy-paste is where this whole
  class came from. **The `000` comment was DELETED, not reworded**: it documented
  a branch errexit made unreachable, and a comment describing a branch that
  cannot execute is the reason nobody re-checks it. And the step moved from
  `/tmp/gist-*.json` to workspace-relative paths, matching ars.yml — a shared
  absolute path is not isolable per case, so two arms would read each other's
  response file.
  Mutation evidence is seven deliberate mutations, each seen red and each
  reverted (run again for #2364): the capture guard and the shape check removed
  from coverage.yml, its refusal given the ARS sentence, its success line
  deleted; and in ars.yml a refusal reworded, a refusal given the coverage
  sentence, and the success line given the coverage name. The first one is the
  one to remember — dropping `|| curl_status=$?` leaves every STATUS arm green,
  because the step still exits non-zero (7, from the abort); only the wording
  arms and the "reaching the line the abort used to skip" arm go red. That is
  #1644's measurement, reproduced two families on.
  The pre-fix body is committed verbatim and re-measured on every run
  rather than quoted in the PR, which is the permanent vacuity guard: if
  errexit ever stopped aborting on a failed capture, or `[` stopped evaluating
  a bad integer as false, the guards would be protecting nothing and would
  pass for the wrong reason. `preflight.sh`'s `tools` trigger covers the
  workflow, its sixth widening for this reason (#1591, #1629, #1639, #1641,
  #1645).
  **The decode is the guard that is easy to leave out**, and it is the same
  class of defect one level down. shields.io's STATIC-badge path is escaped
  (`--` is a literal dash, `_` and `%20` are spaces, `__` is a literal
  underscore, `%2F` is a slash) while the ENDPOINT schema takes plain text, so
  publishing the path's bytes renders a badge reading
  `Agent--Assisted%207.9%2F10` — wrong, permanently, and green about it. An
  escape the step does not model is a refusal rather than a guess. It needs TWO
  mutations, not one: skipping the decode entirely is caught by the
  percent-escape refusal acting as a second line of defence, so the arm that
  pins the decode itself is only discriminating against a decode wrong in one
  way the `%` guard cannot see — dropping just the `--` → `-` restore, which
  reddens exactly the payload-equality arms and nothing else.
  The **`contents: read`** claim is a lock, so it is driven against two
  deliberately mutated copies as well as the real file, and the real file is
  mutated too: a predicate that had stopped matching would read identically to
  a clean workflow.
  **No linter was built, and the measurement is the reason.** Over the
  multi-line `run:` blocks in `.github/workflows/`, a rule keyed on "the
  block's last statement is `echo`/`sleep`/`cat`/`printf`" flagged 6 and
  **missed the #1641 defect** — that loop was nested inside an `if`/`else`, so
  the block's last line was `fi` — while 4 of the 6 it did flag were correct
  code; a rule keyed on `|| true` flagged 2 and also missed it; "the block
  contains a loop" flagged 3, of which 1 was the defect. That subject is gone
  with the push step, but the conclusion is not: no candidate rule both catches
  its subject and stays quiet on the correct blocks, so a green would claim
  coverage it does not have — the same conclusion #1629 reached by the same
  measurement about a `$?`-keyed rule, and #1639 about the sibling family.
  `preflight.sh`'s `tools` trigger already carries `ars.yml` (#1641's widening,
  the fourth for this reason — #1591, #1629, #1639), so #1654 needed no sixth:
  the new assertions simply join the gate that already covers the file.
- The replaydata deletion guard:
  `tools/lib/replaydata-deletion-guard_test.sh` does to
  `.github/workflows/replaydata-deletion-guard.yml`'s "Detect deletions of
  load-bearing replaydata" step what the bullet above does to ars.yml —
  extracts it and EXECUTES it against a git stub, under the same derived
  invocation (`bash -e` for that step, which is why the step supplies its own
  `set -euo pipefail` on line 1). It is the same family's most
  expensive member, because that workflow is a **merge gate**: before #1645 its
  diff was captured as `deletions=$(git diff … || true)`, and an empty
  `$deletions` is the gate's SUCCESS condition — so a git exiting 128 produced
  no violations, printed `OK: no disallowed deletions` and exited 0, permitting
  exactly the #268 deletion the gate exists to refuse. **Where** the defect sat
  is the part worth carrying: this block was spot-checked and cleared TWICE
  during #1639 and #1641, both times on the strength of the classification
  LOOP, which is genuinely fine. The statement that decides the step's status
  is the loop's INPUT, one line above it — a `case` walk over `$deletions` can
  only ever be as good as `$deletions`, and nothing in the loop can see that it
  was handed an empty string by a failure rather than by a clean PR.
  Three outcomes now, never two: deletions found and disallowed (fail), no
  deletions (pass), and **could not determine** (fail, naming why). Three
  refusals implement the third, and the second of them is a SECOND measured
  hazard rather than defensive padding — `on: workflow_dispatch` carries no
  `github.event.pull_request`, so both `${{ }}` expressions expand to the empty
  string and `git diff "..."` is `HEAD...HEAD`: exit 0, no output, PASS. That is
  measured against real git in the lock, not stubbed, since a claim about how
  git parses `...` has to be made by git. Note honestly what each refusal
  independently buys: deleting the empty-context one still leaves the run
  failing, because an empty sha does not rev-parse either — what it uniquely
  buys is the DIAGNOSIS ("no pull_request context" rather than "the base commit
  is not present in this checkout", which points at the checkout instead of the
  trigger). The commit-presence refusal is the one that is defensive: with
  `fetch-depth: 0` no ordinary condition was found that makes `base.sha`
  unreachable, so unlike the other two it is not backed by a reproduction, only
  by the observation that it is one edit to the checkout step away.
  Two more things about the lock. `cell_is_live` reads the WORKING TREE, so
  "live cell" and "orphan cell" are properties of the directory a body runs
  in — every arm executes against a throwaway tree under `$TMP`, and the real
  deletion-guarded catalog is never touched. And what the stub CANNOT grade is
  said out loud: `git mv` is permitted because git's own rename detection
  reports an R that `--diff-filter=D` drops, not because of anything the step
  does, and detection is ON by default in modern git — so `--find-renames=50%`
  pins the threshold, not the behaviour, and that arm grades the invocation the
  step makes rather than claiming the step implements renaming.
  `preflight.sh`'s `tools` trigger gains this workflow, its fifth widening for
  this reason (#1591, #1629, #1639, #1641).
- The snapshot-evidence copy:
  `tools/lib/swift-snapshot-evidence_test.sh` is the same treatment for
  `macos-swift.yml`'s "Collect the skipped suites' pixels" step (#1646), and
  it is the family's cheapest member — a `cp -R` of the reference snapshots
  into the artifact whose status was read by NOTHING. That step opens with
  `set +e` for a good reason (its whole purpose is to run assertions that
  fail), so the failed copy neither aborted nor reached `bad`: green job,
  uploaded artifact missing the `__References__` tree, and therefore failure
  images with nothing to compare against. Three outcomes now — copied /
  nothing to copy / could not copy — plus a fourth no exit status can see, an
  empty tree, which `cp -R` copies with a cheerful 0. **#1646 is where
  extract-and-execute stopped being blocked by a real `swift test`**: the
  fixture checkout's `tools/lib/swift-suite.sh` SOURCES the repo's own library
  by absolute path and overrides only `swift_suite_run`, so the two predicates
  the body consults are production code reading a committed log fixture, and
  every outcome of a 20-minute macOS job is reachable in a second. That is the
  shape to copy for any step whose blocker is one expensive command rather than
  the body. Two arms carry more than they look: the references must be copied
  even when the RUN is judged bad (this job exists to publish a failed run, so
  a copy on the happy path only would ship nothing on exactly the runs the
  artifact is for), and they must not be counted as failure images — 53
  references would otherwise satisfy the "not one of the suites produced a
  failure image" guard forever. The re-audit is in that file's header rather
  than here: `exit "$bad"` decides, six guards write `bad`, and of the four
  statements it cannot see, one degrades loudly (a failed `mkdir -p` reaches
  two guards, not the one the issue claimed) and one is silent and cosmetic
  (`>> "$GITHUB_STEP_SUMMARY"`, whose text is already on stdout).
  This workflow was in `preflight.sh`'s `tools` trigger since #1629, so the
  trigger needed no sixth widening — the assertion simply joins the gate that
  already covers it.
  **The fourth is the one worth carrying, because #1677 pinned it WRONG on
  purpose and #1678 had to correct it.** `. tools/lib/swift-suite.sh` was also
  read by nothing, and that failure was never silent — every `swift_suite_*`
  call becomes "command not found", so the step exits 1. What it got wrong was
  the DIAGNOSIS, and by more than #1646 recorded: measured, **four** headlines
  fire at once, opening with `TRUNCATED` (which sends a reader to XCTest's
  stall detector, #1523) and closing with "not one of the five suites produced
  a failure image … #1615 has moved" (which accuses this workflow's own suite
  classification). #1677 recorded that as an audit finding and committed an arm
  asserting the wrong headline — loud, and honest about being wrong, but a test
  pinning incorrect behaviour reads as coverage, which is why it was filed
  rather than left as a note. Three outcomes now, on #1645's discipline and on
  the same shape as the copy: **loaded** / **could not load** (the source's
  status, now read) / **loaded and defines nothing** (`command -v`, because
  `. an-empty-file` exits 0 — the outcome no status check can see, exactly as
  an empty `cp -R` is). Both refuse before the run rather than adding to
  `bad`, since `swift_suite_run` produces everything the six guards judge.
  Two things the mutation runs settle. The wording arms are what
  discriminate and the status arms are not: dropping the source status check
  leaves the step still exiting 1 via the OTHER refusal, so only "naming the
  harness it could not load" and the mutual-absence arm go red — #1644's
  measurement, reproduced one family on, and the reason each refusal asserts
  every other refusal's wording is absent. And keeping both refusals but
  replacing `exit 1` with a continue leaves both NAMING arms green while the
  four headline-absent arms go red, so those arms hold the exit placement
  rather than the message. The sibling `swift-test` step does **not** have this
  defect and needed no change under that ticket: measured the same way,
  `swift_suite_verdict` is itself among the missing functions, so no headline
  prints at all and the step exits 127 with three `command not found` lines —
  loud, undiagnosed, but never wrong. Weaker, not broken; closed by the bullet
  below (#1702).
- The swift-test harness source: `tools/lib/swift-test-step_test.sh` is the
  same treatment for the OTHER `shell: bash` step of `macos-swift.yml`, "Test
  (bounded, streamed under a pty)" (#1702) — the same unread
  `. tools/lib/swift-suite.sh`, refused with the same two checks, for the same
  reason (`. an-empty-file` exits 0, so a source that RETURNS 0 having defined
  nothing reads exactly like one that worked). Four things differ from the
  sibling and each is the reason this was a separate ticket rather than a
  copy.
  **The names are not the sibling's.** That step consults its predicates
  individually (`swift_suite_completed`, `swift_suite_ran_tests`); this one
  consults only `swift_suite_verdict`, which is precisely the name whose
  absence causes the whole defect and is on neither of the sibling's lists. A
  list copied across is green against a library missing exactly the verdict —
  measured, and the reason the lock drives the required set BOTH ways, one
  library per name with the REAL library minus one function.
  **The status is a decision, stated in the step.** `swift_suite_verdict` is
  the step's last command and returns 0 or 1 and nothing else, so 1 is what
  this step already means by "failed"; 127 was the shell reporting the last
  "command not found", not the workflow reporting anything. Replacing both
  `exit 1`s with `exit 127` reddens only the status arms and leaves every
  wording arm green, which is #1644's measurement run backwards.
  **What the pre-fix step did is committed and re-measured**, not quoted: the
  old two-line spelling runs on every pass with the library absent and must
  still exit 127 having printed no `::error::` at all. That is the vacuity
  guard for the whole fix.
  **And one arm is honestly non-discriminating**, said in the file rather than
  glossed: with `swift_suite_run` gone the production verdict still runs, finds
  no log and fails at 1 — the same 1 a correct refusal produces — so only the
  wording tells them apart. Dropping the source check is the sharper case: the
  `command -v` refusal then fires and reports an ABSENT file as "read but
  defines no swift_suite_run", so the step exits 1 with a wrong diagnosis and
  every status arm stays green.
- Which bash a workflow step gets: **there are two invocations and this repo
  conflated them** for the whole of the two bullets above (#1650). A step
  DECLARING `shell: bash` runs as `bash --noprofile --norc -e -o pipefail {0}`;
  a step declaring no `shell:` and no `defaults:` runs as **`bash -e {0}`** —
  errexit only, no `--noprofile`, no `--norc` and **no pipefail**. That is
  measured off a runner rather than read off the docs: run 31960152598's own
  group header for `replaydata-deletion-guard.yml`'s step reads
  `shell: /usr/bin/bash -e {0}`. Of this repo's workflows only
  `macos-swift.yml` declares `shell: bash` (on two steps; its job-level
  `defaults:` sets `working-directory` and no shell), so every other step is on
  the `bash -e` side.
  **The direction of the error is what made it worth a library rather than a
  comment fix.** Four harnesses extracted a step body and ran it under the
  pipefail spelling, each saying in its own header that running it under
  anything else "would grade a different program" — which was true, and was
  what they were doing. A body whose correctness depends on pipefail
  (`x=$(thing | grep -v skip)`) is graded SAFE by a harness that supplies it and
  swallows the failure in production: a false green, the same "absence of a
  finding and inability to look produce the same output" shape as the rest of
  this section. (Under `shell: bash` the error reverses and is loud.)
  So the invocation is **derived, not typed**: `tools/lib/workflow-step.sh`
  answers `workflow_step_shell <workflow> <step>` and `workflow_step_body`
  off the same one-pass scan, so a harness cannot grade one step's body under
  another step's shell, and a step that later gains `shell: bash` — or whose
  job or workflow gains a `defaults: { run: { shell: … } }` — moves its harness
  with it. It REFUSES (status 2, naming what it could not do) for an unreadable
  file, an absent step, a DUPLICATE step name, an unmodelled `shell:` value and
  a step with no `run: |` block, and never falls back to a default: a harness
  handed a plausible `bash -e` for a step that no longer exists would grade an
  empty body, which exits 0 and reads as a clean run. Its tests are
  `tools/lib/workflow-step_test.sh` over the committed corpus
  `tools/lib/testdata/workflow-step/` (one fixture per declaration shape, plus
  the refusals), and three of its obligations are the ones to keep: the two
  invocations are shown to grade the SAME body differently (without that,
  deriving is ceremony and a derivation stuck on one answer looks correct); a
  copy of a real workflow is mutated BOTH ways, since a derivation hard-wired
  to either answer passes one direction; and the five real harnessed steps are
  resolved through the same code, which is what stops
  `swift-suite_test.sh`'s hand-written `shell: bash` spelling — correct, and
  left alone — from silently stopping to match.
  Verified while fixing it, per "dismissals carry evidence": **no live pipefail
  dependency existed** anywhere in `.github/workflows/`. All 16 pipeline-
  carrying lines were read — ars.yml's two are `$(… | head -1 || echo "")` and
  its `sed "s|…|…|"` was a delimiter not a pipe (that `sed` went with the
  README rewrite in #1654, which added no pipeline: its `jq` calls read and
  write files rather than piping, and its `curl` status is captured with
  `|| curl_status=$?`); the deletion guard sets its own
  `set -euo pipefail`; macos-swift.yml is on the `shell: bash` side already;
  test.yml's is inside an `echo` message; and coverage.yml's `pct=$(…)` is
  followed immediately by an explicit emptiness guard that does the work pipefail
  would, as was the one in the badge workflow #2364 removed.

- Web (only when touching a `web/` tree): `npm test` in that tree. There are
  five independent suites, each with its own `node_modules`:
  - `platforms/web/` — the dashboard. Its `siteConsent.test.js` tests `site/`
    instead, which has no test tree of its own. On page load the only request
    outside irrlicht.io is to our collector at
    `https://app.aidevelopercards.com/stats/hit`. The count uses no browser
    storage. Do Not Track, Global Privacy Control, the button in the privacy
    notice or a "declined" from the former banner stops both hits. The
    YouTube player loads only after a click. The preflight gate for this tree
    also runs when anything under `site/` changes.
  - `tools/onboarding-factory/internal/viewer/web/` — the onboarding viewer.
  - `platforms/claude-code/` — the Claude Code panel's `lib/` modules. Its
    `lib/quota.parity.test.js` imports the dashboard's `quotaChips.js`, so the
    preflight gate for this tree also runs when a top-level `platforms/web/*.js`
    module changes. The mod's own `tests/*.test.tsx` run under
    `claude plugin test platforms/claude-code`, which needs the `claude` CLI and
    is not in CI.
  - `platforms/herdr/` — the Herdr.app mod's `lib/` modules
    (`mods/irrlicht/`). Its `test/address.parity.test.js` imports the Claude
    Code panel's `lib/address.js` and `lib/format.js`, and its
    `test/palette.parity.test.js` reads
    `tools/irrlicht-design-system/colors_and_type.css` and
    `core/domain/session/session.go`, so the preflight gate for this tree also
    runs when any of those four changes. The mod's `main.js` imports Herdr's
    runtime: `herdr-app check`, which needs Herdr.app and is not in CI, loads
    it, and `test/main.render.test.js` draws it under vitest against
    recording stand-ins for Herdr's modules (`test/stubs/`).
  - `platforms/vscode/` — the VS Code extension. `npm test` type-checks
    (`tsc --noEmit`), validates the manifest (`vsce ls --no-dependencies`) and
    runs the unit tests; `npm run test:e2e` downloads VS Code and is not in CI.

  `npm test` runs `vitest run` (single CI-shaped pass, no watch).

  `node_modules/` is gitignored, so a fresh clone — or any new
  `git worktree add` — starts without dependencies. No manual install step is
  needed in four of the five trees: their `pretest` script runs
  `npm ci --ignore-scripts` when they're missing, so `npm test` self-heals on
  its first run (slow once, instant afterwards). `platforms/vscode/` has no
  `pretest`, so a manual `npm test` there needs `npm ci` first; preflight's web
  gate and web-test.yml run `npm ci --ignore-scripts` before `npm test` in
  every tree, so neither depends on it. To get it out of the way up front, run
  `npm ci` in the tree yourself. **Never `npm install`** — it re-resolves the dependency graph
  and rewrites `package-lock.json`; on an npm older than the one that wrote the
  lockfile it silently strips the `libc` fields from the
  `@rolldown/binding-linux-*` entries, and that churn then rides along in an
  unrelated PR. `npm ci` installs *from* the lockfile and never writes it.

  Because the trees resolve independently, they can drift onto different
  versions of the same transitive package — which is how one ended up carrying
  a vulnerable `postcss` while the other was patched (#1225, when there were
  two trees). All five are kept current by weekly dependabot updates configured
  in `.github/dependabot.yml` (one `npm` entry listing every tree), which
  covers the Go modules and GitHub Actions on the same schedule; a bump
  landing in only one tree is a signal something is wrong with that config, not
  normal.

### Local CI parity — catch failures before pushing

`tools/preflight.sh` runs every PR-gating check (test.yml + web-test.yml +
ars-gate.yml + macos-swift.yml + linux.yml's replay-fixtures step natively, plus the full Linux
build+test gate via Docker under `--linux`) locally and prints a pass/fail
summary instead of stopping at the first failure — so before opening a PR, run
it once instead of round-tripping through GitHub Actions per fix. Gates run
**cheapest first**, in two phases, not in "CI's order": there is no single CI
order to mirror, since those are separate workflows GitHub runs concurrently,
and the order is load-bearing under `--budget` (below) because it decides which
gates survive a squeeze. `skill-file lint`, `POSIX sh lint` and `bash lint` are the
only coverage their file families have and cost a second or two each, so they
run before four minutes of `go test` — which is the argument test.yml already
makes in-file for running the skill lint before `setup-go`.

```
tools/preflight.sh                # everything except the Linux Docker gate
tools/preflight.sh --linux        # + full Linux parity (slow: needs Docker)
tools/preflight.sh --only go      # just the test.yml-equivalent gates
tools/preflight.sh --only arch    # just the ARS architecture gate
tools/preflight.sh --only skills  # just the .claude/skills/**/*.md linter
tools/preflight.sh --only bash    # just the shellcheck lint over bash scripts
tools/preflight.sh --only swift   # just the macOS Swift build + test suite (no XCTest: test half SKIPs)
tools/preflight.sh --budget 540   # bound the whole run; see "The budget" below
```

**For an automated caller (an agent), `--only` chunking is the recipe, not a
debugging convenience — the unscoped run does not reliably fit a foreground
`Bash` call's 600s budget** (it reliably exceeds it on this machine; the long
pole is the `go` group's core suite + replay fixtures). Run each group as its
own **foreground** invocation instead of the single unscoped command:
`tools/preflight.sh --only go|web|arch|tools|skills|site|posix|bash|security|swift` (see
`tools/preflight.sh --help` for the current group list; `linux` stays opt-in
and needs Docker). Every gate still runs — chunking only changes how many
invocations it takes. **Do not background the unscoped run to make it fit**:
a subagent is not woken by its own background job, so the run stalls silently
with the work committed but never pushed
(`.claude/skills/ir:exec/SKILL.md` has the same recipe). The same shape recurs
for any subagent driving an interactive
process, not just preflight — one Bash call per step, every wait a bounded
polling loop, `timeout N` on anything that can hang, and findings
checkpointed to a file before they're used, so a stall costs a turn instead
of the work (#1726) — `ir:exec`'s §4 "Prove and verify" carries the same
bounded-wait rules (a log marker per wait, `timeout <N>` on the command). Chunking is still the recipe for a *manual* unscoped run;
`--budget` is what covers the `--changed` run the hook performs, and the two
compose — `--only <group> --budget <n>` bounds one group.

Also read a push's exit status directly, never through a pipe: `git push … |
tail` reports `tail`'s status, so a push the hook refused looks like a success
to the caller. Assert afterwards that `git status -sb` shows a tracking branch —
this is a plausible cause of the "committed but never pushed" incident (#1570);
`ir:exec`'s §6 now requires confirming the push landed before opening the PR.

**Not `PIPESTATUS`**, which is what this paragraph advised until #1559's agent
tried it: this repo's shell is zsh, where the array is spelled `$pipestatus` and
indexed from **1**, so the bash spelling `${PIPESTATUS[0]}` expands to the empty
string and the check reports nothing at all. Advice for reading a status that
silently yields no status is this section's own subject arriving in its own
prose, which is why the fix is to name the portable check rather than to correct
the spelling — `git status -sb` works in either shell and asserts the thing
actually wanted (the branch is tracking), where a pipe status only asserts that
one command in a pipeline exited zero.

`tools/install-git-hooks.sh` (run once per clone; worktrees share the parent
repo's hooks automatically) wires `tools/preflight.sh`'s fast gates as a
pre-push hook, so a push that would fail CI is rejected locally instead. What
it installs into the shared `.git/hooks/<name>` is neither the hook script nor
a symlink to it, but a copy of `tools/git-hooks/shim`, which resolves the
**pushing** working tree at run time and execs *that* tree's
`tools/git-hooks/<name>` (#1591). Before that, the installed hook was a symlink
into the MAIN checkout, so every worktree's push ran the main checkout's
script — meaning a hook change in a worktree did not govern that worktree's own
push, and anything under `tools/git-hooks/` was untestable from the branch that
changed it. PR #1590 rewrote the hook to bound its own runtime and its own push
ran the old unbounded one, hitting the exact defect it was fixing. Three
consequences worth knowing:

- **The shim is now the one link a `git pull` cannot update.** Changing
  `tools/git-hooks/shim` means re-running the installer; changing
  `tools/git-hooks/pre-push` does not. That is the right way round — the shim
  resolves a path and execs, and has no reason to change. The installer
  overwrites whatever it finds (an older symlink install, a hand-edited copy,
  a stale shim), so re-running it is always safe and a second run in a row
  installs nothing.
- **A revision that genuinely carries no hook passes, loudly**, on stderr —
  a bisect, or a branch predating the file, has no gate there to skip, and
  refusing would only make `git bisect` hostile.
- **A hook missing from the tree while `HEAD` still carries it refuses**, as
  does one present but not executable. That is a broken working tree, not a
  revision without the hook, and a gate skipped because a file was invisible is
  this repo's most-repeated failure shape.

`tools/lib/git-hooks_test.sh` covers both halves in throwaway repos (bare
origin + main checkout + linked worktree, pushing over a filesystem path), and
carries the mutation beside the assertion: one case installs the pre-#1591
symlink and pins the OPPOSITE outcome from the identical rig, so an assertion
that the worktree's refusing hook ran cannot be satisfied by a rig where
nothing ran at all.

The hook runs `tools/preflight.sh --changed --budget 540`, which scopes every gate
to the packages and web trees the push's diff actually touches (vs
`origin/main`), so a typical push finishes in seconds rather than re-running
the whole suite. A large or cross-cutting diff (or a `go.mod`/`go.sum` change,
which falls back to the full core suite) can still take a few minutes. Skip
once with `git push --no-verify`; run `tools/preflight.sh` manually (no
`--changed`) for the unscoped full gate.

**The budget is the part not to remove** (#1570). Scoping alone did not make
the hook fit: on a one-file diff under `core/adapters/inbound/agents/` the run
measured **621s** — go 250s, arch 16s, security 355s — against an automated
caller's 600s command budget, so the *caller* killed the tool call. That is the
worst available failure: no summary, no gate name, no exit code, the commit
already made and the push not sent, and the documented recovery (`--no-verify`)
then skips the sub-second gates nobody ran. Six of thirteen PRs in one day went
out that way. `--budget <seconds>` makes the run bound itself: each gate is
given whatever is left, a gate that outlives it is **killed and reported
`TIMEOUT` by name**, every gate behind it is reported **`NOT RUN`**, and both
exit non-zero. Neither is a `SKIP` — `SKIP` means "this diff cannot break it",
which is a finished answer; these two are the absence of one, and the closing
block lists them again after the summary. `PREPUSH_BUDGET` overrides the hook's
540s (`0` = unbounded, exactly the old behaviour); an unflagged
`tools/preflight.sh` is unbounded and unchanged. The bounded runner is
`tools/lib/gate-budget.sh` — pure bash 3.2, because `timeout(1)` is not on a
stock macOS and a gate that stops being bounded on the machines missing an
optional dependency is the same defect wearing a different hat. Its unit tests
plus the end-to-end mutation (a copy of `preflight.sh` with one gate replaced
by a `sleep`) are `tools/lib/gate-budget_test.sh`, in the `tools` gate.

Two things the budget makes visible that were previously invisible, both
measured while #1570 was being fixed:
- **`gosec` was running twice per module.** `-severity`/`-confidence` filter
  the *report*, not the analysis, so `security-scan.sh`'s informational pass
  and its gate pass were the same 172s scan of the same 263 files, twice. One
  `-fmt=json` run now answers both (`tools/lib/gosec-report.sh`), which took
  the security gate from **355s to 186s** with identical coverage and verdict.
  Nothing was narrowed — deduplicating a scan is not scanning less, which is
  why gosec was *not* scoped to changed packages instead. A report that will
  not parse, or whose own `.Stats.files` is 0, is refused rather than read as
  clean: a scan that read nothing produces "no High/High findings" too.
- **The `swift` gate can consume the whole budget on its own.** Its trigger
  includes `tools/preflight.sh` itself, and `SWIFT_SUITE_TIMEOUT` defaulted to
  600s when this was measured (240s since #1614 — `tools/lib/swift-suite.sh`;
  see `docs/swift-testing.md`) — equal to an automated caller's entire command budget, so the gate's
  own careful HUNG diagnosis could never print before the caller killed
  everything. Measured on this machine at `origin/main`, the suite reaches
  `SessionRowSnapshotTests.testRelayCloudOnline` and stops there (twice, at the
  identical point; that test passes in 0.157s in isolation) — #1523/#1530
  territory. Under `--budget` the outer bound fires first and names the gate,
  and the tree kill reaches through `script -q`'s separate session, leaving no
  orphaned `xctest` (measured at `--budget 45`).

The security gate is scoped twice over: its trigger regex decides whether the
scan runs at all, and `tools/security-scan.sh --changed` then picks which Go
modules and web trees to scan, matching each scanner against the files it
actually reads. Without that second layer a pure-Go push paid for an `npm
audit` of both web trees and was rejected by a pre-existing advisory it could
not have caused (#1213) — forcing `--no-verify`, which disables every other
gate too. Both layers read the same changed set, from
`tools/lib/changed-files.sh`; its unit tests run in the `tools` gate. That set
counts **untracked, non-ignored** files as well as committed, staged and
unstaged ones (#1591). It did not until then: `git diff` cannot see a file
that was never added and `--cached` only catches it once staged, so a
newly written script selected no gates at all while the function's own doc
said uncommitted work counted. Invisible to the pre-push hook — a file has to
be committed to be pushed — and wrong for every manual `--changed` run.

Two of the failure modes it won't catch: environment-specific timing flakes
that only manifest on loaded Linux CI runners (not this machine), and true
Linux-only bugs unless you pass `--linux`.

### The pass ledger — a gate whose exact inputs already passed (#2238)

A gate whose exact inputs already passed is not run again. It reports
`CACHED <hash> (passed <timestamp>)`, the fourth status beside SKIP, NOT RUN
and TIMEOUT, and **counts as a pass**: it does not fail the run, uses no budget
time, and the summary ends with a tally of the gates it did not run.
`tools/preflight.sh --no-cache` runs every gate anyway, and still records the
passes. `PREFLIGHT_LEDGER=off` switches the ledger off: nothing is read and
nothing is written. `PREFLIGHT_LEDGER=<path>` moves it.

The ledger is `.build/preflight-ledger.tsv`. It is local to the worktree and
never committed; deleting it resets it. The code is `tools/lib/gate-ledger.sh`
and its two awk programs (`gate-ledger-scan.awk`, `gate-ledger-tokens.awk`).
`tools/lib/gate-inputs.sh` declares what each gate reads.

**When a gate reports CACHED.** All of the following must hold:

- it has a row in `gate-inputs.sh`, or its command is exactly
  `bash tools/lib/<file>_test.sh` (`static-site lint tests`), which is
  keyed as that tools/lib file is (below);
- the ledger loaded and is on (not `off`, not unreadable, not malformed);
- `--no-cache` was not given;
- a record matches all five key fields exactly.

**An attest pass answers too.** When no record matches, a run without
`--attest` looks for the gate's attest record: id `attest:<gate>`, the whole
tree as input, the same toolchain. Its line then reads
`CACHED <hash> (attested <timestamp>)`. An attest run runs the gate's own
command, strict and unscoped, on that exact tree, so it covers whatever a
plain or `--changed` run would have run. `tools/push-attested.sh` starts the
pre-push hook straight after the attest run, on the same commit. Before this
rule every slow gate the diff touched ran twice for one push. PR #2347's run on
the Factory host reported (2026-12-28) 681 s for
`tools/preflight.sh --attest --only go`, then 608 s for
`tools/preflight.sh --changed --only go` on the same commit. How the rule holds
for each kind of gate:

- **The two core gates** test or vet a list of packages under `--changed`. Each
  is a package of `./core/...`, which the attest run covers. Go leaves
  `testdata` directories out of `...`, and `core/` holds no `.go` file in one
  today (`git ls-files 'core/*.go' | grep -c /testdata/` prints 0). Nothing
  enforces that, and the `full` record's rule below rests on it too.
- **The ARS gate** also compares against `origin/main`, so its attest record
  carries that SHA as well, and a moved `origin/main` runs it again.
- **A gate that is one tools/lib file** (`static-site lint tests`) is looked up
  under its gate name, with the file's toolchain.
- **Left out: every gate the table below says always runs.** They have no key,
  so an attest pass does not answer them: `gofmt` and `skill-file lint` take
  under a second, `security scan` and `linux parity` depend on the network, and
  the two `tools/lib` gates are cached file by file.

It works in this direction only. An attest run never reads a record another run
wrote ("What #2264 changed in attest mode", below), and neither run writes a
plain record for such an answer.

The lookup happens before the budget check, so a cached gate is never NOT RUN.
A scope SKIP is decided before the lookup and stays a SKIP. A gate that has no
row and is not one tools/lib file always runs, and
`tools/lib/gate-ledger_test.sh` fails until it gets a row or a reason to
always run.

**The key**, one tab-separated line per PASS:

| field | what it is |
|---|---|
| id | the gate's name as the summary table prints it, or a tools/lib file's repo-relative path. An attest run writes `attest:` before either, with the whole tree as the input |
| scope | `full`, or `changed:<digest>` for the two core gates that narrow themselves under `--changed` (`go vet (core)` and `core module tests`). The digest is over the sorted directories of the changed core `.go` files, the list `changed_core_packages` scopes to. A changed `core/go.mod` or `go.sum` makes the run unscoped, so the scope is `full`. A `full` record also answers a `--changed` lookup, because the unscoped run covered more. A `changed:` record never answers an unscoped one. |
| strict | `strict` for any tools/lib file and for a gate `gate-inputs.sh` marks strict (`GATE_INPUT_STRICT`; today the recording-rig smoke test, whose `smoke-test.sh` runs shell test files through `shell_lib_suite_run`), `any` for every other gate |
| input | a digest of the declared paths' `git ls-tree` entries in a snapshot of the work tree. The snapshot includes tracked files with their uncommitted content and untracked files that are not ignored; deleted files are absent. The ARS gate's input also covers the local `origin/main` SHA. |
| toolchain | a digest of the version output of the tools the gate uses: `go version`; `node --version` and `npm --version`; `swift --version`, `xcode-select -p` and `xcodebuild -version`; `jq --version`; for `shell`, the versions of bash, jq, python3, shellcheck and git; for `posix`, the path of `dash` and the versions of shellcheck and checkbashisms; for `ars`, the path, content hash and `--version` of the `ars` binary `ars-gate.sh` would run (on PATH, else in GOBIN), or `absent`; for `tmux`, `tmux -V`. A tool that is not installed digests as `absent`, so installing it changes the key |

The key does **not** cover:

- HEAD or history;
- any environment variable other than `CI` and `MUTATION_FIXTURES_STRICT`;
- ignored files, such as `node_modules/`, which `npm ci` rebuilds from the
  keyed `package-lock.json`;
- anything outside the repository, such as `$HOME` or the Go build cache;
- anything fetched from the network.

The gates whose verdict depends on the network always run for that reason.

**What is recorded.** Only a PASS (exit 0, not timed out) is recorded. A FAIL,
a TIMEOUT, a NOT RUN, a scope SKIP, a self-skip (exit 77) and a refusal never
are. The input is hashed again after the gate passes. If it differs from the
hash taken before the run, nothing is recorded and the run says so. That
happens when the gate rewrote what it reads, when an edit landed while it ran,
or when `ars-gate.sh` fetched a newer `origin/main`.

A tools/lib file, and a gate marked strict, is recorded only from a strict
run, meaning `CI` or `MUTATION_FIXTURES_STRICT` is set. A lax mutation suite
on a dirty tree exits 0 without running, and that exit must not become a
record; a lax pass of a strict gate prints why it was not recorded. A lax run
may still use a strict record. To fill the ledger, on a committed tree, run
`MUTATION_FIXTURES_STRICT=1 tools/preflight.sh --only tools` for the ordinary
files; a mutation suite started by `--chunk` is always strict.

**Loud, never a hit.** Each of these is reported with one line naming the
cause, and the gate runs:

- a ledger that cannot be read;
- a ledger with any malformed line (the whole file is distrusted, not just
  that line);
- a declared path with no entry in the tree;
- a snapshot that fails;
- a ledger library that fails to load (then every gate runs).

A record is never written over an unreadable or malformed ledger. It is
written to a temporary file and renamed into place, so a reader never sees a
half-written ledger. Two runs in one worktree can still lose one of their
records to the other: the last rename wins. That loses a record but never
invents one.

**Per-file caching inside the two `tools/lib` gates.** `tools/lib shell-lib
tests` and `tools/lib mutation suites` themselves are never cached. A record for the
whole gate would hide the files that skip themselves. `tools/lib/shell-lib-suite.sh` caches file by file instead,
but only when the caller sets `SHELL_LIB_SUITE_CACHE`. Preflight sets it;
test.yml, smoke-test.sh and `tools/mutation-suites.sh` do not, so neither CI nor
the weekly run answers a file from a ledger.

- A cached file prints `== <file> == CACHED <hash> (passed <timestamp>)`.
- An attest run records a file's pass under its plain key as well as its attest
  one, so a file attested once is not run again by the pre-push hook.
- The census gains a `cached N` column, and the census must still add up.
- The gate's row reads PASS even when every file was cached.

A file is keyed by `gate_ledger_suite_key`, with toolchain
`shell go node swift`:

- **A `*-mutations_test.sh` suite** uses the input set that
  `gate_ledger_suite_inputs` derives. That set is the suite, the mutation
  harness (`tools/mutate.sh`, `mutation-assert.sh`, `swift-mutation-assert.sh`,
  `shell-lib-suite.sh`), and every repo path literal the suite names. The
  derivation follows the shell and workflow files those literals name, up to
  40 scripts. For Go patterns it takes `go list -test -deps` (in-repo
  directories and their modules), every workspace module's `go.mod`/`go.sum`
  with `go.work`, and the Go-test reads below (`GATE_LEDGER_GO_TEST_READS`).
  For a web or Swift package it takes the whole package root, plus the files
  its tests read from outside it (`_gate_ledger_package_reads`).
- **This derivation is a heuristic over shell and workflow literals.** A read
  that a Go, JS or Swift test assembles from path pieces is dropped, not
  widened, unless one of those hand-kept lists names it. CI never reads a
  ledger, and the weekly run executes every suite, so a miss can leave a stale
  CACHED on a developer's machine until the next weekly run.
- **A suite whose scan reaches a whole-repository command** (`git ls-files`,
  `git grep`, `find "$ROOT"`), that exceeds 40 scripts, or that tests a Go
  package whose own tests walk the whole repository
  (`GATE_LEDGER_GO_WHOLE_TREE_TESTS`: `tools/onboarding-factory/internal/matrix`),
  has no bounded set.
  `gate_ledger_suite_inputs` exits 3 for it, and so does any file that is not a
  mutation suite.
- **Every file with no bounded set** is keyed on the whole tree. Any change
  re-runs it, and an unchanged tree still caches it.

Exit 0 prints the set; exit 3 means the suite has no bounded set. The set keys
a suite's record and nothing else: which suites a diff selects is declared, not
derived (see "Mutation suites" below).

On this repository at the #2238 head, 77 of the 89 mutation suites derive a
bounded set and 12 do not:

- six reach `tools/lib/changed-files.sh` (`git ls-files`) through
  `tools/preflight.sh`;
- the four `gate-ledger-*-mutations_test.sh` files reach their own lock test,
  which lists every tracked file;
- one reaches `tools/state-vocabulary-lint.sh`;
- `drive-daemon-mutations_test.sh` exceeds the 40-script limit.

At #2237's head, rebased on #2263, it is 77 of 91 and 14. #2237's own
`mutation-scope-mutations_test.sh` and #2263's
`local-preflight-mutations_test.sh` reach `changed-files.sh` through
`tools/preflight.sh`, like the six above. The same command took 42 s on the
Factory host on 2026-12-22.

With #2264, #2234 and #2231 merged it is 77 of 95 and 18: their four suites
(`agent-preflight`, `nightly`, `local-preflight-verify`,
`macos-skip-decision`) are all unbounded. The first three reach
`changed-files.sh`, and the last reaches `tools/skill-lint.sh`.

The command for these counts, in bash (it prints the count for exit 0 and for
exit 3, and ran in 25 s on the Factory host on 2026-12-21):

```bash
. tools/lib/gate-ledger.sh; GATE_LEDGER_ROOT=$PWD
for f in tools/lib/*-mutations_test.sh; do
  gate_ledger_suite_inputs "$f" >/dev/null 2>&1; echo "$?"
done | sort | uniq -c
```

**The input sets**, from `tools/lib/gate-inputs.sh`. Every declared set also
includes the runner: `tools/preflight.sh`, `gate-inputs.sh`, `gate-ledger.sh`
and its two awk programs, `gate-budget.sh` and `changed-files.sh`. The
Go-workspace files are `go.work`, `go.work.sum` and the `go.mod`/`go.sum` of
every module `go.work` uses, read with Go's own parser (`go work edit -json`,
in `gate_ledger_workspace_modfiles`): in workspace mode a version bump in any
module's `go.mod` changes what every other module builds against. That
function exits 2 rather than print a shorter list: when no repository root can
be found (an empty `GATE_LEDGER_ROOT` resolves from git, as
`gate_ledger_suite_inputs` does), when `go.work` cannot be read or names no
module, when a `use` entry has no non-empty disk path, and when a `use` path
is absolute or leaves the repository. A Go row then widens to `.`, and a suite
derivation to the whole tree.

| gate | declared paths | toolchain |
|---|---|---|
| skill-file lint, gofmt | always run: under a second each, so a key would save nothing | — |
| POSIX sh lint | `.` (its corpus is every `#!/bin/sh` script, found by walking the tree) | posix |
| bash lint | `.` (its corpus is every bash script, found by walking the tree) | shell |
| static-site lint | `site`, `tools/site-lint.sh`, `tools/lib/site-lint_test.sh` (its trigger names it) | shell |
| tools/lib shell-lib tests | always run; cached per file (above) | — |
| security scan | always run: a live vulnerability database | — |
| linux parity | always run: a Docker image built from the network | — |
| state-vocabulary lint | `.` (its corpus is every tracked file) | shell |
| third-party notices | `core`, Go-workspace files, `platforms/macos/Package.swift` and `Package.resolved`, `platforms/vscode/src` and its `package-lock.json`, `THIRD_PARTY_NOTICES.md`, `tools/third-party-notices.sh` | go, shell |
| ARS architecture gate | `core`, `tools/ars-gate.sh`, Go-workspace files, plus the local `origin/main` SHA | go, jq, ars |
| go vet (core) | `core`, Go-workspace files | go |
| core module tests | `core`, Go-workspace files, and `GATE_LEDGER_GO_TEST_READS`: `replaydata`, `platforms/web`, `platforms/herdr`, `tools/build-release.sh`, `tools/replay-fixtures.sh` | go, node (`ui_release_tree_test.go` runs it) |
| go vet (onboarding-factory) | `tools/onboarding-factory`, `core`, Go-workspace files | go |
| onboarding-factory tests | `.`: `internal/matrix/vocabulary_test.go` walks every source and doc file in the repository | go, shell, tmux (`internal/probe/reap_test.go` skips itself without it) |
| elfdans-drive / seed-autonomy-spans / autonomy-backfill | that tool's directory, `core`, Go-workspace files | go |
| Claude Desktop helper tests | `tools/onboarding-factory/desktop-helper` | swift, shell |
| replaydata validate | `replaydata`, `tools/onboarding-factory`, `core`, Go-workspace files | go |
| recording-rig smoke test | `core`, `replaydata`, `tools`, `platforms`, Go-workspace files, `version.json`; strict (it runs shell test files) | go, shell |
| replay fixtures | `replaydata`, `tools/onboarding-factory`, `tools/replay-fixtures.sh`, `core`, Go-workspace files | go, shell |
| web: \<tree\> | the tree, `package-lock.json` included, plus the files its tests read from outside it (`_gate_ledger_package_reads`, hand-listed; below) | node |
| macOS Swift build, build + test | `platforms/macos`, `core/domain/session/metrics.go`, `core/cmd/irrlichd/testdata/push/session_updated.golden.json`, `.github/workflows/macos-swift.yml`, `tools/lib/swift-suite.sh`, `swift-suite_test.sh` | swift |

**The probe behind the rows.** The sets are hand-listed from greps of what
each gate's tests read. Nothing proves they cover every read, and a read
added to a test later is not caught unless one of the checks below sees it.
A row too narrow is the dangerous direction: it reports CACHED over a change
the gate would have caught. CI never reads a ledger, so a miss costs a local
shortcut, not a merge gate.

The always-run rows were timed on the Factory host on 2026-12-21 with
`$SECONDS` around each command: `--only skills` 0 s, `gofmt -l core/ tools/`
0 s, `--only posix` 2 s, `--only bash` 22 s, `--only site` 6 s. The last
three are keyed for that reason.

The Go rows are wider than their own trees because Go tests read outside them:

- `replaydata/`: several `_test.go` files, and the `cmd/replay` walks;
- `platforms/web/`: `core/cmd/irrlichd/ui_release_tree_test.go` and that
  package's `main_test`, and the onboarding-factory viewer's `playback_test`;
- `platforms/herdr/irrlicht-usage`: `core/cmd/irrlicht-ls/herdrplugin_test.go`;
- `tools/build-release.sh`: `ui_release_tree_test.go`;
- `tools/replay-fixtures.sh`: `tools/onboarding-factory/cmd/replay/issue1517_pairing_test.go`;
- the whole repository: `tools/onboarding-factory/internal/matrix/vocabulary_test.go`,
  which is why that gate's row is `.`.

The directory walks were found with the first command below. Apart from
`vocabulary_test.go`, each walks its own package, `replaydata/`, `core/` (from
`autonomy-backfill`, whose row has `core`) or a temp or fixture root its
caller passes in. The web and Swift reads were found by grepping each tree's
tests for `..` and repo-root joins. No Go, JS or Swift code branches on `CI`:
the second command finds nothing. Shell code does. The recording-rig smoke
test runs shell test files through `shell_lib_suite_run`, so it is strict.

```bash
git grep -nE 'filepath\.Walk(Dir)?\(|fs\.WalkDir\(' -- '*_test.go'
git grep -nE 'Getenv\("CI"\)|process\.env\.CI|environment\["CI"\]' -- core tools platforms
```

What `gate-ledger_test.sh` checks mechanically, each a floor rather than a
proof:

- every tracked file a gate's own `--changed` trigger regex matches is inside
  its declared set;
- every Go gate covers every workspace module's `go.mod`, compared against
  `go list -m`;
- a `go test` gate over a package in `GATE_LEDGER_GO_WHOLE_TREE_TESTS`
  declares `.`;
- a gate whose command script names `shell_lib_suite_run`, a
  `-mutations_test` file, `MUTATION_FIXTURES_STRICT` or `CI` is strict. `CI`
  counts in every spelling a script can branch on (`$CI`, `"$CI"`, `${CI}`,
  `${CI-}`, `${CI:-}`, `[[ $CI ]]`) and never as the start of a longer name
  (`$CIRCLE`, `CI_FOO`); a table test holds the regex to both lists. Only the
  gate's own script is read, not what it runs;
- for every package gate (a row built by `_gate_input_package`, which sets
  `GATE_INPUT_TREE`: the five web gates and the two Swift gates), every repo
  file its tests read from outside the tree is inside that gate's set. The
  reads come from `literal_reads`, in three shapes:
  - a path literal in a test source (comments skipped, `join('a', 'b')` read
    as `a/b`), resolved against the root and the test's own directory;
  - a literal joined onto a directory the same source names: a bare file name
    passed to a helper that joins a repo directory (`goSrc('session_error.go')`
    over `join(…, '..', '..', 'core', 'domain', 'session', ...parts)`), a path
    joined onto a directory constant, a name joined onto the root
    (`join(REPO_ROOT, '.dockerignore')`), or a name joined onto the directory a
    Swift `#filePath` chain of `.deletingLastPathComponent()` reaches;
  - what `npm test` reaches through shell: the paths in its script (with
    `pretest`, `posttest` and every `npm run X` it names), and in every shell
    file those name, `source`d ones included.

  The check found two reads the sets had missed, `core/domain/session/session_error.go`
  (`web: platforms/web`) and `tools/lib/checker-assert.sh` (`web: platforms/vscode`),
  and now sees every hand-listed read. It cannot tell two entries from a read,
  so they are declared too: `.env.example`, a fixture string in
  `release-files.test.js`, and `tools/mutate.sh`, which `frame-src-mutation.sh`
  names after the `return` its sourced half stops at. It does not see a name
  or directory held in a variable that no literal in the same source names (a
  parameter, a computed string, a helper defined in one file and called with a
  bare name from another), a directory listed or walked from outside the
  tree, a test source outside `*.test|spec.(js|mjs|cjs|ts)`, `test/*` and
  `Tests/*.swift`, or a shell file reached other than by a literal path.

The two counting checks have floors set to the figures they print, so an
extraction that loses reads fails rather than passes:
`bash tools/lib/gate-ledger_test.sh | grep -E 'compared the trigger|distinct reads'`
printed 28 triggers, and 27 distinct (tree, file) reads over 6 package trees,
at #2238. The two Swift gates share `platforms/macos`, so it is counted once.

Its mutation fixtures, 28 rows over four files
(`gate-ledger-{record,keys,sets,reads}-mutations_test.sh`, at most eight rows
each, so each fits one 600 s foreground call on the Factory host),
break one of these rules or one recording rule each, and the lock test goes
red each time.
The two core gates and their key share one predicate, `core_run_scoped`, so a
scoped run cannot be recorded as a full one.

**ARS and `origin/main`.** The ARS key reads the local `origin/main` ref, so
it is only as fresh as your last fetch. `ars-gate.sh` fetches itself. If that
fetch moves the ref, the post-run hash differs and the pass is not recorded;
the next run is then keyed on the new SHA.

### The local-preflight attestation (#2239)

`tools/preflight.sh --attest --post` posts a GitHub commit status,
`local-preflight`, on the pushed HEAD once every gate this host covers has
passed. It is part of #2236. CI reads it since #2264: see "CI skips a covered
macOS job (#2264)" below.

**Trust model** (the maintainer's decision, epic #2236). Any process that can
run `gh` as an attesting login can post the status without running anything.
It guards against a forgetful agent, not a forging one.

**The contract.** It is defined in `tools/lib/local-preflight.sh` and in this
section, and nowhere else. The verifier (#2264) reads both from the base ref.

| item | value |
|---|---|
| context | `local-preflight` (`LOCAL_PREFLIGHT_CONTEXT`) |
| state | `success`, the only state ever posted. A failed precondition posts nothing. |
| description | `v1 host=<host-id> covered=<hash12> gates=<n>`, at most 140 characters, matching `LOCAL_PREFLIGHT_DESC_RE` (`^v1 host=[a-z0-9][a-z0-9-]* covered=[0-9a-f]{12} gates=[1-9][0-9]*$`) |
| `<host-id>` | the host the poster's `gh` login maps to in the list (below), never a flag or the hostname |
| `<hash12>` | the first 12 hex digits of the sha256 of the list file's bytes, as read by the attesting run, which is the list at the attested commit. Any byte change, comments included, changes it. |
| `<n>` | how many gates the host covers: every one of them was PASS or CACHED |
| the call | `gh api -X POST repos/{owner}/{repo}/statuses/<HEAD> -f state=success -f context=local-preflight -f description=…`, run as the host's login |

**The covered-gate list** is `tools/lib/local-preflight-covered.tsv`, a
versioned TSV (`format v1`). Its header documents the record kinds:

- `host <host-id> <gh-login>`: the one login that posts for a host. The
  Factory build host is `factory` (`not-ingo`), and the maintainer's Mac is
  `maintainer-mac` (`ingo-eichhorst`). The verifier checks a status's creator
  against the host it names.
- `gate <host-id> <ci-check> <group> <preflight-gate> covered|excluded <reason>`:
  one row per CI check per host. The CI checks are every step of `test.yml`'s `go-test` job except its three
  setup steps, plus `macos-swift.yml`'s `swift-build` and `swift-test` jobs.

**The join rule.** A row is `covered` only when the gate runs on that host,
fits one 600 s call, and a strict attest run there ran it. The local run is
authoritative (the maintainer's reading (a) on #2264): a toolchain that
differs from CI's (Go, Node, the runner image) no longer excludes a row. A
row stays excluded when the host cannot run its gate, or until the host has
been probed.

**The maintainer's Mac covers every row since 2026-12-24** (macOS 27.0.1, Xcode
26.3). Its `go-test` rows passed strict attest runs the day before. Its Swift
rows needed image references for macOS 27 first: see "One reference set per
macOS major version" in [swift-testing.md](swift-testing.md).

**The Factory host covers every row since 2026-12-22**, when the maintainer
installed Xcode 27.3 there. Until then it had no XCTest, which excluded both
Swift jobs and the Claude Desktop helper. Preflight's `macOS Swift build + test`
gate runs `swift build --build-tests`, CI's `swift-build` command, before the
suite, so one gate stands for both Swift jobs.

**The mutation suites have no row.** `go-test` does not run them (they run
weekly and before a release, #2237), so a status covers `go-test` without
speaking for them. An attested run names their gate as not covered and gives it
no row, and `--attest` refuses `--chunk`, the one flag that starts a suite.

CI skips a job only when one host covers every row of it: all three macOS jobs,
for a status either host posted.

`tools/lib/local-preflight_test.sh` locks the list's shape:

- a row for every host and every CI check, and no other;
- every row's gate is a gate `preflight.sh` runs in that group;
- every covered gate has a `gate-inputs.sh` row or is one that runs every time.

**Running it: `tools/push-attested.sh`.** One command attests, pushes and
posts. It adds no check and skips none: the pre-push hook stays on, and where
none is installed it runs `tools/preflight.sh --changed` itself. `--budget`
(default 540 s) spans the attest run and the hook. The hook answers CACHED for
every keyed gate the attest run passed, so of the slow gates it runs only those
this host does not cover. When the budget runs out, run the
command again: the ledger keeps the gates that passed on this commit. Exit
codes: 0 pushed and posted; 1 nothing pushed (a gate or the push failed); 2
nothing pushed (usage, or this host cannot attest); 3 pushed WITHOUT a status,
so CI runs the macOS jobs. `tools/lib/push-attested_test.sh` holds it to that,
and `tools/lib/push-attested-mutations_test.sh` breaks each rule in turn.

It exists because the steps below were only in `ir:exec`: on 2026-12-22 and
-23, #2297, #2296 and #2300 went out without a status, and #2291's came 13
minutes after `decide` started, so all four used GitHub's macOS runners.

A commit that is already on the remote can still be posted, but `decide` may
have answered. Re-run **all** jobs of the `Tests` and `macOS (Swift)` runs
then: re-running only the failed ones keeps `decide`'s old answer.

**The hook refuses a plain push.** Four PRs went out on 2026-12-23 without a
status (#2296, #2300, #2303, #2306), so a written rule was not enough. On a
host that covers at least one gate, `tools/git-hooks/pre-push` refuses a push
of new commits to any branch but `main` unless `PUSH_ATTESTED` names exactly
that commit. `tools/push-attested.sh` sets it once every covered gate has
passed.

- Not asked about: tags, deletions and `main`.
- Let through, with a line on stderr saying why: a host that covers no gate, a
  login no host maps to, and a `gh` that does not answer. None of them could
  post a status, and CI then runs every job.
- `PREPUSH_UNATTESTED=1 git push` skips this check and keeps the others.
- `git push --no-verify` skips the hook, and this check with it. Like the
  status itself, it stops a forgotten step, not a deliberate one.
- `push-attested.sh` pushes the checked-out branch under its own name. From a
  detached HEAD, run `git switch -c <the PR's branch>` first.

`tools/lib/pre-push-attested_test.sh` drives the real hook and script in a
sandbox, and `tools/lib/pre-push-attested-mutations_test.sh` breaks each rule.

**The same by hand**, for a branch the script cannot push:

```bash
git commit …                                  # attest refuses a dirty tree
tools/preflight.sh --attest --only <group>    # once per covered group; each pass lands in the ledger
PUSH_ATTESTED=$(git rev-parse HEAD) git push -u origin <branch>
tools/preflight.sh --attest --post            # every covered gate again, then the post
```

Post straight after the push: CI's `decide` job waits at most 300 s for the
status (below).

In the post run, a covered gate with a `gate-inputs.sh` row answers CACHED
from the chunk's pass. An always-run gate (`skill-file lint`, `gofmt`) runs
again.

`--attest` reads the host from `gh api user`. It runs only the covered gates:
a group with none is not entered, and a gate the host does not cover is named
and not run. It sets `MUTATION_FIXTURES_STRICT=1`, and it refuses `--changed`,
a dirty tree, an unmapped login, and an `--only` group the host does not
cover. It composes with `--budget`. A gate that leaves the tree dirty, a moved
HEAD, or a file that skipped itself inside a gate fails the run. A gate a file
skipped itself inside reads SKIP and is not recorded, so the next run runs it
again. `--post` validates the list, then checks these preconditions in order,
names the first one that fails, and posts nothing:

1. clean tree;
2. HEAD is the commit the gates ran on, the branch's remote is a configured
   remote (never `.`, a local upstream), and that remote has exactly that
   commit at `refs/heads/<branch>` (an exact ref, never a pattern);
3. strict (`MUTATION_FIXTURES_STRICT=1`) and unscoped, with a `gh` login the
   list maps to a host;
4. the host covers at least one gate, every covered gate is PASS or CACHED in
   this invocation, and no file skipped itself inside one. SKIP, TIMEOUT,
   NOT RUN, FAIL and a missing row each refuse.

`tools/lib/local-preflight_test.sh` holds the poster to these, and
`tools/lib/preflight-attest_test.sh` drives the real `preflight.sh` end to end
in a sandbox. `tools/lib/local-preflight-mutations_test.sh` breaks, in turn,
every list-parser rule and every poster refusal or attest-wiring check that a
precondition can trip, and drops the real list's row for one CI step. It
requires a red each time: 60 rows. The arms that answer a failing tool (git,
shasum, mktemp) have no row; its header lists them. On the Factory host its
59 rows at #2264's head took 262 s under bash 3.2 and 277 s under bash 5.3
(2026-12-21, `$SECONDS` around
`MUTATION_FIXTURES_STRICT=1 bash tools/lib/local-preflight-mutations_test.sh`).

**What #2264 changed in attest mode.** It closes the three gaps #2239
carried:

- An attest pass is recorded under its own ledger id (`attest:<gate>`) and
  keyed on the whole tree (`gate_ledger_snapshot`), never on #2238's
  hand-listed input sets. In attest mode CACHED therefore means a strict
  attest run passed on this exact tree; a commit anywhere re-runs the gate.
  A record any other run wrote never answers an attest run. An attest record
  does answer other runs on the same tree ("An attest pass answers too",
  above).
- The equivalence probe is gone: under reading (a) the local run is the
  authority. What remains is the risk the maintainer accepted with it: a
  failure only CI's toolchain or runner image would show is not caught for
  a skipped job, on the PR or on `main`.
- In attest mode the shell-lib suite answers a file only from a pass an attest
  run recorded on this exact tree (ledger id `attest:tools/lib/<file>`), never
  from another run's per-file record. So the posting run does not repeat the
  suite's 337 s, and CI's `decide` job waits only 300 s. The suite reports
  self-skips to the attestation's log, so a file that skipped itself makes its
  gate read SKIP and the post refuse.

`tools/lib/preflight-attest_test.sh` section 9 drives the first, and section
10 the third, and `tools/lib/local-preflight-verify-mutations_test.sh` breaks
each of those two. The second is a change to the list, which no test drives.
Section 11 drives the other direction, an attest pass that answers a plain or
`--changed` run, and the same suite breaks its rules in turn.

### Mutation suites — where they run (#2237)

The `tools/lib/*-mutations_test.sh` suites break this repository's checks on
purpose and require each check to go red. They test the checks, not the
product, and they were most of go-test's time. On main 83e1c2b9b (run
50857991754, job 156971968611) go-test took 87.5 min. Its "Test the shared
shell libs" step took 76.5 min of that, and the 89 mutation suites took 4,372 s
of the step, against 221 s for the other 55 files. These are the job log's
per-file header timestamps, differenced.

So no push and no PR check runs any of them. All of them run **once a week and
before a release** (owner decision 2027-01-02: "The mutation tests do not have
to run with every run. Once a week and before a release is enough."). It replaces
the decisions of 2026-12-22 (the suites a diff touches run before every push) and
2026-12-24 (all of them run every night). Both runs are on the build host, not on
GitHub, which is what stays of the latter.

| Where | What runs |
|---|---|
| `tools/mutation-run.sh`, weekly on the build host `factory` | every suite |
| `tools/mutation-run.sh <repo> <commit>`, in every release (`ir:release`, Steps 1.6 and 7b-mutations) | every suite, on the commit the release is cut from |
| `.github/workflows/mutation-suites.yml`, only when started by hand | every suite |
| test.yml: a push to main, and a PR from anyone, a bot or a fork included | none (`SHELL_LIB_SUITE_EXCLUDE`) |
| `tools/preflight.sh`, with or without `--changed` and `--budget`; the pre-push hook | none; the gate is a SKIP that says where they run and how to run them by hand |
| `tools/push-attested.sh` | none; its attest run names the gate as not covered, its hook run shows the SKIP |
| `tools/preflight.sh --chunk k/n`, by hand | a slice of every suite (`1/1` is all) |
| `tools/preflight.sh --changed --chunk k/n`, by hand | a slice of the suites whose subjects the diff touches |
| `bash tools/lib/<x>-mutations_test.sh`, by hand | that one |

**What this costs.** A change that stops a check from catching what it is there
for, or that moves the text a mutation is anchored on, can sit on `main` for up
to a week, or until the next release. Nothing on the PR shows it. The `ir:release`
skill stops before the merge on a red run, on one that could not judge and on a
missing answer. That is a step the releaser follows: GitHub does not enforce it.
It adds the run's own time to a release, so the skill starts it first. The first
full run took 152 minutes for 101 suites.

**Writing or editing a suite.** Whoever adds a mutation suite or edits one runs
that one file once by hand, on the committed tree. That run is the proof of the
suite itself (AGENTS.md: a check that was added must be seen to go red). It is a
proof, not a push gate, and nothing asks for it at the push.

```bash
MUTATION_FIXTURES_STRICT=1 bash tools/lib/<x>-mutations_test.sh
```

**The weekly run.** A Factory task on the host `factory` runs this command on
a schedule. The task is Factory's, not this repository's:

```bash
R=<this checkout>; git -C "$R" fetch -q origin main &&
  S=$(git -C "$R" show origin/main:tools/mutation-run.sh) &&
  /bin/bash -c "$S" mutation-run "$R"
```

The script is read from `origin/main` rather than from the checkout, whose copy
can be days old. It makes a worktree of `origin/main`, calls
`tools/mutation-suites.sh` there under bash 3.2 and with none of the caller's
variables but `HOME`, `USER`, `LOGNAME` and `TMPDIR`, removes the worktree and
passes the answer on. Its last line names the exit code and the commit:
`mutation-run: exit 0 after <n> min, origin/main at <sha>`. A red run is a failed
Factory run. Nothing on GitHub shows it.

A release may take the weekly run's answer for its own only when that line names
exit 0 and exactly the commit the release is cut from.

The suites run with `MUTATION_FIXTURES_STRICT=1`, and every suite runs even
when one fails. A red run repeats the failed rows of each suite after the last
suite, because Factory keeps only the end of a long output (about 1,100 lines of
the run on 2026-12-25). The run is red, and its last lines say why, when:

- a suite failed (the runner names it);
- a suite skipped itself: this is the only place all of them are graded;
- a suite in `tools/lib` left no line in `MUTATE_LOG`, the list
  `tools/mutate.sh` keeps of what it mutates: it exited 0 without mutating
  anything, or never ran. `opencode-v2-spec-bounce-mutations_test.sh` is exempt
  by name, because it breaks copies of a recording without `tools/mutate.sh`;
  the run is also red once that suite is gone or does leave a line;
- a suite mutated a file its row in `tools/lib/mutation-subjects.tsv` does not
  list (below);
- no suite was found.

**A PR that changes an XCTest suite.** Some suites call
`swift_mutation_skip_without_xctest`. On a host without XCTest (a Mac with only
the Command Line Tools) `--chunk` skips them by name, and no PR check runs
them. On a Mac with Xcode, `tools/mutation-run.sh . <branch>` runs every
suite on the branch as committed. Without one, start the workflow on the
branch, once it is pushed; this is what it is kept for:

```bash
gh workflow run mutation-suites.yml --ref <branch>
```

**What a suite's subjects are.** Every suite has one row in
`tools/lib/mutation-subjects.tsv`: its file name, a tab, and the files it
mutates and the tests that judge it. A path ending in `/` stands for everything
under it. Under `--changed --chunk`, `mutation_scope_select`
(`tools/lib/mutation-scope.sh`) selects a suite when the diff changes, deletes or
renames away one of those paths, or changes the suite itself. A change to a
shared file selects only the suites that list it: for `tools/preflight.sh`, 9 of
98, and for `tools/mutate.sh`, only its own.

A new suite needs a row. Three things enforce it:

- `tools/lib/mutation-scope_test.sh`, which test.yml runs on every PR, fails
  when a suite has no row or two, a row names no suite or no path, a path does
  not exist, or a suite sits outside `tools/lib`;
- until the row exists, every `--changed --chunk` run selects the suite, and the
  gate prints `NO SUBJECTS DECLARED`;
- `tools/mutation-suites.sh` compares the files `tools/mutate.sh` really mutated
  (`MUTATE_LOG`) with the row. It cannot see a test the row leaves out, nor a
  suite that does not use `tools/mutate.sh`
  (`opencode-v2-spec-bounce-mutations_test.sh`).

What cannot be decided runs more, not less: an unreadable table or an
unlistable deletion runs every suite, and an unreadable diff ends preflight
with an error.

How many suites a diff selects, before and after this rule, counted on
2026-12-22 with the command below (before: the same call in 2327ebe45's tree,
with its own arguments, 34 to 37 s each; after: under 1 s):

| Diff | Before, of 95 | After, of 98 |
|---|---|---|
| `tools/preflight.sh` | 21 | 9 |
| `core/pkg/tailer/tailer.go` and `core/adapters/inbound/agents/opencode/pid.go` | 72 | 6 |
| `tools/lib/vibe3-column-mutations_test.sh` | 38 | 1 |
| `docs/ci-gates.md` | 19 | 0 |

```bash
. tools/lib/mutation-scope.sh
mutation_scope_select tools/preflight.sh tools/lib/mutation-subjects.tsv tools/lib/*-mutations_test.sh | grep -c '^run'
```

**The preflight gate.** Preflight's `tools` group has two gates:
`tools/lib shell-lib tests`, in phase 1, runs every `tools/lib/*_test.sh` but
the mutation suites, and `tools/lib mutation suites` is the last gate of
phase 2. Without `--chunk` that gate is one SKIP row: it starts no suite, is
never a PASS or a NOT RUN, and cannot fail the run. `--budget` and the pass
ledger do not change that.

**`--chunk k/n`** runs only the mutation-suite gate, and of the suites only every
n-th, starting at the k-th, in name order. With `--changed` it deals out only the
suites whose subjects the diff touches. `1/n` to `n/n` together run each of them
exactly once. Each is one foreground call. It implies `--only tools`, and is
refused with `--budget`, `--linux`, `--attest` or another `--only` group: a suite
killed by a budget would leave its mutation in a tracked file.

The gate prints each selected suite with its reason, and the runner names each
skipped one with its own. A red suite fails the run. The suites run with
`MUTATION_FIXTURES_STRICT=1`, so on a dirty tree they fail instead of exiting 0
unrun. A strict run would fail the XCTest suites on a host without XCTest, so
there the gate skips them by name and lists them with the files that skipped
themselves. A chunk run records its passes in the pass ledger, so a second one
on the same inputs answers them CACHED. `tools/mutation-run.sh` reads no ledger.

How long a slice takes, measured on the Factory host on 2026-12-22 by
differencing the timestamps of the runner's `== <file> ==` lines over
`tools/preflight.sh --changed --chunk k/10` runs:

- the 85 suites that ran there took 3,498 s in all;
- the mean was 41 s and the median 20 s;
- the slowest were `pr-merge-candidates` 332 s, `gate-ledger-reads` 288 s,
  `gate-ledger-record` 276 s, `gate-ledger-keys` 212 s and `gate-ledger-sets`
  208 s.

So about five suites fit one 600 s call. If a chunk outlives one call, split it.
`k/n` is exactly `k/2n` plus `(k+n)/2n`, so one slice can be re-run in two halves
without disturbing the rest.

### CI skips a covered macOS job (#2264)

`test.yml` and `macos-swift.yml` each start with a `decide` job on
`ubuntu-latest`, for `pull_request` and `push` only. It runs
`tools/lib/local-preflight-verify.sh decide` from a checkout of the base ref:
a PR's base commit, or the previous tip of `main` on a push. So a change
cannot loosen the verifier, its list or its contract, and a base ref without
the verifier covers nothing. The workflow file itself is the PR's own: a PR
that edits `test.yml` or `macos-swift.yml` can skip any job (as it could
before #2264). ir:pr-merge answers that twice: `pr-merge-candidates.sh`
refuses a skipped macOS job its own checkout's verifier does not confirm, and
reports every `.github/` change to the review, which vetoes one that weakens a
check. The script itself does not hold a PR for touching `.github/` (owner
decision 2026-12-22). For our own PRs both answers come from the session that
did the work, with `/ir:pr-merge <N>`: the daily pass skips them (owner
decision 2026-12-25). For each macOS job (`go-test`, `swift-build`, `swift-test`) it
writes `covered` or `not-covered`, with a notice naming who covered the job,
or why not, and how long it waited.

`go-test`, `swift-build` and `swift-test` need `decide` and carry

```yaml
if: ${{ !cancelled() && (needs.decide.result != 'success' || needs.decide.outputs.<job> != 'covered') }}
```

In a run nobody cancelled, a job is skipped only when `decide` succeeded and
said `covered`. A failed, timed-out or skipped `decide` runs it. Without a status function GitHub adds
an implicit `success()`, under which a failed `decide` would skip the job, and
GitHub counts a skipped required check as passed. The throwaway PR #2267
measured that: `go-test` SKIPPED with `isRequired` true, and the merge state
`UNSTABLE` (from other checks still pending), never `BLOCKED`.

A run cancelled while `decide` is still going presumably marks the macOS jobs
skipped rather than cancelled, because `!cancelled()` is then false; before
#2264 `go-test` had no `needs:` and read CANCELLED. Nobody has measured this
(it takes one throwaway run cancelled during `decide`). Until then, re-run a
cancelled run before merging its PR by hand: GitHub would count those
skipped required checks as passed. `pr-merge-candidates.sh` still refuses a
trusted PR's unverified skip, and any other tier's skipped `go-test`, but
counts a non-trusted PR's skipped `swift-build` or `swift-test` as a pass.

**What covers a job** (`judge`, in this order). The first of rules 1 to 5
that fails makes every job `not-covered`; rule 6 then decides each job on
its own, so one status can cover `go-test` and not `swift-test`:

1. the base ref's list passes `local_preflight_list_check`;
2. the PR's author is the login of a `host` record, so the list is the
   allowlist;
3. the head branch is in this repository (a fork never skips);
4. the newest `local-preflight` status on the head (by `created_at`, then id)
   is `success`, its description matches `LOCAL_PREFLIGHT_DESC_RE`, its
   creator is the login of the host it names, and its `covered=` hash is the
   base list's;
5. on a push: the pushed commit's tree is the merged PR head's tree, so `main`
   skips only the tree that was attested, whatever the merge method (the
   maintainer's reading (b));
6. every row the host has for the job is `covered`. A job with an excluded
   row, or no row, runs.

**Waiting.** On a PR, `decide` polls the statuses every 10 s for up to 300 s,
because the status is posted after the push. It does not wait when the answer
is already final (an untrusted author, a fork, an invalid status), when no
host covers the job in full, or on a push (the status is already on the PR
head). A status that arrives late costs only the runner it would have saved:
the job runs.

**The merge tooling.** `tools/pr-merge-candidates.sh --pr <N>` counts a trusted PR's
skipped `go-test`, `swift-build` or `swift-test` only when its own checkout's
verifier confirms the status on the head. Otherwise it skips the PR with
`ci-skipped-unverified:<job>`. Every other tier keeps
`ci-required-not-success:<check>` for a skipped required check.

**Tests.** `tools/lib/local-preflight-verify_test.sh` drives the verifier with
a stubbed `gh`. `tools/lib/macos-skip-decision_test.sh` evaluates each macOS
job's `if:` for every way `decide` can end, checks the base-ref checkout, and
runs the extracted `run:` block for a PR and a push.
`tools/lib/pr-merge-candidates_test.sh` rows 161 to 165 hold the merge rule.
`tools/lib/local-preflight-verify-mutations_test.sh` and
`tools/lib/macos-skip-decision-mutations_test.sh` break each check and
require a red.

### Several runs at once — what the budget does under fleet load (#2022)

`/ir:fleet` dispatches several `ir:exec` runs over the same machine, and each
one drags the pre-push hook's `--budget 540` behind it. Three of these ran
concurrently on 2026-09-20, each with `go test -race` plus
`replay-fixtures.sh` in scope, and load average reached **39.60**. At that
load the budget kills gates that pass comfortably on a quiet machine, so a
`TIMEOUT` says the machine was busy rather than that the diff is broken.

Three rules follow, and they cost nothing when a single run has the machine to
itself:

- **Cap concurrency from the declared scopes, not from a fixed number.** Two
  when any queued ticket touches `replaydata/` or `core/`, otherwise three.
  The 39.60 figure is one observation on one machine, not a measurement across
  machines — state it as the reason and revise it when a run contradicts it.
- **Key every wait on a marker in a log the run owns.** A wait keyed on a
  process name matches a sibling worktree running the same script, and
  `pgrep -f "replay-fixtures.sh"` did exactly that during the same run. The
  redirect has to put the marker inside the log, which the obvious spelling
  does not: `cmd > log 2>&1; echo "EXIT=$?"` sends the marker to the outer
  shell, so a poll for it never terminates. Write
  `{ timeout <N> bash <cmd>; echo "EXIT=$?"; } > <own-log> 2>&1`.
- **Do not run a gate the diff cannot break.** Two of three agents ran the
  macOS Swift suite on diffs touching no Swift file, leaving build output in a
  worktree that had no Swift change (#2022 §1.2 reports 319 compiled objects
  in one such `platforms/macos/.build`; that count is quoted from the issue
  and was not re-measured here). `--only swift` is for `platforms/macos/`
  changes, and the `swift` gate is the one documented as able to consume the
  whole budget on its own.

Recovery from a load-induced `TIMEOUT` is the hook's own printed line: re-run
the named `--only <group>` unbounded and in the foreground, then push with
`git push --no-verify` citing that green run. Read the push's exit status
directly rather than through a pipe, and confirm `git status -sb` shows a
tracking branch afterwards.

### Fuzzing — every night, on GitHub

`.github/workflows/fuzz.yml` runs `tools/fuzz.sh 240` at 02:41 UTC: every Go fuzz
target in `core/`, four minutes each, on Linux. The script finds the targets
with `go test -list`, and a run that finds none fails. It is not a PR gate. A
pull request runs the same targets on their seeds only, inside
`go test ./core/...`.

A red run names the target and keeps the failing input as the artifact
`fuzz-failures`. Put the file under `testdata/fuzz/<target>/` of the target's
package, fix the code, and commit both. By hand: `tools/fuzz.sh 60`.
`tools/lib/fuzz_test.sh` drives the script on a throwaway module.

### Orphan branches — a pushed branch with no PR (#2029)

A branch can be pushed and never turned into a pull request, and no PR-gating
check can see it, because there is no PR to gate. On 2026-09-22 two were found
by hand: `feat/1887-desktop-driver-stability`, 43 commits ahead of `main` for
16 days after its issue closed, and `fix/dsh-watch-deadline-reconcile`, which
held the only fix for a red `main` for about nine hours. Two checks close it:

- **`tools/lib/pr-exists.sh <branch>`** — the PR-level twin of
  `tools/lib/ref-exists.sh`. Exit 0 when a PR (open, closed or merged) from
  this repository has exactly that head, 1 when none ever did, 2 when it could
  not look (gh failure, non-JSON answer, empty or glob branch). It asks
  `gh pr list --state all --head <branch>`, whose filter is exact on the name
  — a prefix such as `feat/2022` does not match `feat/2022-…`, asserted
  against the real gh in `tools/lib/pr-exists_test.sh` — but NOT on the owner:
  `--head fix/ghostty-tab-focus` returns fork PR #1470 although origin has no
  such branch (run 2026-09-24). So only `isCrossRepository == false` rows
  count. `ir:exec` §6 and `ir:release` 7b run it right after `gh pr create`;
  `ir:fleet` runs it when verifying and resuming a hand-back.
- **`tools/orphan-branch-lint.sh [--max-age-hours N]`** — the backstop for
  sessions that follow no skill. It fetches with `--prune`, lists every PR
  once (`gh pr list --state all --limit 100000 --json
  headRefName,isCrossRepository`), and looks up each `origin/*` branch ahead
  of `origin/main` in the set of this repository's PR heads. An orphan older
  than the threshold (default 24h) exits 1; a younger one is `INFO`. gh
  failing, a non-array answer, or a listing that fills its own `--limit` (so
  may be truncated) exits 2 with no `OK` line. Knowingly PR-less branches go
  in `tools/orphan-branch-lint.waivers` with a reason, and a waiver naming no
  ahead-of-main branch fails. `.github/workflows/orphan-branches.yml` runs it
  daily (06:17 UTC) and on `workflow_dispatch`; it is not a PR gate, and a red
  run in the Actions tab is the signal.

One listing, not one query per branch. gh pages through the whole list up to
`--limit`: on 2026-09-24 `gh pr list --state all --limit 5000 --json
headRefName,isCrossRepository --jq length` returned 1217, equal to GraphQL
`pullRequests.totalCount`, in about 8s. The first version of the lint queried
per branch — 532 of the 533 remote branches are "ahead" of `main`, because
squash-merged branches stay that way — and a full run took 371s and 532
GraphQL calls, which also put it on course for `GITHUB_TOKEN`'s hourly limit
as branches accumulate. That design rested on reading `--limit 1000` → 1000
rows as a truncated page; it was the limit, not a page cap.
The listing version's full local run on the same day took 28s wall clock
(timed with `date +%s` around `tools/orphan-branch-lint.sh`) and named the same
single branch, `feat/1887-desktop-driver-stability`, 43 ahead.

Every set lookup in the lint reads a here-string, never `printf | grep -q`.
Under `pipefail`, `grep -q` exiting on an early match SIGPIPEs the `printf`,
the pipeline reports 141, and that reads as "no". The listing version's first
live run did exactly this: it named 10 branches that all have PRs. Row 1b of
`tools/lib/orphan-branch-lint_test.sh` reproduces it with 20001 listed heads.

Both scripts run inside the `tools` gate through
`tools/lib/pr-exists_test.sh` and `tools/lib/orphan-branch-lint_test.sh`
(a throwaway bare-repo remote plus the stub gh in
`tools/lib/testdata/pr-exists/gh-stub.sh`). Their mutation fixtures are
`tools/lib/fleet-checkers-mutations_test.sh` (group 4) and
`tools/lib/orphan-branch-lint-mutations_test.sh`.
