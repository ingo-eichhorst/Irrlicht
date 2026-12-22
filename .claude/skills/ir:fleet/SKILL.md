---
name: ir:fleet
description: >
  Orchestrate several `ir:exec` runs over several Irrlicht issues, and verify
  what the agents actually did rather than what they reported. A dispatcher:
  it orders tickets by their declared dependencies, surfaces the human
  prerequisites no agent can obtain, groups what is left by declared file
  scope, states a concurrency limit and its reason, watches each running agent
  for the divergences the wave-1 run produced, checks every hand-back against
  a mechanical instrument, and corrects the specific step that went wrong.
  Four checkers do the deciding — `tools/lib/fleet-scope-overlap.sh`,
  `tools/lib/fleet-review-evidence.sh`, `tools/lib/ref-exists.sh` and
  `tools/lib/pr-exists.sh` — so a
  verdict cites a command rather than a reading. A dependency chain that
  serialises every ticket is still a fleet: the ordering and the QA are the
  job, not only the parallelism. Use when the user says "/ir:fleet", "run the
  fleet", "execute these issues together", or names several issue numbers to
  work at once. Also read its "Brief a Factory task" section before you write
  any Factory task brief (new work, PR rework, continuation) for
  irrlicht-builder. It produces ready PRs and merges nothing.
---

# Irrlicht fleet — dispatcher over `ir:exec`

**The iron rule: this skill does not re-teach `ir:exec`.** Both rules the
wave-1 fleet broke on 2026-09-20 were already written in
`.claude/skills/ir:exec/SKILL.md`, in plain imperative English, and three of
three agents broke the first one anyway. A sixth sentence in the same file is
not the fix. Observing what an agent does, and correcting it while it runs, is.

**Why a dispatcher.** Each ticket's work is one `general-purpose` Agent that
burns its own context and hands back a short report. The parent spends its
context on scheduling, verification and correction, which is the part no
subagent can do for itself.

**What verification means here.** Check the claim, not the conclusion. Every
wrong answer during the wave-1 run came from a check that confidently answered
a different question than the one asked: a wait keyed on a process name that a
sibling worktree also matched, an exit marker written to the outer shell
instead of the log, and a ref matched by substring against an object id. A
verdict in this skill names the command that produced it.

## Invocation, and what this refuses

```text
/ir:fleet <N> <N> <N>
/ir:fleet <N>-<N>
```

Explicit issue numbers only — as a list, or as one contiguous range. A
range names its own members, so it does not grow when the tracker does.
Refuse each of these, and say which one applies:

- A label, a milestone, or "every ready-for-agent issue". Expanding a query
  into a work-list is the easy way to dispatch far more work than intended,
  and the work-list changes under you between one run and the next.
- A ticket with no current `ready-for-agent` triage decision record. Report it
  and stop for that ticket. Do not infer a plan, and do not run `/ir:triage`
  unasked.
- Any request to merge. This skill produces ready PRs, exactly as `ir:exec`
  does.

No agent in the fleet files a GitHub issue. Never put "open a follow-up issue"
in a brief: that would reach the tracker without the maintainer ever seeing
the instruction that created it.

## Order the tickets before you group them

Scope overlap decides what may share a wave. It does not decide what may run
at all. Two passes come first, and both read the ticket body already in the
scratchpad.

**Dependency pass.** A ticket that names another ticket of this run as a
dependency cannot start until that one has merged. Read the declaration out of
the section that carries it, and treat a missing section as unknown.
`$SCRATCH` here and below is this session's scratchpad directory — the path
the system prompt names; set it once with `SCRATCH=<that path>`:

```bash
f="$SCRATCH/fleet-<N>-body.md"
grep -q '^## 4\.' "$f" || { echo "UNDECLARED: #<N> has no '## 4.' section"; }
awk '/^## 4\./{f=1;next} /^## /{f=0} f' "$f" | grep -oE '#[0-9]{3,5}' | sort -u
```

**Do not filter the whole body by keyword instead.** A pipeline of
`grep -iE 'depends|needs'` then `grep -oE '#[0-9]{3,5}'` matches only the
heading, because the dependency items name the ticket and not the word. Run
against `#2009` on 2026-09-22 it printed nothing, for a ticket whose `## 4.`
section names `#2008` in its second line. Nothing and no-dependency read
identically, which is the shape `AGENTS.md` forbids of any check.

Measured with the working command on 2026-09-22 for `#2008`-`#2013`:

| Ticket | Declares |
|---|---|
| `#2008` | `#1994`, `#1995`, `#1996` — all closed, so it is free to start |
| `#2009`, `#2010`, `#2011` | `#2008` |
| `#2013` | `#2002`, `#2006` (both closed), `#2008` |
| `#2012` | `#2008` **and** `#2009` |

Five of the six name `#2008`, so dispatching that set as one wave would have
produced five agents blocked on a tree the sixth had not created yet. The
keyword pipeline also hid `#2012`'s second edge entirely. Build the waves from
the dependency order first, then apply scope overlap inside each wave.
Dispatch the next wave only once the blocking PR has merged — a ticket whose
dependency is merely open still has nothing to build on.

**Prerequisite pass.** A ticket can require something no agent can obtain: a
consented test account, a credential, a logged-in browser profile. Surface
every one to the maintainer BEFORE dispatch, not after an agent has burned its
context discovering it:

```bash
grep -n -iE 'required test access|consented|consent to read' \
  "$SCRATCH/fleet-<N>-body.md"
```

A blocked prerequisite does not always mean "do not dispatch". Read what the
ticket says it delivers without it, and quote that sentence in the plan.
`#2013` states that without a cloud account it is a rules-and-fixtures ticket
and still worth landing; `#2011` and `#2012` make their access mandatory.
Dispatch a reduced form only when the ticket itself defines one, and name in
the brief which form the agent is running.

## Build the dispatch plan

Fetch each ticket's body into the scratchpad, then let the checker decide.
Scratchpad filenames carry the ticket number, because the scratchpad is
session-scoped and concurrent agents share it:

```bash
for n in <N> <N>; do
  gh issue view "$n" --repo ingo-eichhorst/Irrlicht --json body --jq .body \
    > "$SCRATCH/fleet-$n-body.md" ||
    { echo "REFUSE: could not fetch #$n"; exit 2; }
done
tools/lib/fleet-scope-overlap.sh "$SCRATCH"/fleet-*-body.md
```

The redirect creates the file before `gh` runs, so it leaves an empty file
behind on an auth expiry or a rate limit. Without that guard the checker reads
the empty file, says the ticket declares no scope, and the run dispatches a
ticket whose body was never fetched.

Read its exit status first, then the line that produced it:

| Status | Line | Action |
|---|---|---|
| 0 | `DISJOINT` | they may share a wave |
| 1 | `OVERLAP` | put those two in different waves |
| 2 | `UNDECLARED` | that ticket runs solo |
| 2 | `REFUSE` | the input could not be read; stop and fix it |

Status 2 carries both of the last two cases, so reading the status alone
collapses "this ticket declares no scope" into "I could not look at this
ticket". Those need different actions.

A ticket whose scope is `UNDECLARED` is not "probably fine". Most open tickets
have no `## 5.` section at all, so the answer is unknown rather than
reassuring, and an unknown scope is never co-dispatched.

**Concurrency.** Two when any declared scope touches `replaydata/` or `core/`,
otherwise three. The load observation behind that split lives in
`docs/ci-gates.md`, under "Several runs at once", together with the recovery
from a load-induced `TIMEOUT`. Cite it rather than retyping the figure.

When every pair the checker compares reports `OVERLAP`, the wave size is one
and the run is a serial pipeline. That is a valid fleet, not a refusal.
Measured on 2026-09-22, all fifteen pairs of `#2008`-`#2013` overlapped on
`replaydata/providers/`, because every one of those tickets writes into the
same new tree. What the fleet contributes there is the ordering, the
prerequisite report and the hand-back verification — none of which a single
`ir:exec` run performs for itself.

Print the plan before any agent starts. Name the tickets, the directory keys
the checker compared, the verdict per pair, the limit, and the rule that
produced the limit.

## Dispatch a wave

One `general-purpose` Agent per ticket. Not `Explore`, which has no `Agent`
tool and so cannot reach `ir:exec`'s own review delegation. Do not pass
`isolation: "worktree"`; `ir:exec` creates its own worktree.

A spawned agent does not reliably start in this session's working directory,
so bind it explicitly. Compute the main checkout once and substitute it for
`<repo-root>`. `--show-toplevel` is the wrong question: run inside a worktree
it answers with that worktree, and every dispatched `ir:exec` would then nest
its own worktree inside the fleet's. Measured in
`.claude/worktrees/2022-ir-fleet` on 2026-09-20, `--show-toplevel` gave that
worktree while `--git-common-dir` gave `/Users/ingo/projects/irrlicht/.git`:

```bash
REPO_ROOT=$(dirname "$(git rev-parse --path-format=absolute --git-common-dir)")
```

`--path-format=absolute` is what keeps it absolute from the main checkout, where
`--git-common-dir` alone answers `.git` and the brief would say `Repo root: .`.
Measured in `/Users/ingo/projects/irrlicht` on 2026-09-24 (#2045).


```text
Agent(
  subagent_type: "general-purpose",
  description: "ir:exec <N>",
  prompt: "Read and execute .claude/skills/ir:exec/SKILL.md for issue <N>.
           Repo root: <repo-root>. FIRST cd there. Run every command from the
           worktree ir:exec creates, never from the main checkout.
           Follow section 4's concurrent-run rules exactly. They are written
           there; this brief does not restate them, because restating a rule
           an agent already has is what failed on 2026-09-20.
           One thing section 4 cannot know: you share this session's
           scratchpad with the rest of the fleet, so name every file
           fleet-<N>-<purpose>.
           Put the review findings themselves in your final text, and end the
           reviewer's hand-back with the line
           `review: effort=<tier> findings=<N>` so the evidence check can run.
           Say plainly if a delegated review returned nothing.
           File no GitHub issue. Do not merge.
           Return: the PR link, the gates that ran, the SKIP lines --changed
           printed, the review effort and its findings, and any step you could
           not complete."
)
```

## Brief a Factory task

This section is for work handed to `irrlicht-builder` as a Factory task instead
of a spawned Agent. Such a run starts in a Factory worktree of its own, unless
the task was created with `--no-worktree` (`task edit` cannot change that
later). The builder's shell returns there after every call that `cd`s outside
it, so a brief that sends the work elsewhere has its gates inspect the wrong
tree.

**A brief names exactly one worktree to work in.** Never write "ignore the
Factory worktree": if the work belongs elsewhere, create the task with
`--no-worktree`. Pick the shape before you create the task:

| Work | Worktree | Start | Push |
|---|---|---|---|
| New work | Factory | `git fetch origin && git merge --ff-only origin/main` | `HEAD:<new-branch>` |
| New work through `ir:exec` | the one `ir:exec` creates; task created with `--no-worktree` | `ir:exec` section 2 | `ir:exec` section 6 |
| Rework, everything pushed | Factory | `git fetch origin && git checkout --detach origin/<branch>` | `HEAD:<branch>` |
| Continuation, work left unpushed in `<old>` | `<old>`; task created with `--no-worktree` | `cd <old>` | `<branch>` |
| The same, but the task has a Factory worktree | Factory | carry the work over, below | `HEAD:<branch>` |

`<old>` is the absolute path of the earlier run's worktree, usually under
`.claude/worktrees/`. Look before choosing: `git -C <old> status --porcelain`
and `git -C <old> log --oneline origin/<branch>..HEAD` both print nothing when
everything was pushed.

**Carry unpushed work over.** Commits are shared between worktrees; edits are
not. Run this in the Factory worktree:

```bash
git checkout --detach "$(git -C <old> rev-parse HEAD)"
git -C <old> diff HEAD --binary > "$SCRATCH/wip.patch"
[ ! -s "$SCRATCH/wip.patch" ] || git apply "$SCRATCH/wip.patch"
git -C <old> ls-files --others --exclude-standard   # copy each of these over
```

A plain `git diff` drops staged changes, and no diff carries untracked files.

**Post `local-preflight` from a rework.** The poster refuses a detached HEAD,
because only a branch head carries the status a PR reads. A brief that asks for
the post includes these steps, run in the Factory worktree after the push:

1. `git log --oneline HEAD..<branch>` must print nothing: step 3 moves the
   local branch, and would drop any commit listed. No such local branch is
   fine too.
2. If `git worktree list` shows `<branch>` checked out in `<old>`, step 3 fails
   with "already used by worktree". When `<old>` is clean and no live run uses
   it, free the name with `git -C <old> checkout --detach`. Its files and
   commit stay as they are. A brief that calls `<old>` read-only must allow
   this one command, or not ask for the post.
3. `git checkout -B <branch>`
4. `tools/preflight.sh --attest --post`

If step 1 lists a commit, or `<old>` is dirty or in use, skip the post and say
so in the result. Never work around the poster's check.

**Name other PRs by number, never by state.** A PR that was open when the brief
was written can be merged when the run starts, and a task can sit pending for
hours. So the brief gives the numbers and has the builder look first:

```bash
gh pr view <N> --json state,mergedAt,files
gh pr diff <N>    # when it is OPEN: which paragraphs it changes
```

- `OPEN`: keep out of the paragraphs its diff changes.
- `MERGED`: none of its paragraphs is off limits. New work starts from an
  `origin/main` that contains it; a rework merges that `origin/main` in.
- `CLOSED`: ignore it.

**A rework or polish brief caps the review at one round.** A delegated reviewer
costs well over 100k tokens. The cap still leaves no brief item unmet, because
the brief carries this text:

```text
Run one review of the new commits with ir:code-review at effort <tier>. The
reviewer marks each finding important or nit, gives each a plain
`category: <value>` line with one of ir:code-review's five values, and ends with
`review: effort=<tier> findings=<N>`. Save its raw final text as
<N>-handback.txt and run tools/lib/fleet-review-evidence.sh on that file.
Fix every finding marked important. Whatever its severity, also fix a finding
that shows an item of this brief is still unmet, or that a comment, a doc or a
printed line is untrue; change text only where that is enough.
No fix starts a second review. List every other finding as unfixed.
```

**A brief ends at the push, not at green CI.** A run that polls CI spends its
timeout and its budget on waiting; the rework of #2247 timed out that way. End
every brief, `ir:exec` ones included, with this. Leave its last paragraph out
when the brief asks for no review:

```text
Do not wait for CI. After the push, `git ls-remote origin refs/heads/<branch>`
must print the SHA that `git rev-parse HEAD` prints. Post `local-preflight` if
this brief asks for it. Then report done with: the PR link, the head SHA, each
gate that ran and its result, each review finding (fixed in <commit>, covered by
<test, gate run or "text only">; or unfixed), each check still pending, and
anything not run with its reason.

Attach the reviewer's own hand-back file. <run-dir> is the directory this run
started in, whichever worktree the work is in:
  mkdir -p <run-dir>/.build
  cp <N>-handback.txt <run-dir>/.build/
  the done command from the task prompt, plus
  --artifact .build/<N>-handback.txt
```

`tools/lib/ref-exists.sh` cannot confirm a rework's push: the branch was there
before it. Factory copies the attached file when it accepts the report, so the
copy outlives the worktree and the scratchpad. It refuses a path outside
`<run-dir>`, and git ignores `.build/`, so the tree stays clean. Only a done
report takes `--artifact`; a blocked or failed one gives the path in its
message.

**Then check CI yourself.** Run the wait as a background Bash call, which spends
no tokens until it ends:

```bash
gh pr view <PR> --json headRefOid --jq .headRefOid
gh pr checks <PR> --watch --interval 300 > /dev/null; gh pr checks <PR>
```

If the first line is not the reported SHA, that push is not the PR's head, and
its checks say nothing about this run. "No checks reported" means CI has not
registered the push yet, so ask again. Read every row, not only the required
ones: `swift-test` is not required, and the Factory host cannot run it. A row
that is missing or `skipping` has not passed unless `docs/ci-gates.md` says why
it may be skipped. A red advisory check (AGENTS.md, "Merging with an advisory
check red") reopens nothing. Read the log of any other red row before you act:

- Cancelled, or a flake: `gh run rerun <run-id>`, and leave the task closed.
- Red on `origin/main` too: leave the task closed. A rerun would test the old
  merge commit again, so once `main` is fixed, run `gh pr update-branch <PR>`
  and check CI at the new head.
- Broken by the PR's own diff: reopen the task.

**Reopen with a new start.** The old brief starts from a tree without the PR's
commits, or has `ir:exec` stop because a PR for the ticket exists. Rewrite it
first: `factory task edit <task-id> --instructions "<text>"` replaces the whole
text. Add the check, the run link and the failing line. Take start and push from
the "Rework, everything pushed" row; a task created with `--no-worktree` instead
names its existing worktree and asks to continue it. Then run
`factory task reopen <task-id>` and `factory task run <task-id>`.

## Watch a running agent

Each divergence the wave-1 run produced, with the check that catches it:

| Divergence | What it looks like | Check |
|---|---|---|
| backgrounded a gate, then ended the turn | the agent hands back with nothing committed and no PR | `git -C <worktree> log --oneline origin/main..HEAD` |
| waited on a shared process name | a `TIMEOUT` a sibling worktree caused | the brief keys every wait on a self-owned marker |
| ran a gate the diff cannot break | the Swift suite on a diff with no Swift file | `git -C <worktree> diff --name-only origin/main...HEAD` |
| reported a push that did not land | a branch that is not on the remote | `tools/lib/ref-exists.sh origin feat/<N>-<slug>` |
| reported a PR that was never opened | a pushed branch with no PR, invisible to everyone (#2029) | `tools/lib/pr-exists.sh feat/<N>-<slug>` |

An agent that hands back five times without progressing is the signature of
the first row. Correct it rather than re-dispatching the whole ticket.

## Verify a hand-back

Write the agent's claim and the orchestrator's own check as separate lines, so
a check that never ran is visible as a missing line.

```bash
tools/lib/fleet-review-evidence.sh "$SCRATCH/fleet-<N>-handback.txt"
tools/lib/ref-exists.sh origin "feat/<N>-<slug>"
tools/lib/pr-exists.sh "feat/<N>-<slug>"
gh pr view <PR> --json isDraft,mergeable,mergeStateStatus,headRefOid
gh pr checks <PR>
```

A Factory run's hand-back is the file it attached. This prints where the copy
is, relative to the directory that holds Factory's `.factory/`:

```bash
factory run provenance <run-id> --json | jq -r '.records[].artifact.storage_path'
```

When the brief asked for a review and nothing is attached, the review is
`UNPROVEN`. Do not dig it out of the builder's transcript.

`fleet-review-evidence.sh` exits 0 only when the hand-back states the effort
it ran at and carries either real findings or the explicit words "no
findings". Anything else is `UNPROVEN`. Treat a review that reported nothing
as unproven until that checker says otherwise: a dead review agent and a clean
review read identically in prose, which is the shape `AGENTS.md` forbids.

An absent check is not a passing check. Re-run the relevant checks against the
current head when the PR is conflicting.

Review the diff yourself, at the ticket's triage effort, when the delegated
review returned zero findings, or when the diff touches `core/`. Reviewing
#2018 that way found two confirmed defects that every green gate had missed,
one of them pinned by a passing test that never used the input that breaks it.

Each ticket ends with one of three words:

| Word | Meaning |
|---|---|
| `CONFIRMED` | every check agreed with the agent's claim |
| `CORRECTED` | a check disagreed; the line says what changed |
| `UNPROVEN` | a check could not run; never reported as clean |

## Correct

Re-dispatch the specific step, not the ticket. Send the agent the check that
disagreed and its output, and let it act. A brief that merely repeats the rule
the agent already broke is the failure this skill exists to replace.

## Resume after a rate limit

A session rate limit killed all four agents of wave 1 at once. Work survived
only because each had committed. Derive resume state from what `ir:exec`
already leaves on disk; do not keep a checkpoint file, which drifts away from
the real state:

```bash
git worktree list | grep -w "<N>"
git config --local --get "branch.feat/<N>-<slug>.irExecBase"
tools/lib/ref-exists.sh origin "feat/<N>-<slug>"
tools/lib/pr-exists.sh "feat/<N>-<slug>"
gh pr list --repo ingo-eichhorst/Irrlicht --state open --search "<N>" \
  --json number,isDraft,title
```

Name the existing worktree in the resume brief, so `ir:exec` resumes it
instead of stopping on its work-in-progress check. That holds for a spawned
Agent. A Factory task resumes by the continuation rows of "Brief a Factory
task" above.

## Report

Print the per-ticket verdict for every ticket, including any the fleet never
started. Hand back the PR links. State plainly which tickets carry an
`UNPROVEN` gate and why. Merge nothing, and recommend no merge.

A ticket the fleet never started is reported with the reason and the party who
can clear it: a dependency that has not merged, a prerequisite only the
maintainer can supply, or a missing triage decision record. "Not started" on
its own reads as an omission, and the maintainer cannot act on it.

## Anti-patterns

- **Do not fix a ticket's code yourself.** Correct the agent and let it act, so
  the work and its proof stay in one worktree.
- **Do not invoke the Workflow tool.** `AGENTS.md` forbids it unless the
  maintainer asks; this is orchestration by skill.
