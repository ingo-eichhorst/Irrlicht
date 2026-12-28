#!/usr/bin/env bash
# promote-recording.sh — promote a staged recording into
# replaydata/agents/<agent>/<subtree>/<folder>/recordings/<name>/.
#
# There is no "latest" at the cell root: EVERY recording (newest included)
# lives under recordings/<name>/, holding all of its own data (events,
# transcript, manifest, and — added later by refresh-golden.sh — the golden).
# Re-recording just adds a new recordings/ folder; older ones stay so the
# viewer can show drift. expected.jsonl (the spec) and metadata.json (the cell
# descriptor) stay at the cell root.
#
# Layout produced:
#   replaydata/agents/<agent>/scenarios/<folder>/
#   ├── expected.jsonl              # spec — preserved at the root
#   ├── metadata.json               # cell descriptor — artifacts repointed here
#   └── recordings/
#       └── 2026-05-15-09-40-23_irrlichd-2.1.142/   # this promotion (newest)
#       │   ├── events.jsonl
#       │   ├── transcript.jsonl
#       │   └── manifest.json
#       └── 2026-05-14-…/           # earlier recordings, untouched
#
# Recording folder name: <first-event-ts hyphenated>_irrlichd-<daemon-ver>,
# which sorts newest-first by name (the viewer's ordering).
#
# Usage:
#   promote-recording.sh [--execution-profile cli-local|desktop-local]
#     [--desktop-app-version version] <staging-dir> <agent> <scenario-folder>
#
# <staging-dir> is the output of run-cell.sh
#   (.build/refresh/<agent>/<folder>-<TS>/).
#
# If <agent> declares a hooks permission and the staged recording carries no
# hook_received event attributable to it, this prompts before promoting
# (#1754) — legitimate when the scenario genuinely produces no hook, so
# answer non-interactively with IRRLICHT_PROMOTE_HOOKFREE_OK=1 rather than
# retrying against an unanswerable prompt.
#
# Nothing is written on exit 3 (a state phase fails and the spec does not declare
# known_failing, or the spec could not be graded at all) or on exit 4 (the spec
# declares known_failing and every phase passes). Both leave the staging dir as
# it was.

set -euo pipefail

# Named once (SonarQube shelldre:S1192 — each was a repeated literal: "unknown"
# 5x, "desktop-local" 9x) so every fallback/comparison site reads the same
# constant instead of retyping a string that a future edit could misspell in
# exactly one of the copies. Marked (like recording_identity and the other
# BEGIN/END blocks below) because recording-profile-manifest_test.sh extracts
# and evals several of the blocks that now reference these names in ISOLATION
# — a fresh `bash -c`, in two of its four cases — so the constants have to be
# independently extractable too, not just defined here.
# BEGIN recording_literals
readonly UNKNOWN_VALUE="unknown"
readonly PROFILE_DESKTOP_LOCAL="desktop-local"
# END recording_literals

EXECUTION_PROFILE="cli-local"
DESKTOP_APP_VERSION=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --execution-profile)
      [[ $# -ge 2 ]] || { echo "promote: --execution-profile needs a value" >&2; exit 2; }
      EXECUTION_PROFILE="$2"
      shift 2
      ;;
    --desktop-app-version)
      [[ $# -ge 2 ]] || { echo "promote: --desktop-app-version needs a value" >&2; exit 2; }
      DESKTOP_APP_VERSION="$2"
      shift 2
      ;;
    --)
      shift
      break
      ;;
    -*)
      echo "promote: unknown option $1" >&2
      exit 2
      ;;
    *) break ;;
  esac
done

if [[ $# -ne 3 ]]; then
  echo "usage: promote-recording.sh [--execution-profile cli-local|desktop-local] [--desktop-app-version version] <staging-dir> <agent> <scenario-folder>" >&2
  exit 2
fi

STAGING="$1"
AGENT="$2"
SCENARIO="$3"

case "$EXECUTION_PROFILE" in
  cli-local | desktop-local) ;;
  *) echo "promote: unknown execution profile $EXECUTION_PROFILE" >&2; exit 2 ;;
esac
if [[ "$EXECUTION_PROFILE" == "$PROFILE_DESKTOP_LOCAL" && "$AGENT" != "claudecode" ]]; then
  echo "promote: desktop-local is only supported for claudecode" >&2
  exit 2
fi

REPO_ROOT="$(git rev-parse --show-toplevel 2>/dev/null || true)"
[[ -n "$REPO_ROOT" ]] || { echo "not in a git repo" >&2; exit 1; }

# shellcheck source=onboarding-factory/scripts/lib/shard-lib.sh
source "$REPO_ROOT/tools/onboarding-factory/scripts/lib/shard-lib.sh"
# Validate-then-write (#1333 / B2): a recording that fails its spec must never
# reach the tree.
# shellcheck source=onboarding-factory/scripts/lib/atomic-promote.sh
source "$REPO_ROOT/tools/onboarding-factory/scripts/lib/atomic-promote.sh"
# Promote-time hook-coverage prompt (#1754): the last gate before a
# hooks-declaring adapter's hook-free recording becomes committed truth.
# shellcheck source=onboarding-factory/scripts/lib/promote-hookcheck.sh
source "$REPO_ROOT/tools/onboarding-factory/scripts/lib/promote-hookcheck.sh"
# Desktop evidence validator and execution-results writer (#1887).
# shellcheck source=onboarding-factory/scripts/lib/desktop-profile.sh
source "$REPO_ROOT/tools/onboarding-factory/scripts/lib/desktop-profile.sh"
# resolve_cli_version — the version-table resolver shared with precheck.sh.
# shellcheck source=onboarding-factory/scripts/lib/cli-version.sh
source "$REPO_ROOT/tools/onboarding-factory/scripts/lib/cli-version.sh"

STAGED_DIR="$STAGING/replaydata/agents/$AGENT/scenarios/$SCENARIO"
TARGET_DIR="$REPO_ROOT/replaydata/agents/$AGENT/scenarios/$SCENARIO"
RECORDINGS_DIR="$TARGET_DIR/recordings"

# The execution profile decides whether EVERY Desktop gate in this script runs
# — the staged-evidence validator, the claude-desktop entrypoint check, the
# desktop.versions.json reads, and the execution-results writer. It used to come
# from a flag alone whose default is cli-local, so omitting the flag promoted a
# Desktop tree with every one of those skipped, stamped it `cli-local`, and let
# newest_recording_for_profile then pick it as the committed CLI baseline.
#
# Cross-check the flag against the two signals the staging tree already carries:
# what run-cell.sh recorded, and whether Desktop evidence is actually present.
# Disagreement is a stop, not a warning.
# BEGIN recording_profile_crosscheck
RUN_MANIFEST_PROFILE=""
if [[ -f "$STAGING/run-manifest.json" ]]; then
  RUN_MANIFEST_PROFILE="$(jq -r '.execution_profile // empty' \
    "$STAGING/run-manifest.json" 2>/dev/null || true)"
fi
if [[ -n "$RUN_MANIFEST_PROFILE" && "$RUN_MANIFEST_PROFILE" != "$EXECUTION_PROFILE" ]]; then
  echo "promote: promoting as $EXECUTION_PROFILE but $STAGING/run-manifest.json recorded $RUN_MANIFEST_PROFILE" >&2
  exit 2
fi
STAGED_EVIDENCE_PROFILE=""
for evidence_probe in desktop-registry.json desktop-environment.json irrlicht-session.json; do
  if [[ -e "$STAGED_DIR/$evidence_probe" ]]; then
    STAGED_EVIDENCE_PROFILE="$PROFILE_DESKTOP_LOCAL"
    break
  fi
done
if [[ "$STAGED_EVIDENCE_PROFILE" == "$PROFILE_DESKTOP_LOCAL" && "$EXECUTION_PROFILE" != "$PROFILE_DESKTOP_LOCAL" ]]; then
  echo "promote: $STAGED_DIR carries Claude Desktop evidence ($evidence_probe) but the run" >&2
  echo "  is being promoted as $EXECUTION_PROFILE, which skips every Desktop gate." >&2
  echo "  Pass --execution-profile desktop-local." >&2
  exit 2
fi
# END recording_profile_crosscheck

if [[ ! -f "$STAGED_DIR/events.jsonl" ]]; then
  echo "promote: no staged events.jsonl at $STAGED_DIR" >&2
  exit 1
fi
# BEGIN scrub_check
# A column with a cleaner (run-cell.sh's scrub_recording block) promotes only
# what passes its check. The run alone does not settle that: a refused one leaves
# the raw files staged, and run-cell-multi.sh does not clean (#2192).
SCRUBBER="$REPO_ROOT/replaydata/agents/$AGENT/scrub-recording.mjs"
if [[ -f "$SCRUBBER" ]] && ! node "$SCRUBBER" --check "$STAGED_DIR"; then
  echo "promote: $STAGED_DIR is not cleaned; $SCRUBBER names what is left" >&2
  exit 1
fi
# END scrub_check
if [[ "$EXECUTION_PROFILE" == "$PROFILE_DESKTOP_LOCAL" ]]; then
  DESKTOP_SESSION_ID="$(jq -r '.cliSessionId // empty' "$STAGED_DIR/desktop-registry.json" 2>/dev/null || true)"
  DESKTOP_WORKSPACE="$(jq -r '.cwd // empty' "$STAGED_DIR/desktop-registry.json" 2>/dev/null || true)"
  if [[ -z "$DESKTOP_SESSION_ID" || -z "$DESKTOP_WORKSPACE" ]] ||
     ! desktop_validate_staged_evidence "$STAGED_DIR" "$DESKTOP_SESSION_ID" "$DESKTOP_WORKSPACE"; then
    echo "promote: desktop-local identity and session evidence is missing or inconsistent" >&2
    exit 1
  fi
fi

# A hooks-declaring adapter's recording with no hook_received event attributed
# to it is the exact failure #1735 took three attempts to diagnose (a
# complete, healthy-looking recording whose hook channel never fired). Never
# a hard failure — some scenarios genuinely produce no hook — so this prompts
# / accepts an explicit override rather than blocking (see the lib header).
promote_hookcheck "$AGENT" "$STAGED_DIR/events.jsonl" \
  default_hookfree_check default_hookfree_confirm || exit 1

# Daemon + agent CLI versions + recipe hash for the manifest.
DAEMON_VER="$UNKNOWN_VALUE"
for irrlichd_bin in "$REPO_ROOT/.build/refresh/bin/irrlichd" "$REPO_ROOT/.build/irrlichd" "$REPO_ROOT/core/bin/irrlichd"; do
  if [[ -x "$irrlichd_bin" ]]; then
    DAEMON_VER="$("$irrlichd_bin" --version 2>&1 | head -n1 | awk '{print $NF}' || echo unknown)"
    break
  fi
done
# agent_cli_version (#1333 / B3). precheck.sh already parsed this correctly,
# seconds earlier, for all TEN adapters — it just stranded the value in a
# human-readable stdout line no caller captured, so every manifest recorded
# "unknown". It now stages precheck.json; prefer that.
# Two staging shapes: run-cell.sh drives one adapter and writes
# $STAGING/precheck.json; run-cell-multi.sh drives several into one staging tree
# and writes $STAGING/<agent>/precheck.json. Check the per-adapter path first so
# a multi run can't pick up a sibling adapter's version.
# BEGIN recording_version_chain
AGENT_VER=""
if [[ "$EXECUTION_PROFILE" == "$PROFILE_DESKTOP_LOCAL" ]]; then
  AGENT_VER="$(jq -r '.claude_code // empty' "$STAGING/desktop.versions.json" 2>/dev/null || true)"
fi
[[ -n "$AGENT_VER" ]] || AGENT_VER="$(jq -r '.cli_version // empty' "$STAGING/$AGENT/precheck.json" 2>/dev/null || true)"
[[ -n "$AGENT_VER" ]] || AGENT_VER="$(jq -r '.cli_version // empty' "$STAGING/precheck.json" 2>/dev/null || true)"
# END recording_version_chain
if [[ -z "$AGENT_VER" ]]; then
  # Fallback for a promote that didn't come through run-cell.sh. This table was
  # SIX entries long while precheck's was ten, which is the other half of the
  # bug: copilot, gemini-cli, antigravity and mistral-vibe fell through to the
  # `*)` arm, so every one of their recordings was stamped "unknown" even when
  # the CLI was right there on PATH.
  #
  # Two tables that must agree is itself the hazard — adding an adapter to
  # precheck and forgetting this one silently reintroduces the bug, which is
  # exactly what happened when hermes landed (#1327) while this fix was in
  # flight. tools/onboarding-factory/scripts/lib/adapter-tables_test.sh now
  # fails when they diverge; keep it in step with precheck.sh's case block.
  #
  # That test is a HOLDING PATTERN, not the intended end state. The right home
  # for this data is replaydata/agents/scenarios.json's `.meta`, which already
  # carries exactly this shape of per-adapter map (`min_versions`,
  # `transcript_extensions`) and is already read by both scripts —
  # precheck.sh reads it inline, and this file sources shard-lib.sh, which
  # exposes meta_min_version()/meta_transcript_ext(). A
  # `.meta.cli_version_probe: {"copilot": {"bin": "copilot", "field": 4}, …}`
  # plus one accessor would delete both case blocks AND the test guarding them.
  # Deferred out of #1333 because that PR's subject is the recording guards, not
  # the catalog schema, and this block is now only a fallback (the primary path
  # reads precheck.json). Tracked for follow-up.
  case "$AGENT" in
    claudecode)   CLI_BIN="claude";   VER_FIELD=1 ;;
    codex)        CLI_BIN="codex";    VER_FIELD=2 ;;
    pi)           CLI_BIN="pi";       VER_FIELD=1 ;;
    aider)        CLI_BIN="aider";    VER_FIELD=2 ;;
    opencode)     CLI_BIN="opencode"; VER_FIELD=1 ;;
    opencode-v2)  CLI_BIN="@store"; VER_FIELD=0 ;;
    kiro-cli)     CLI_BIN="kiro-cli"; VER_FIELD=2 ;;
    kiro-ide)     CLI_BIN="kiro";     VER_FIELD=1 ;;
    gemini-cli)   CLI_BIN="gemini";   VER_FIELD=1 ;;
    antigravity)  CLI_BIN="agy";      VER_FIELD=1 ;;
    mistral-vibe) CLI_BIN="vibe";     VER_FIELD=2 ;;
    mistral-vibe-v3) CLI_BIN="vibe";  VER_FIELD=2 ;;
    copilot)      CLI_BIN="copilot";  VER_FIELD=4 ;;
    hermes)       CLI_BIN="hermes";   VER_FIELD=3 ;;
    muse)         CLI_BIN="muse";     VER_FIELD=3 ;;
    deepseek-harness) CLI_BIN="dsh";  VER_FIELD=1 ;;
    *)            CLI_BIN=""; VER_FIELD=1 ;;
  esac
  AGENT_VER="$UNKNOWN_VALUE"
  # The same resolver precheck.sh uses (lib/cli-version.sh): the trailing-period
  # and leading-"v" strips, and an "@store" arm (opencode-v2) that reads the
  # agent's store and runs no binary. A version it cannot read stays "unknown".
  if [[ -n "$CLI_BIN" ]]; then
    AGENT_VER="$(resolve_cli_version "$AGENT" "$CLI_BIN" "$VER_FIELD" 2>/dev/null)" || AGENT_VER="$UNKNOWN_VALUE"
  fi
fi

# BEGIN recording_identity
# Claude Code stores the real entrypoint on transcript records. Keep that
# value verbatim: CLI recordings normally say "cli" and Desktop-driven local
# sessions say "claude-desktop". Do not derive a new label from the profile.
ENTRYPOINT=""
if [[ "$AGENT" == "claudecode" && -f "$STAGED_DIR/transcript.jsonl" ]]; then
  ENTRYPOINT="$(jq -r 'select((.entrypoint? | type) == "string" and .entrypoint != "") | .entrypoint' \
    "$STAGED_DIR/transcript.jsonl" 2>/dev/null | head -n1 || true)"
  [[ -n "$ENTRYPOINT" ]] || ENTRYPOINT="$UNKNOWN_VALUE"
fi
if [[ "$EXECUTION_PROFILE" == "$PROFILE_DESKTOP_LOCAL" && -z "$DESKTOP_APP_VERSION" ]]; then
  DESKTOP_APP_VERSION="$(jq -r '.desktop_app // empty' "$STAGING/desktop.versions.json" 2>/dev/null || true)"
  [[ -n "$DESKTOP_APP_VERSION" ]] || DESKTOP_APP_VERSION="$UNKNOWN_VALUE"
fi
if [[ "$EXECUTION_PROFILE" == "$PROFILE_DESKTOP_LOCAL" && "$ENTRYPOINT" != "claude-desktop" ]]; then
  echo "promote: desktop-local transcript entrypoint is '$ENTRYPOINT', want 'claude-desktop'" >&2
  exit 1
fi
# END recording_identity

# Repo provenance (#1333 / B7). Serialized recording is already the documented
# contract, but nothing enforced it: a concurrent session committing in the same
# worktree mid-recording leaves manifests whose daemon_version SHA belongs to
# another session's commits. Stamping the HEAD at run start and at driver exit
# makes the smear visible rather than silent. run-cell.sh records both; fall
# back to the current HEAD when promoting outside that path.
HEAD_NOW="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
GIT_HEAD_START="$(jq -r '.git_head_start // empty' "$STAGING/run-manifest.json" 2>/dev/null || true)"
GIT_HEAD_END="$(jq -r '.git_head_end // empty' "$STAGING/run-manifest.json" 2>/dev/null || true)"
[[ -n "$GIT_HEAD_START" ]] || GIT_HEAD_START="$HEAD_NOW"
[[ -n "$GIT_HEAD_END" ]]   || GIT_HEAD_END="$HEAD_NOW"
if [[ "$GIT_HEAD_START" != "$GIT_HEAD_END" ]]; then
  echo "WARNING: HEAD moved during this recording ($GIT_HEAD_START -> $GIT_HEAD_END)" >&2
  echo "         another session committed in this worktree while it recorded, so" >&2
  echo "         daemon_version may name a build that did not produce this data." >&2
  echo "         Serialized recording assumes exclusive use of the worktree." >&2
fi
# recipe_hash pins the recorded recipe so the viewer can flag drift. $SCENARIO is
# the on-disk recording FOLDER, which for variant-folder cells is NOT the shard
# coverage_id — resolve it first so the hash isn't silently blank.
RECIPE_HASH=""
RECIPE_COV="$(shard_coverage_for_dir "$SCENARIO" "$AGENT")"
RECIPE_BLOB="$(shard_recipe "$RECIPE_COV" "$AGENT")"
if [[ -n "$RECIPE_BLOB" ]]; then
  RECIPE_HASH="$(printf '%s' "$RECIPE_BLOB" | shasum -a 256 | awk '{print $1}')"
fi

# 1. Name the new recording from its first-event ts (sorts newest-first by name).
NEW_TS="$(jq -r 'select(.ts) | .ts' "$STAGED_DIR/events.jsonl" 2>/dev/null | head -n1 || true)"
[[ -n "$NEW_TS" ]] || NEW_TS="$(date -u +%Y-%m-%dT%H-%M-%SZ)"
# ISO ts → filesystem-friendly stem: hyphenate, drop subseconds + zone.
STEM="$(echo "$NEW_TS" | sed -E 's/[T :]/-/g; s/\.[0-9]+//; s/[-+][0-9]{2}-?[0-9]{2}$//; s/Z$//')"
REC_NAME="${STEM}_irrlichd-${DAEMON_VER}"
REC_DIR="$RECORDINGS_DIR/$REC_NAME"
# Collision guard (two promotions within one second, or a re-record of the same
# captured ts): never clobber an existing recording.
if [[ -e "$REC_DIR" ]]; then
  n=2; while [[ -e "${REC_DIR}-$n" ]]; do n=$((n+1)); done
  REC_NAME="${REC_NAME}-$n"; REC_DIR="$RECORDINGS_DIR/$REC_NAME"
fi
NEW_STARTED_AT="$NEW_TS"

# 2. Fill a CANDIDATE recording dir. atomic_promote hands us a scratch path; the
#    recording only becomes real if the validator accepts it (#1333 / B2).
#    transcript.md covers markdown-transcript adapters (aider); transcript.json
#    is the metadata sidecar of sidecar-reading adapters (kiro-cli, #599) which
#    replay stages next to its scratch copy; segments.json is the segment layout
#    sidecar replay reads beside a merged transcript (mistral-vibe-v3, #2199);
#    -f guards no-op otherwise.
# BEGIN recording_manifest_population
populate_recording() {
  local dst="$1" f
  # Desktop Local recordings preserve the raw identity chain that
  # `of validate` reads. CLI staging does not create these files, so the same
  # allow-list remains a no-op for every existing recording profile.
  for f in events.jsonl session_updates.jsonl transcript.jsonl transcript.jsonl.zstd transcript.md transcript.json segments.json \
    desktop-registry.json desktop-environment.json hooks.jsonl process.json \
    irrlicht-session.json; do
    if [[ -f "$STAGED_DIR/$f" ]]; then
      cp "$STAGED_DIR/$f" "$dst/$f"
    fi
  done
  # Antigravity usage store (#766): curate captured the sibling SQLite store
  # under store/conversations/; carry the whole subtree so replay can rebuild the
  # live layout and resolve tokens + the canonical model. RecordingComplete
  # checks only required-file presence, so this extra subtree keeps `of validate`
  # green.
  if [[ -d "$STAGED_DIR/store" ]]; then
    cp -R "$STAGED_DIR/store" "$dst/store"
  fi
  # manifest.json is written INSIDE the candidate so a rejected recording leaves
  # no manifest either. expected_pass_rate is filled in by the caller after the
  # validator has spoken — it cannot be known before the candidate exists, so it
  # is stamped in a second pass below.
  jq -n \
    --arg agent "$AGENT" \
    --arg promoted_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    --arg daemon_version "$DAEMON_VER" \
    --arg agent_cli_version "$AGENT_VER" \
    --arg execution_profile "$EXECUTION_PROFILE" \
    --arg entrypoint "$ENTRYPOINT" \
    --arg desktop_app_version "$DESKTOP_APP_VERSION" \
    --arg recipe_hash "$RECIPE_HASH" \
    --arg recording_started_at "$NEW_STARTED_AT" \
    --arg git_head_start "$GIT_HEAD_START" \
    --arg git_head_end "$GIT_HEAD_END" \
    '{
      promoted_at: $promoted_at,
      daemon_version: $daemon_version,
      agent_cli_version: $agent_cli_version,
      recipe_hash: $recipe_hash,
      expected_pass_rate: "",
      recording_started_at: $recording_started_at,
      git_head_start: $git_head_start,
      git_head_end: $git_head_end
    }
    + (if $agent == "claudecode" then {
        execution_profile: $execution_profile,
        entrypoint: $entrypoint
      } else {} end)
    + (if $execution_profile == "desktop-local" then {
        desktop_app_version: $desktop_app_version
      } else {} end)' > "$dst/manifest.json"
}
# END recording_manifest_population

# 3. Validate the candidate against the cell's expected.jsonl. Echoes the pass
#    rate; non-zero rejects. Run ONCE now, where it gates — the old flow ran
#    expected-validate twice, once for the manifest field and once for the gate.
#    --profile is NOT optional here. A phase may carry per-profile expectations
#    (#1925), and grading a desktop-local candidate as cli-local applies the
#    CLI's expectations to events the CLI never produced. That is what this call
#    did before: every Desktop candidate was rejected at 1/2 phases on
#    session_birth, which is why no Desktop recording was ever promoted.
# BEGIN validate_recording
validate_recording() {
  local cell_dir="$1" rec_name="$2" out
  if out="$(cd "$REPO_ROOT" && go run ./tools/onboarding-factory/cmd/expected-validate \
      --profile "$EXECUTION_PROFILE" "$cell_dir" "$rec_name" 2>/dev/null)"; then
    echo "$out" | jq -r '.summary' 2>/dev/null || echo ""
    return 0
  fi
  # jq exits 0 on EMPTY stdin — zero JSON inputs is not an error to jq
  # (measured: `printf '' | jq -r '.summary'` prints nothing and exits 0,
  # while genuinely malformed non-empty input like "not json" DOES exit
  # non-zero and DOES reach the `||` below) — so the `|| echo
  # "$VALIDATE_FAILED_SENTINEL"` fallback two lines down can never fire when
  # $out is empty. And $out IS empty exactly when expected-validate's own
  # internal-error path fires (exit 2 — e.g. a malformed expected.jsonl,
  # anywhere in the file, not only its meta line) and writes nothing to
  # stdout. Before this guard that silently stamped an EMPTY
  # expected_pass_rate into manifest.json instead of the sentinel —
  # indistinguishable from "the validator ran and legitimately found nothing
  # to say" (#1967 QA finding). Check $out's emptiness FIRST, so the sentinel
  # path is reachable regardless of what jq does with an empty pipe.
  #
  # $VALIDATE_FAILED_SENTINEL (declared once, in atomic-promote.sh, sourced
  # above) is not merely cosmetic here: atomic_promote's known_failing
  # exception refuses UNCONDITIONALLY whenever the summary it receives is
  # EXACTLY this value — it means "never reached a single phase", which
  # known_failing does not license (#1967 QA, second finding: a valid
  # known_failing:true on line 1 with a broken phase on line 2 used to
  # promote anyway, because the gate's own known_failing read is a cheap
  # head -n1 of line 1 alone). Echoing anything other than this exact string
  # here would silently defeat that gate.
  if [[ -z "$out" ]]; then
    echo "$VALIDATE_FAILED_SENTINEL"
    return 1
  fi
  echo "$out" | jq -r '.summary' 2>/dev/null || echo "$VALIDATE_FAILED_SENTINEL"
  return 1
}
# END validate_recording

echo "validating candidate recording against expected.jsonl..." >&2
# An assignment inside an AND-OR list is not errexit-fatal, and `$?` in the ||
# arm is the function's return code — so this captures rc 0/1/2/3/4 (#1967 added
# 2: promoted despite failing validation, known_failing:true) without turning
# errexit off for a span of script.
#
# CI's replay gate grades cli-local recordings only, so a Desktop run whose
# phases pass is kept on a cell that is flagged for its CLI recording.
PASSING_FLAGGED=""
if [[ "$EXECUTION_PROFILE" == "$PROFILE_DESKTOP_LOCAL" ]]; then
  PASSING_FLAGGED="keep-passing-flagged"
fi
NEW_PASS_RATE="$(atomic_promote "$TARGET_DIR" "$REC_NAME" populate_recording validate_recording "$PASSING_FLAGGED")" \
  && PROMOTE_RC=0 || PROMOTE_RC=$?

if [[ "$PROMOTE_RC" == "3" ]]; then
  echo "WARNING: new recording fails expected.jsonl validation ($NEW_PASS_RATE)" >&2
  echo "         NOTHING was written — the candidate was discarded, so there is no" >&2
  echo "         half-promoted directory to rm -rf before re-promoting." >&2
  echo "         either the recipe needs tightening (likely) or the daemon drifted from spec (file an issue)" >&2
  echo "         re-run with the staged capture to see the full report." >&2
  exit 3
fi
if [[ "$PROMOTE_RC" == "4" ]]; then
  echo "REFUSED: expected.jsonl declares known_failing, but every phase passes ($NEW_PASS_RATE)." >&2
  echo "         NOTHING was written, and the staged capture is untouched." >&2
  echo "         known_failing covers the state phases only, so tools/replay-fixtures.sh" >&2
  echo "         would fail the build on this recording. Which of these is it?" >&2
  echo "         - Only a figure or field that no phase asserts is wrong: drop the flag" >&2
  echo "           (of cell spec), do not assert the figure, name it in the spec's notes," >&2
  echo "           keep daemon=bug, and run this again on the same staging dir." >&2
  echo "         - The daemon handles it now: drop the flag, correct the assessment, and" >&2
  echo "           run this again." >&2
  echo "         - A phase should have failed: this run does not show the bug. Find out" >&2
  echo "           why before you promote anything." >&2
  exit 4
fi
if [[ "$PROMOTE_RC" == "2" ]]; then
  # #1967: expected.jsonl declares known_failing:true, so atomic_promote let a
  # sub-100% candidate through on purpose (record/SKILL.md Step 3). This is a
  # deliberate exception, not a silent success — print something that cannot
  # be mistaken for either the rc=0 clean-pass path below or the rc=3
  # rejection above; an agent scanning this script's stdout must be able to
  # tell "promoted because it truly passed" from "promoted anyway because the
  # cell says it's allowed to fail" without reading manifest.json first.
  echo "NOTICE: promoting a KNOWN-FAILING recording ($NEW_PASS_RATE) — expected.jsonl" >&2
  echo "        declares known_failing:true, so a sub-100% candidate is committed" >&2
  echo "        deliberately, with its real (failing) pass rate stamped into manifest.json." >&2
elif [[ "$PROMOTE_RC" != "0" ]]; then
  echo "promote: failed to stage the recording into $REC_DIR" >&2
  exit 1
fi

# 4. Stamp the pass rate the validator reported. The manifest was written inside
#    the candidate (so a rejected recording leaves none); only the rate has to
#    wait for the verdict.
# The scratch file lives OUTSIDE the recording: on a jq failure `set -e` exits
# here with the recording already promoted, and a manifest.json.tmp inside
# recordings/<name>/ would be swept up by `record`'s next `git add <cell-dir>/`.
TMP_MANIFEST="$(mktemp -t irr-manifest.XXXXXX)"
if jq --arg r "$NEW_PASS_RATE" '.expected_pass_rate = $r' "$REC_DIR/manifest.json" > "$TMP_MANIFEST"; then
  mv "$TMP_MANIFEST" "$REC_DIR/manifest.json"
else
  rm -f "$TMP_MANIFEST"
  echo "WARNING: could not stamp expected_pass_rate into $REC_DIR/manifest.json" >&2
fi
echo "wrote recording $REC_DIR" >&2
echo "wrote $REC_DIR/manifest.json ($NEW_PASS_RATE)" >&2

if [[ "$EXECUTION_PROFILE" == "$PROFILE_DESKTOP_LOCAL" ]]; then
  EXECUTION_RESULTS_TMP="$(mktemp -t irr-desktop-results.XXXXXX)"
  RESULT_SCENARIO="$(shard_coverage_for_dir "$SCENARIO" "$AGENT")"
  if desktop_write_execution_results "$EXECUTION_RESULTS_TMP" "$RESULT_SCENARIO" "$REC_NAME" observed-passing; then
    mv "$EXECUTION_RESULTS_TMP" "$TARGET_DIR/execution-results.json"
  else
    rm -f "$EXECUTION_RESULTS_TMP"
    echo "promote: could not write Desktop execution-results.json" >&2
    exit 1
  fi
  echo "wrote $TARGET_DIR/execution-results.json" >&2
fi

# 5. metadata.json is NOT touched. The on-disk recordings/<name>/ tree is the
#    single source of truth: whether a cell is recorded, which recording is
#    newest, and where each file lives are all resolved from disk (the Go side
#    via validate.NewestRecordingDir / RecordingComplete). There is no artifacts
#    cache to repoint — that is what kept drifting from disk. The recording dir
#    written above (events/transcript/manifest, + the golden added next by
#    refresh-golden.sh) IS the record.

echo "promoted $REC_DIR" >&2
