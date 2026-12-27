#!/usr/bin/env bash
# drive-kiro-cli-interactive.sh — drive kiro-cli's TUI via tmux, executing a
# step-script. SCAFFOLDED from scripts/templates/drive-interactive.sh.tmpl
# (#496 RC2): a new adapter starts with EVERY standard step-type arm present
# (stubbed), not a 3-step stub — so the column driver-gap forecast tells you
# which primitives still need porting, and the matrix can't silently freeze a
# cell on a missing arm.
#
# Ported seams (this column's create-agent scaffold + the session-end record
# port): send / slash / wait_turn / sleep / keys work; exit_clean / sigkill /
# restart / resume are ported from drive-codex-interactive.sh (kiro mints its OWN
# session UUID per launch and is discovered via a MARKER, exactly like codex — so
# the codex slot model and these teardown/resume primitives transplant cleanly).
# resume relaunches `kiro-cli chat --trust-all-tools --resume-id <uuid>`, which
# re-opens the SAME <uuid>.jsonl and appends under a NEW PID (one session, two
# lifetimes — same as codex's `codex resume`). start_session / session (the
# concurrent multi-slot primitives) are ALSO ported from
# drive-codex-interactive.sh — kiro's per-slot MARKER + transcript_claimed model
# is byte-identical to codex's, so two concurrent same-cwd sessions each resolve
# to a distinct <uuid>.jsonl. interrupt is ALSO ported (#934, live-verified):
# kiro's TUI binds Escape to cancel the in-flight turn. reset_session sends
# `/chat new` (#935, live-verified on kiro-cli 2.6.0, 2026-07-11: mints a
# brand-new <uuid>.jsonl in the SAME process, the old file is never appended
# to again, and its .lock disappears immediately — unlike `/clear`, which
# only wipes context in the SAME file — see the scenario 1.5 assessment's
# "what would unblock this cell" note) — ported below as step_reset_session,
# mirroring drive-codex-interactive.sh's `/new` handling.
#
# IMPORTANT — how a stubbed arm is caught: every standard arm is PRESENT here
# (so recipe-lint's GRAMMAR check treats it as handled and will NOT report a
# driver_gap for it). The real backstop is the SEMANTIC lint: the DRIVE_ELICITS
# constant below lists ONLY the step types this driver actually elicits, and
# recipe-lint reads it straight from this file (#508 #4 — no separate manifest)
# and flags any recipe needing a stubbed-but-unlisted primitive as a
# semantic_gap (exit 4) BEFORE recording. Keep DRIVE_ELICITS accurate: add a
# primitive the moment you genuinely port its seam, not when you stub the arm.
#
# Standard step types (port each from the reference driver):
#   send / slash   — type text + Enter (slash is the same keystrokes)
#   wait_turn      — block until the agent finishes the turn (SEAM 2)
#   interrupt      — cancel the in-flight turn (Escape / Ctrl-C)
#   keys           — raw tmux key sequence (arrow-key pickers, etc.)
#   sleep          — pause N seconds
#   reset_session  — /chat new: same process, new session id (NOT /clear, which
#                    only wipes context in the same file — see header above)
#   restart        — end the session, start a FRESH one (new id, new cwd)
#   resume         — relaunch the SAME id+cwd (daemon sees one session, 2 PIDs)
#   sigkill        — kill -9 the active session's PID
#   exit_clean     — /quit graceful shutdown
#   start_session  — launch a concurrent session without tearing the first down
#   session        — switch the active slot (carried as {"session": N})
#
# ----------------------------------------------------------------------------
# NO HEADLESS PATH (deliberate)
#   kiro-cli DOES have a headless mode (`kiro-cli chat --no-interactive …`) but
#   it writes NO session file under ~/.kiro/sessions/cli/ — so headless runs are
#   invisible to the daemon and USELESS for recording (FINDINGS.md §7). Only the
#   TUI (`kiro-cli chat --trust-all-tools`) persists a transcript, so this
#   driver is TUI-only; there is no opencode-style headless escape hatch.
# ----------------------------------------------------------------------------
#
# Staging contract (identical across all drivers — do NOT change these names):
#   driver.log[.stdout|.stderr]  — captured CLI output
#   session.uuid / session.uuids — the session id(s) the daemon will key on
#   transcript.path / transcript.paths — absolute path(s) to the transcript(s)
#
# Usage:
#   drive-kiro-cli-interactive.sh <staging-dir> <session-uuid> \
#       <timeout-seconds> <settings-path> <script-json>

set -euo pipefail

if [[ $# -ne 5 ]]; then
  echo "usage: drive-kiro-cli-interactive.sh <staging> <uuid> <timeout-s> <settings-path> <script-json>" >&2
  exit 2
fi

STAGING="$1"
# $2 (preferred-uuid) is accepted for ABI parity with the other interactive
# drivers; kiro-cli assigns its own UUID per launch, so it is unused here.
TIMEOUT_S="$3"
# $4 (settings-path) carries the scenario's settings blob. kiro-cli reads no
# --settings flag, but two knobs are honored: `trust_all_tools` (default true)
# and `model` (default empty = kiro's auto routing). When a cell sets
# trust_all_tools false, boot_session launches plain `kiro-cli chat` (no
# --trust-all-tools) so a mutating tool call raises the write-approval picker —
# the auto-classified-permission cell needs this to observe the permission gate.
# When a cell sets model, boot_session appends `--model <m>` so the sidecar's
# rts_model_state carries the pinned name from turn 1 — model-identification
# (5.2) needs a non-default pin (#599).
SETTINGS_PATH="$4"
SCRIPT_JSON="$5"

# TRUST_ALL defaults to true (every other kiro cell relies on persisted
# trust-all consent so no per-tool picker stalls the run); a cell opts out with
# settings.trust_all_tools=false to make the approval picker appear.
TRUST_ALL=true
# NB: test `== false` directly — do NOT `jq -r '.trust_all_tools // "true"'`.
# jq's `//` treats a literal `false` as empty and falls through to the default,
# so an explicit `trust_all_tools:false` would be silently coerced back to true
# and the launch would (wrongly) pass --trust-all-tools, suppressing the picker
# this cell needs. `jq -e '.x == false'` is true ONLY for an explicit false.
if [[ -f "$SETTINGS_PATH" ]] && jq -e '.trust_all_tools == false' "$SETTINGS_PATH" >/dev/null 2>&1; then
  TRUST_ALL=false
fi

# MODEL pins `--model <m>` at launch when the cell's settings name one
# (kiro-cli chat --list-models shows valid ids, e.g. claude-haiku-4.5).
MODEL=""
if [[ -f "$SETTINGS_PATH" ]]; then
  MODEL="$(jq -r '.model // empty' "$SETTINGS_PATH" 2>/dev/null)"
fi

mkdir -p "$STAGING"
DRIVER_LOG="$STAGING/driver.log"

# kiro-cli mints its OWN session UUID per `chat` launch and writes
# <kiro home>/sessions/cli/<uuid>.jsonl. We discover it as the newest .jsonl
# whose mtime is after the slot's MARKER; the session id is the filename stem
# (the daemon keys on it and it is the `--resume-id` arg).
#
# KIRO_HOME, not $HOME: kiro-cli relocates its entire home from that variable
# (docs: "global agents, prompts, skills, steering, settings, and sessions"),
# and so does the daemon — kirocli/adapter.go's sessionsDir and
# hookinstaller.go's kiroHome both go through agentpaths.FromEnv. The recording
# rig exports it before the daemon spawns (tools/onboarding-factory/scripts/
# lib/agent-home.sh, opt-in), so a driver that kept resolving $HOME/.kiro would
# make the two watch and write different homes.
#
# Absolute-only, mirroring drive-codex-interactive.sh and agentpaths.FromEnv
# itself: a `${KIRO_HOME:-…}` default would accept a relative value the daemon
# silently ignores in favour of $HOME/.kiro, i.e. the same disagreement.
KIRO_HOME_RESOLVED="$HOME/.kiro"
if [[ -n "${KIRO_HOME:-}" ]]; then
  if [[ "$KIRO_HOME" != /* ]]; then
    echo "[driver] KIRO_HOME must be absolute — the daemon's agentpaths.FromEnv" >&2
    echo "[driver] ignores a relative value and falls back to \$HOME/.kiro, so the" >&2
    echo "[driver] daemon and kiro-cli would use two different homes." >&2
    echo "[driver] Got: '$KIRO_HOME'" >&2
    # A bare exit, not EXIT_REASON: this runs before $NONZERO_2 is declared and
    # before `trap cleanup EXIT` is armed, so there is no exit-reason file to
    # write and referencing the constant here would die on set -u instead of
    # printing the diagnosis above.
    exit 1
  fi
  KIRO_HOME_RESOLVED="$KIRO_HOME"
fi
KIRO_SESSIONS_DIR="$KIRO_HOME_RESOLVED/sessions/cli"
mkdir -p "$KIRO_SESSIONS_DIR"
echo "[driver] kiro home: $KIRO_HOME_RESOLVED" >&2

# Per-run CWD so each launch has its own cwd, isolating the cwd-based PID match.
# run-cell.sh's cross-adapter mode overrides this via $IRRLICHT_ONBOARD_CWD so a
# second, different adapter can share the SAME workspace.
RUN_CWD="${IRRLICHT_ONBOARD_CWD:-$STAGING/cwd}"
mkdir -p "$RUN_CWD"
RUN_CWD="$(cd "$RUN_CWD" && pwd -P)"   # canonicalize (resolve symlinks) for the daemon's cwd match

DEADLINE=$(( $(date +%s) + TIMEOUT_S ))
EXIT_REASON="ok"
# Raised to 1 by the epilogue, immediately before the final exit. cleanup() reads
# it to tell a run that FINISHED (EXIT_REASON is its verdict) apart from a `set
# -e` abort that never formed one (#1825) — see cleanup().
REACHED_EPILOGUE=0
# Shared exit-reason literal for a bad launch/dispatch error (S1192: defined
# once here, referenced at every site below instead of repeating the string).
NONZERO_2='nonzero(2)'

# Active-session view — the step functions read/write these. They are a cache of
# the active slot's state, kept in sync via save_active / load_slot. TRANSCRIPT
# is the absolute <uuid>.jsonl path; UUID is the bare session id (filename stem,
# the `--resume-id` arg); SESSION is the tmux session name; MARKER gates
# transcript discovery for this slot (resolve_transcript only considers session
# files NEWER than it).
SESSION=""
TRANSCRIPT=""
UUID=""
EXPECTED_TURNS=0
MARKER=""

# Per-slot state (1-based; index 0 unused). Each slot is one session lifetime.
# SES_OWNED[i]=1 while this driver still owns (has not retired) the slot's tmux
# session.
SES_SESSION=()
SES_TRANSCRIPT=()
SES_UUID=()
SES_EXPECTED=()
SES_MARKER=()
SES_CWD=()
SES_OWNED=()
N_SLOTS=0
ACTIVE=0

# Slot bookkeeping (daemon_sid / save_active / load_slot / alloc_slot) is the
# shared model in _lib/drive/slots.sh — codex/pi share it byte-for-byte; kiro
# discovers its session id exactly the same way (own UUID, MARKER-gated newest
# .jsonl), so it sources the same lib (#508 #3). The per-slot marker filename is
# set via DRIVE_MARKER_PREFIX.
_DRIVE_LIB="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../_lib/drive" && pwd)"
# shellcheck disable=SC2034  # read by the sourced replaydata/_lib/drive/slots.sh:56 (alloc_slot)
DRIVE_MARKER_PREFIX="$STAGING/.kiro-launch-marker"
# shellcheck source=../../_lib/drive/slots.sh
source "$_DRIVE_LIB/slots.sh"
# shellcheck source=../../_lib/drive/contracts.sh
source "$_DRIVE_LIB/contracts.sh"
# shellcheck source=../../_lib/drive/teardown.sh
source "$_DRIVE_LIB/teardown.sh"
# shellcheck source=../../_lib/drive/steps.sh
source "$_DRIVE_LIB/steps.sh"

# recipe-lint contract (#508 #4): the step types this driver genuinely ELICITS,
# read directly by recipe-lint (no separate manifest). A stubbed `not_implemented`
# arm must NOT be listed, so recipe-lint flags a recipe needing it as a
# semantic_gap before recording. kiro-cli is TUI-first: `kiro-cli chat
# --trust-all-tools` is the ONLY mode that persists a session file under
# ~/.kiro/sessions/cli/. Headless `--no-interactive` writes NO session file, so
# it is invisible to the daemon and MUST NOT be used for recording (FINDINGS.md
# §7). slash commands reach the live TUI directly (a bare send "/cmd" is NOT
# stored as literal text), so DRIVE_SLASH_REQUIRES_STEP_TYPE stays false.
# shellcheck disable=SC2034  # scraped from this file's SOURCE by tools/onboarding-factory/scripts/lib/recipe-lint.sh:97 (sed), never expanded in shell
DRIVE_ELICITS="send slash wait_turn sleep keys rewind_fork interrupt restart resume reset_session sigkill exit_clean start_session session"
# shellcheck disable=SC2034  # scraped from this file's SOURCE by tools/onboarding-factory/scripts/lib/recipe-lint.sh:113 (sed), never expanded in shell
DRIVE_SLASH_REQUIRES_STEP_TYPE=false

remaining_seconds() { local now; now=$(date +%s); (( now >= DEADLINE )) && echo 0 || echo $((DEADLINE - now)); }

not_implemented() { # <step-type>
  local step_type="$1"
  echo "[driver] STUB: step type '$step_type' not yet ported for kiro-cli — see scripts/templates/drive-interactive.sh.tmpl and drive-codex-interactive.sh" >&2
  EXIT_REASON="nonzero(3)"
  return 3
}

# Always honor the staging contract: write driver.exit-reason on ANY exit
# (including a `set -e` abort mid-launch) and tear down EVERY tmux session this
# run allocated. Set EXIT_REASON before a failing `exit` so the reason is
# accurate.
#
# Gated on session-name PRESENCE, never on SES_OWNED (#1825). This trap used to
# gate on the same optimistic flag as the end-of-run loop below, so kiro-cli had
# two teardown nets and BOTH were switched off by whichever step wrongly cleared
# it — the leak claudecode shipped. Nothing re-derives SES_OWNED from `tmux
# has-session`. kill-session on an already-dead name (including the name a
# reset_session slot shares with its successor) is a harmless no-op, which is
# exactly why presence is the right gate. Same shape as
# scripts/templates/drive-interactive.sh.tmpl:147-154.
# BEGIN cleanup
cleanup() {
  local i
  for (( i = 1; i <= N_SLOTS; i++ )); do
    [[ -n "${SES_SESSION[$i]:-}" ]] && tmux kill-session -t "${SES_SESSION[$i]}" 2>/dev/null || true
  done
  # An abort that never reached the epilogue never formed a verdict, so
  # EXIT_REASON is still its initial "ok". Writing that would report SUCCESS for
  # a failed run — the exact shape #1825 exists to stop — so record the
  # driver-fault reason instead. A verdict already formed (timeout, …) stands.
  if [[ "$REACHED_EPILOGUE" != "1" && "$EXIT_REASON" == "ok" ]]; then
    EXIT_REASON="$NONZERO_2"
    echo "[driver] aborted before the epilogue — recording exit reason $EXIT_REASON, not ok" >&2
  fi
  echo "$EXIT_REASON" > "$STAGING/driver.exit-reason"
}
# END cleanup
trap cleanup EXIT

# --- AGENT-SPECIFIC SEAM 1: launch the REPL under tmux -----------------------
# Launch `kiro-cli chat --trust-all-tools` (the TUI; --trust-all-tools assumes
# the persisted trust-all consent so no per-tool picker stalls the run) in the
# active slot's tmux session + cwd. The slot's MARKER (touched by alloc_slot)
# gates transcript discovery: kiro creates <uuid>.jsonl only after the first
# prompt, so resolve_transcript picks the newest session file with mtime >
# MARKER. Wait for the idle input line so keystrokes aren't swallowed during TUI
# boot.
boot_session() {
  # Optional $1 = a resume-id. When set, the launch becomes
  # `kiro-cli chat --trust-all-tools --resume-id <uuid>`, which re-opens the
  # SAME ~/.kiro/sessions/cli/<uuid>.jsonl and APPENDS to it under a NEW PID
  # (verified live) — that is the resume seam (step_resume). A bare boot
  # (restart / first launch) passes nothing and kiro mints a fresh UUID.
  local resume_id="${1:-}"
  local sess="$SESSION" cwd="${SES_CWD[$ACTIVE]}"
  local slot_stdout="$DRIVER_LOG.stdout.$ACTIVE"
  : > "$slot_stdout"
  command -v tmux >/dev/null 2>&1 || { echo "[driver] tmux required" >&2; EXIT_REASON="$NONZERO_2"; exit 1; }
  mkdir -p "$cwd"
  tmux kill-session -t "$sess" 2>/dev/null || true
  # The marker's mtime is the discovery floor; with 1s mtime granularity, sleep
  # 1 AFTER touching it (alloc_slot already touched it) so a session file
  # written in the same second still sorts after the floor.
  sleep 1
  local launch="kiro-cli chat"
  $TRUST_ALL && launch="$launch --trust-all-tools"
  [[ -n "$MODEL" ]] && launch="$launch --model $MODEL"
  [[ -n "$resume_id" ]] && launch="$launch --resume-id $resume_id"
  # `|| { … exit … }` keeps a launch failure from aborting under set -e WITHOUT
  # an accurate exit-reason — the cleanup trap then records nonzero(2).
  # Prefix with `env KIRO_HOME=…`, exactly as drive-codex-interactive.sh does
  # for CODEX_HOME: the pane's command is spawned by the tmux SERVER, which on
  # a dev machine essentially always pre-dates this driver and was started
  # without KIRO_HOME — so the export the rig performed does NOT reach it.
  # Measured on a private `-L` socket: against a server started without the
  # variable, a pane created by a shell that exported it reads <UNSET>, and the
  # same server with this prefix reads the value. Without the prefix the daemon
  # would watch the isolated home while kiro-cli wrote to the real one, and the
  # fixture would come back empty with nothing saying why.
  #
  # IRRLICHT_BIND_ADDR rides along for a DIFFERENT reason, and it is the reason
  # kiro-cli had zero hook-bearing recordings. kiro-cli's hooks are BEACON
  # delivered (core/pkg/hookbeacon): the entry written into the agent config
  # carries no address at all, just `irrlichd hook-post kiro-cli`, and the
  # beacon resolves where to POST at fire time from its own environment —
  # IRRLICHT_BIND_ADDR, then the addr file under IRRLICHT_HOME
  # (core/pkg/daemonaddr resolveClient). The beacon is a child of kiro-cli,
  # which is this pane, so a pane carrying neither variable reads the
  # PRODUCTION addr file and posts every hook to the daemon on 7837. The
  # recording daemon then sees nothing, and the fixture reads as an adapter
  # that cannot report state rather than as a misrouted hook. Empty is the same
  # as unset for the beacon (resolveClient's fixedPortOf("") does not match),
  # so passing it unconditionally is safe when the rig did not set it.
  tmux new-session -d -s "$sess" -x 200 -y 50 -c "$cwd" \
    env "KIRO_HOME=$KIRO_HOME_RESOLVED" "IRRLICHT_BIND_ADDR=${IRRLICHT_BIND_ADDR:-}" sh -c "$launch" \
    >>"$DRIVER_LOG.stdout" 2>>"$DRIVER_LOG.stderr" \
    || { echo "[driver] failed to launch kiro-cli under tmux" >&2; EXIT_REASON="$NONZERO_2"; exit 1; }
  tmux pipe-pane -t "$sess" -o "cat >> '$slot_stdout'"
  echo "[driver] tmux started: $sess (slot=$ACTIVE, cwd=$cwd)" >&2
  # Wait for the idle input line ("ask a question or describe a task") so the
  # TUI is ready to accept keystrokes before the first send.
  local waited=0
  while (( waited < 60 )); do
    if grep -q 'ask a question or describe a task' <<<"$(tmux capture-pane -t "$sess" -p -S -40 2>/dev/null)"; then
      break
    fi
    sleep 0.5; waited=$((waited + 1))
  done
  sleep 1  # extra grace for the prompt to settle
}

# resolve_transcript binds TRANSCRIPT + UUID to this slot's session file: the
# newest ~/.kiro/sessions/cli/<uuid>.jsonl with mtime newer than this slot's
# MARKER. kiro writes it lazily (only after the first prompt), so this is called
# from wait_turn (after a send) and polls briefly. The session id is the
# filename stem — the daemon keys on it and it is the `--resume-id` arg.
#
# <allow-empty> (default unset = require content, via `-s`): a fresh
# ~/.kiro/sessions/cli/<uuid>.jsonl is created EMPTY the instant a new
# session starts (both the initial boot and `/chat new`'s rotation) and only
# gains content once a turn actually completes. wait_turn needs `-s` (an
# empty file has nothing to count a turn from); step_reset_session's own
# rotation check does NOT — it only wants to confirm the new file exists
# before the caller moves on, so it passes "1" to skip the size check.
resolve_transcript() { # [allow-empty]
  [[ -n "$TRANSCRIPT" ]] && return 0
  local allow_empty="${1:-}"
  local f line
  for _ in $(seq 1 60); do
    # newest .jsonl with mtime > this slot's MARKER. `find -newer` filters by the
    # floor; the per-line loop chooses the newest (avoids xargs -r, unportable on
    # BSD, and the empty-input → list-cwd footgun of a bare `ls -t`).
    f=""
    while IFS= read -r line; do
      [[ -z "$line" ]] && continue
      transcript_claimed "$line" && continue
      if [[ -z "$f" || "$line" -nt "$f" ]]; then f="$line"; fi
    done < <(find "$KIRO_SESSIONS_DIR" -maxdepth 1 -type f -name '*.jsonl' \
                  -newer "$MARKER" 2>/dev/null)
    if [[ -n "$f" ]] && { [[ -n "$allow_empty" ]] || [[ -s "$f" ]]; }; then
      TRANSCRIPT="$f"
      UUID="$(basename "$f" .jsonl)"
      echo "[driver] resolve_transcript[s$ACTIVE]: $TRANSCRIPT (uuid=$UUID)" >&2
      return 0
    fi
    sleep 0.5
  done
  return 1
}

# transcript_claimed reports whether an absolute transcript path is already bound
# to a DIFFERENT slot, so a later slot's discovery never re-binds an earlier
# slot's <uuid>.jsonl when per-slot markers collide at 1s mtime granularity.
transcript_claimed() {
  local p="$1" i
  for (( i = 1; i <= N_SLOTS; i++ )); do
    [[ $i -eq $ACTIVE ]] && continue
    [[ "${SES_TRANSCRIPT[$i]}" == "$p" ]] && return 0
  done
  return 1
}

# turn_count counts COMPLETED turns: AssistantMessage lines whose data.content[]
# has NO toolUse block (text-only). Mirrors kirocli/parser.go — a text-only
# AssistantMessage is turn_done; mid-turn AssistantMessages carry toolUse blocks
# and are NOT counted. (FINDINGS.md §5.)
# turn_count lives in a sibling lib so it can be unit-tested without executing
# this driver (#1333 / B4). See replaydata/_lib/drive/turn-count_test.sh.
# shellcheck source=turn-count.sh
source "$(dirname "${BASH_SOURCE[0]}")/turn-count.sh"

# --- AGENT-SPECIFIC SEAM 2: detect a completed turn --------------------------
# Transcript-based: block until turn_count reaches EXPECTED_TURNS (one text-only
# AssistantMessage per completed user turn). Returns 0 on a new completed turn,
# 1 on readiness/turn timeout.
wait_turn() {
  resolve_transcript || {
    echo "[driver] wait_turn[s$ACTIVE]: kiro never created a session file under $KIRO_SESSIONS_DIR" >&2
    EXIT_REASON="readiness_timeout"
    return 1
  }
  local now=0
  while (( $(remaining_seconds) > 0 )); do
    now=$(turn_count)
    if (( now >= EXPECTED_TURNS )); then
      echo "[driver] wait_turn[s$ACTIVE]: count=$now (expected >= $EXPECTED_TURNS)" >&2
      return 0
    fi
    sleep 1
  done
  echo "[driver] wait_turn[s$ACTIVE]: timeout (count=$now, expected >= $EXPECTED_TURNS)" >&2
  EXIT_REASON="timeout"
  return 1
}

# --- AGENT-SPECIFIC SEAM 3: send text -----------------------------------------
# Type text + Enter into the live TUI. A brief pause lets the input handler
# render the typed text before Enter lands (otherwise Enter can race the render
# and be dropped). Each send bumps EXPECTED_TURNS so wait_turn knows how many
# text-only AssistantMessages to expect.
send_text() { # <text>
  local text="$1"
  tmux send-keys -t "$SESSION" -l -- "$text"
  sleep 0.3
  tmux send-keys -t "$SESSION" Enter
  EXPECTED_TURNS=$((EXPECTED_TURNS + 1))
  echo "[driver] send[s$ACTIVE]: ${1:0:60} (expecting turn $EXPECTED_TURNS)" >&2
}

# A synchronous (no-LLM) slash command — /help, /session-id — renders in the TUI
# but appends NO text-only AssistantMessage to the .jsonl, so the transcript-based
# turn_count never increments for it. Deliver the keystrokes exactly like a send,
# but do NOT bump EXPECTED_TURNS (otherwise a later wait_turn waits for a turn that
# can never materialize and times out). See synchronous-slash-command recipe.
#
# kiro-cli 2.5.x: some slashes (/help) open a MODAL overlay ("ESC to close") that
# captures all subsequent input until dismissed — a following send would vanish
# into the overlay's scroll handler. Send a trailing ESC to dismiss any overlay
# so the next prompt reaches the REPL. ESC on a non-overlay slash (/session-id)
# is a harmless no-op (verified live: the prompt stays usable).
send_slash() { # <text>
  local text="$1"
  tmux send-keys -t "$SESSION" -l -- "$text"
  sleep 0.3
  tmux send-keys -t "$SESSION" Enter
  sleep 1.5
  tmux send-keys -t "$SESSION" Escape
  echo "[driver] slash[s$ACTIVE]: ${1:0:60} (no turn expected, overlay dismissed)" >&2
}

# A raw tmux key sequence (NOT literal text): each space-separated token is one
# tmux key event (`!`, `e`, `Space`, `Enter`, `Up`, `Escape`, …), so no `-l`
# flag and NO implicit Enter is appended — the recipe spells out its own Enter.
# Used to drive a `!command` shell escape (`! e c h o Space h e l l o Enter`):
# kiro runs it as a LOCAL shell command with no LLM round-trip, so it appends no
# text-only AssistantMessage and the transcript turn_count never increments.
# Therefore keys does NOT bump EXPECTED_TURNS (a later wait_turn must not wait on
# a turn the escape can never produce — same reasoning as send_slash). Mirrors
# step_keys in drive-claudecode-interactive.sh.
send_keys() { # <key-token-list>
  local keys="$1"
  # shellcheck disable=SC2086  # intentional word-splitting of the key list
  tmux send-keys -t "$SESSION" $keys
  echo "[driver] keys[s$ACTIVE]: $keys (no turn expected)" >&2
  sleep 0.3
}

# /rewind forks the active conversation into a new session while keeping the
# same terminal process and cwd. The new sidecar names the original session in
# top-level parent_session_id; record both transcripts so curation retains the
# original's removal and the fork's post-rewind turn.
step_rewind_fork() {
  local parent_uuid="$UUID" parent_transcript="$TRANSCRIPT" child_sidecar="" child_uuid="" fork_ready=false
  [[ -n "$parent_uuid" && -n "$parent_transcript" ]] || {
    echo "[driver] rewind_fork[s$ACTIVE]: no resolved parent session" >&2
    EXIT_REASON="$NONZERO_2"
    return 1
  }

  for _ in $(seq 1 60); do
    for child_sidecar in "$KIRO_SESSIONS_DIR"/*.json; do
      [[ -f "$child_sidecar" ]] || continue
      child_uuid="$(basename "$child_sidecar" .json)"
      [[ "$child_uuid" == "$parent_uuid" ]] && continue
      jq -e --arg parent "$parent_uuid" '.parent_session_id == $parent' "$child_sidecar" >/dev/null 2>&1 || continue
      [[ -s "$KIRO_SESSIONS_DIR/$child_uuid.jsonl" ]] || continue

      save_active
      N_SLOTS=$((N_SLOTS + 1))
      SES_SESSION[$N_SLOTS]="$SESSION"
      SES_TRANSCRIPT[$N_SLOTS]="$KIRO_SESSIONS_DIR/$child_uuid.jsonl"
      SES_UUID[$N_SLOTS]="$child_uuid"
      # shellcheck disable=SC2034  # driver-owned slot array; the sourced replaydata/_lib/drive/slots.sh reads it (save_active/load_slot/alloc_slot)
      SES_EXPECTED[$N_SLOTS]=0
      # shellcheck disable=SC2034  # driver-owned slot array; the sourced replaydata/_lib/drive/slots.sh reads it (save_active/load_slot/alloc_slot)
      SES_MARKER[$N_SLOTS]="$MARKER"
      SES_CWD[$N_SLOTS]="${SES_CWD[$ACTIVE]}"
      SES_OWNED[$N_SLOTS]=1
      ACTIVE=$N_SLOTS
      TRANSCRIPT="${SES_TRANSCRIPT[$ACTIVE]}"
      UUID="$child_uuid"
      EXPECTED_TURNS=0
      # The sidecar appears before the TUI finishes loading the fork. Do not
      # deliver the next recipe prompt into that transition screen.
      for _ in $(seq 1 60); do
        if grep -q 'ask a question or describe a task' <<<"$(tmux capture-pane -t "$SESSION" -p -S -20 2>/dev/null)"; then
          sleep 1
          fork_ready=true
          break
        fi
        sleep 0.5
      done
      if [[ "$fork_ready" != true ]]; then
        echo "[driver] rewind_fork[s$ACTIVE]: forked TUI did not become ready" >&2
        EXIT_REASON="readiness_timeout"
        return 1
      fi
      echo "[driver] rewind_fork: parent=$parent_uuid child=$child_uuid (slot=$ACTIVE)" >&2
      return 0
    done
    sleep 0.5
  done

  echo "[driver] rewind_fork[s$ACTIVE]: no forked session with parent_session_id=$parent_uuid" >&2
  EXIT_REASON="readiness_timeout"
  return 1
}

# --- AGENT-SPECIFIC SEAM: interrupt — cancel the in-flight turn (Escape) -----
# kiro-cli's TUI binds Escape to "cancel the in-flight turn" (its footer reads
# "Thinking... (esc to cancel)" while a turn is running). Live-verified
# (#934): sending Escape mid-turn — whether still in the pre-stream "Thinking"
# phase or after tokens have started streaming — always lands a SYNTHETIC
# text-only AssistantMessage whose content is literally "Response was
# interrupted by the user", with no toolUse block. turn_count's filter
# (mirrors kirocli/parser.go's turn_done rule: text-only AssistantMessage)
# counts this exactly like a normal completed turn. So — unlike
# claudecode/codex/pi, whose cancelled turn leaves no matching terminal
# marker — EXPECTED_TURNS is NOT decremented here: the interrupt itself
# satisfies the turn the preceding send was expecting.
step_interrupt() {
  tmux send-keys -t "$SESSION" Escape
  echo "[driver] interrupt[s$ACTIVE]: sent Escape (still expecting turn $EXPECTED_TURNS)" >&2
  sleep 1
}

# --- TEARDOWN SEAM A: exit_clean ---------------------------------------------
# kiro-cli's `/quit` (alias `/exit`) ends the chat cleanly: kiro prints
# "Session ended.", removes the <uuid>.lock live-session marker, and the
# `kiro-cli` parent process exits, so the daemon's process scanner stops
# matching it and emits process_exited (FINDINGS.md §8; LIVE-verified: /quit
# removed the session row). Send /quit exactly like a slash command (text +
# Enter), then give kiro time to flush its final transcript lines and tear down
# before the next step. Unlike claudecode/codex (Ctrl-D), kiro binds the exit to
# the /quit command, not to Ctrl-D — though Ctrl-D also works.
#
# Guard: refuse a slot already marked retired (SES_OWNED=0). reset_session
# reuses the SAME tmux/process for its new slot, so an already-retired slot
# number can alias the tmux pane a DIFFERENT, still-live slot now owns — a
# recipe mistakenly re-targeting the old slot number for teardown must not
# be allowed to /quit the live post-reset session out from under it.
step_exit_clean() {
  if [[ "${SES_OWNED[$ACTIVE]:-0}" != "1" ]]; then
    echo "[driver] exit_clean[s$ACTIVE]: slot already retired -- refusing (its tmux/process may be owned by another live slot)" >&2
    return 0
  fi
  resolve_transcript || true
  tmux send-keys -t "$SESSION" -l -- "/quit"
  sleep 0.3
  tmux send-keys -t "$SESSION" Enter
  # STRICT poll (#1825): the old best-effort wait_tmux_session_gone returns 0
  # even when the cap expires with the session still up, and SES_OWNED=0 was set
  # regardless — so a /quit that stopped working would read exactly like one
  # that worked, and the run would still report exit-reason=ok.
  # Cap: DRIVE_EXIT_CLEAN_CAP_S (_lib/drive/teardown.sh). This site passed 2s
  # until the #1825 review. That 2 was the pre-#1018 SETTLE budget, where
  # overrunning was free; the strict poll turned the same number into a hard
  # deadline that SIGHUPs the pane mid-flush and fails the run. It is now the
  # fleet-uniform generous bound, and that constant carries how the number was
  # arrived at: it is a bound, not a measurement.
  if require_tmux_session_gone "$SESSION" "$DRIVE_EXIT_CLEAN_CAP_S"; then
    SES_OWNED[$ACTIVE]=0
    echo "[driver] exit_clean[s$ACTIVE]: sent /quit to $SESSION (uuid=$UUID, session gone)" >&2
  else
    echo "[driver] exit_clean[s$ACTIVE]: FAILED — $SESSION still alive ${DRIVE_EXIT_CLEAN_CAP_S}s after /quit;" \
         "killing it explicitly. kiro-cli did NOT shut down gracefully, so this" \
         "recording has no real clean-exit process_exited." >&2
    tmux kill-session -t "$SESSION" 2>/dev/null || true
    SES_OWNED[$ACTIVE]=0
    EXIT_REASON="$NONZERO_2"
  fi
}

# --- TEARDOWN SEAM B: sigkill ------------------------------------------------
# kill -9 the active slot's kiro-cli parent — abrupt teardown with no flush (the
# SIGKILL counterpart to exit_clean's graceful /quit). Target exactly the
# process the daemon tracks: the daemon discovers the PID by matching a
# `kiro-cli` process whose OS cwd equals the session cwd (kirocli/pid.go →
# DiscoverPIDByCWD; kiro does NOT hold the .jsonl open, so transcript-writer
# discovery is impossible). Mirror that lookup here so the SIGKILL lands on the
# daemon's PID and process_exited fires.
#
# SAFETY: `pgrep -x kiro-cli` exact-matches ONLY the bare `kiro-cli` parent — it
# never matches the always-running `kiro_cli_desktop` companion (different comm).
# We then narrow to THIS slot's cwd via lsof, so a concurrent kiro-cli in a
# different cwd (another recording, a user REPL) is never touched.
#
# Guard: refuse a slot already marked retired (SES_OWNED=0) — see the
# identical guard + rationale on step_exit_clean above (reset_session aliases
# an old slot number to a live slot's tmux/process).
step_sigkill() {
  if [[ "${SES_OWNED[$ACTIVE]:-0}" != "1" ]]; then
    echo "[driver] sigkill[s$ACTIVE]: slot already retired -- refusing (its tmux/process may be owned by another live slot)" >&2
    return 0
  fi
  # NB: separate `local` statements — `local a=… b=$a` reads $a before it is set
  # under `set -u` (bash evaluates the RHS of a same-line second var against the
  # PRIOR scope), which trips "unbound variable".
  local slot_cwd="${SES_CWD[$ACTIVE]}"
  local resolved="$slot_cwd"
  # Canonicalize the cwd the way the daemon does (it EvalSymlinks before the
  # equality check), so a symlinked $HOME still matches lsof's resolved cwd.
  if command -v python3 >/dev/null 2>&1; then
    resolved="$(python3 -c 'import os,sys;print(os.path.realpath(sys.argv[1]))' "$slot_cwd" 2>/dev/null || echo "$slot_cwd")"
  fi
  local pid="" cand cwd
  for cand in $(pgrep -x kiro-cli 2>/dev/null); do
    # lsof's cwd (FD "cwd") is the OS-canonical working directory — compare it to
    # both the raw and the realpath-resolved slot cwd.
    cwd="$(lsof -a -p "$cand" -d cwd -Fn 2>/dev/null | sed -n 's/^n//p' | head -1)"
    if [[ -n "$cwd" && ( "$cwd" == "$slot_cwd" || "$cwd" == "$resolved" ) ]]; then
      pid="$cand"
      break
    fi
  done
  # Leave the dead tmux pane for teardown — the kill alone produces
  # process_exited.
  if [[ -n "$pid" ]]; then
    echo "[driver] sigkill[s$ACTIVE]: killed PID $pid (uuid=$UUID, cwd=$slot_cwd)" >&2
  else
    echo "[driver] sigkill[s$ACTIVE]: no kiro-cli PID found for cwd=$slot_cwd (uuid=$UUID)" >&2
  fi
  sigkill_and_wait "$pid" 1
  SES_OWNED[$ACTIVE]=0
}

# --- TEARDOWN SEAM C: restart ------------------------------------------------
# End the active session and start a FRESH kiro-cli (new launch → new UUID, new
# cwd). Mirrors drive-codex-interactive.sh's restart: used between session-end
# variants so each lands as its own session row, separated by a grey gap where
# no session is alive between variants. By the time restart runs the active
# process is usually already gone (an exit_clean or sigkill preceded it); retire
# the slot regardless but keep it in the list so the epilogue flushes its
# session id. A fresh cwd gives each variant an unambiguous cwd-based PID match
# (kiro-cli launches with persisted --trust-all-tools consent, so a fresh cwd
# never stalls on a trust picker — caveat in the cell spec).
step_restart() {
  resolve_transcript || true
  save_active
  SES_OWNED[$ACTIVE]=0
  tmux kill-session -t "$SESSION" 2>/dev/null || true
  sleep 1
  local idx=$(( N_SLOTS + 1 ))
  alloc_slot "kiro-clidrv-$$-$(date +%s)-${idx}" "${RUN_CWD}-${idx}"
  echo "[driver] restart: new session slot #${ACTIVE} (cwd=${RUN_CWD}-${idx})" >&2
  boot_session
}

# --- TEARDOWN SEAM D: resume -------------------------------------------------
# Relaunch the SAME session id in the SAME cwd under a NEW process lifetime.
# Mirrors step_resume in drive-codex-interactive.sh: kiro appends to the SAME
# ~/.kiro/sessions/cli/<uuid>.jsonl across both lifetimes (verified live:
# `kiro-cli chat --trust-all-tools --resume-id <uuid>` re-opens the same .jsonl,
# new PID), so this is ONE session (one slot) with two process lifetimes —
# TRANSCRIPT/UUID/MARKER stay unchanged and we do NOT allocate a new slot (that
# would double-list the session and double-concat the transcript at curate
# time). Only the tmux session name rotates.
#
# The active process is usually already gone here (an exit_clean preceded it,
# and the recipe sleeps >10s so the daemon's deletedCooldown elapses before the
# same UUID re-creates the row). If it is somehow still alive, end it cleanly
# first so the resumed PID is the only kiro-cli holding this UUID's cwd.
step_resume() {
  resolve_transcript || true
  local resume_uuid="$UUID"
  local saved_transcript="$TRANSCRIPT"

  if [[ "${SES_OWNED[$ACTIVE]:-0}" == "1" ]]; then
    tmux send-keys -t "$SESSION" -l -- "/quit"
    sleep 0.3
    tmux send-keys -t "$SESSION" Enter
    wait_tmux_session_gone "$SESSION" 2
  fi
  tmux kill-session -t "$SESSION" 2>/dev/null || true
  sleep 1

  # Rotate ONLY the tmux session name; keep the slot's cwd/uuid/transcript so
  # the relaunch resumes the same id and resolve_transcript is not re-run
  # (re-finding could race the new PID before it re-opens the .jsonl).
  SESSION="kiro-clidrv-$$-$(date +%s)-r${ACTIVE}"
  SES_SESSION[$ACTIVE]="$SESSION"
  SES_OWNED[$ACTIVE]=1

  if [[ -n "$resume_uuid" ]]; then
    echo "[driver] resume[s$ACTIVE]: relaunch kiro-cli --resume-id $resume_uuid (same .jsonl=$saved_transcript)" >&2
    boot_session "$resume_uuid"
  else
    echo "[driver] resume[s$ACTIVE]: UUID unknown — cannot resume; aborting" >&2
    EXIT_REASON="nonzero(3)"
    SES_OWNED[$ACTIVE]=0
    return 3
  fi
}

# --- TEARDOWN SEAM E: reset_session -------------------------------------------
# `/chat new` abandons the current conversation and starts a fresh one IN THE
# SAME process: kiro mints a new session id and materializes a NEW
# ~/.kiro/sessions/cli/<uuid>.jsonl; the old file stops being appended and its
# .lock is removed immediately (live-verified on kiro-cli 2.6.0, 2026-07-11).
# This is `/chat new`, NOT `/clear` — `/clear` only wipes context inside the
# SAME .jsonl (same uuid, a single appended Clear event, no rotation), which is
# why the scenario 1.5 assessment previously found no in-REPL reset available;
# `/chat new`'s on-disk behavior was the one piece left unverified there.
#
# Mirrors drive-codex-interactive.sh's swap_after_slash, with two timing
# details reversed because kiro's rotation is NOT lazy like codex's `/new`
# (which only materializes a rollout on the NEXT prompt):
#
#   1. Marker BEFORE send, not after. codex/gemini touch the new slot's
#      marker AFTER sending their reset slash, because their new
#      rollout/chats-file doesn't exist yet at that point (lazy). kiro's
#      `/chat new` mints the new (empty) .jsonl essentially SYNCHRONOUSLY —
#      live-verified: the file appears within ~1s of Enter, before any
#      further prompt. Touching the marker only after sending would risk the
#      marker's mtime POSTDATING the new .jsonl's, and resolve_transcript's
#      `-newer "$MARKER"` filter would then never match it. So the new slot
#      (and its marker) is allocated FIRST, with a settle sleep, THEN the
#      slash is sent.
#   2. The OLD slot is not marked retired (SES_OWNED=0) until the swap is
#      fully durable (new slot allocated+owned+resolved). If `tmux send-keys`
#      or anything else aborts the script mid-swap, the old slot's tmux
#      session is the ONLY live resource and must still be reachable by
#      `cleanup`'s EXIT-trap sweep — retiring it early (before the new slot
#      exists) would leak it on a mid-swap abort.
#
# The function also eagerly resolves + verifies the new slot's transcript
# before returning (propagated via `|| STEP_OK=false` at the dispatch site),
# instead of silently deferring detection to a later wait_turn that may never
# come. As a side effect this persists the new slot's transcript into
# SES_TRANSCRIPT before the end-of-script best-effort resolution loop runs,
# so that loop's `transcript_claimed` check correctly excludes it from being
# mis-claimed by another slot's stale-marker search.
#
# Precondition: only call reset_session on a slot that has already completed
# at least one wait_turn. Without a prior turn, the OLD slot's own transcript
# may never have resolved, and its stale (pre-reset) marker has no upper
# bound — the shared epilogue resolution loop (see codex/gemini-cli, which
# have the identical structure) could then claim a file it shouldn't. This is
# an existing property of the slot model's best-effort epilogue pass, not
# something unique to kiro; recipes should always drive at least one turn per
# slot before resetting or retiring it.
step_reset_session() {
  resolve_transcript || true
  local old_tmux="$SESSION"
  local old_cwd="${SES_CWD[$ACTIVE]}"
  local old_slot="$ACTIVE"
  save_active
  echo "[driver] reset_session: recorded old session uuid=$UUID" >&2

  # Allocate the new slot (and its marker) BEFORE sending /chat new — see
  # point 1 above. Settle a full second so the marker's mtime sorts strictly
  # BEFORE the new .jsonl's (1s mtime granularity: a same-second tie would
  # make `-newer "$MARKER"` never match).
  alloc_slot "$old_tmux" "$old_cwd"
  SES_OWNED[$ACTIVE]=1
  sleep 1

  # Rewire this pane's tmux pipe-pane capture to the NEW slot's stdout file.
  # boot_session's `-o` (only-if-not-already-piping) would silently no-op
  # here since a pipe from the ORIGINAL boot is still active on this same
  # pane — close it explicitly first, then open the new one.
  local new_stdout="$DRIVER_LOG.stdout.$ACTIVE"
  : > "$new_stdout"
  tmux pipe-pane -t "$old_tmux"
  tmux pipe-pane -t "$old_tmux" -o "cat >> '$new_stdout'"

  tmux send-keys -t "$old_tmux" -l -- "/chat new"
  sleep 0.3
  tmux send-keys -t "$old_tmux" Enter
  sleep 1.5

  # Only now retire the old slot number — the new slot is fully live and
  # owns the shared tmux/process, so an abort from here on still tears down
  # via the (still-tracked) new slot's entry.
  SES_OWNED[$old_slot]=0

  # allow-empty: the new .jsonl is created EMPTY the instant /chat new runs
  # and only gains content once a turn completes (kiro's own timing, not a
  # driver artifact — live-verified). Requiring content here (wait_turn's
  # default) would make this check block for the full poll window on every
  # reset, since nothing has been sent to the new session yet.
  if ! resolve_transcript 1; then
    echo "[driver] reset_session: WARNING — no new session file detected after /chat new; the reset may have failed" >&2
    EXIT_REASON="nonzero(3)"
    return 3
  fi
  echo "[driver] reset_session: new slot #${ACTIVE} (was #${old_slot}) resolved -> $TRANSCRIPT" >&2
}

# --- CONCURRENCY SEAM F: start_session ---------------------------------------
# Launch a NEW concurrent kiro-cli session WITHOUT tearing down the active one.
# Mirrors step_start_session in drive-codex-interactive.sh: the previous session
# keeps running (its tmux survives), so the daemon observes both as independent
# session rows. Defaults to session 1's cwd — the multiple-sessions-same-cwd
# case: two kiro-cli sessions in ONE cwd. The daemon's DiscoverPIDByCWD
# disambiguates the two same-cwd PIDs (prefer-unclaimed-else-highest), so each
# row binds a distinct PID. Pass {"type":"start_session","cwd":"…"} to launch
# elsewhere.
#
# Same-cwd transcript bookkeeping (the subtle part): two slots in the same cwd
# create two <uuid>.jsonl files. Claim the prior slot's transcript BEFORE
# spawning the concurrent one — resolve_transcript||save_active binds slot 1's
# .jsonl so transcript_claimed excludes it from the new slot's discovery. The new
# slot's fresh MARKER (minted by alloc_slot, then re-touched after a 1s sleep so
# it sorts strictly after slot 1's .jsonl at 1s mtime granularity) makes the new
# slot's resolve_transcript pick the NEWER .jsonl — the second slot's UUID is the
# newest .jsonl created after ITS launch. Without the claim, a turn still
# streaming in slot 1 could advance its mtime past the new marker and the new
# slot would re-bind slot 1's .jsonl.
step_start_session() {
  local req_cwd="$1"
  # Claim the current slot's transcript before spawning a concurrent one in the
  # same cwd (see header). resolve_transcript binds it; save_active persists the
  # binding so transcript_claimed sees it from the new slot.
  resolve_transcript || true
  save_active
  local idx=$(( N_SLOTS + 1 ))
  local new_cwd="${req_cwd:-$RUN_CWD}"
  alloc_slot "kiro-clidrv-$$-$(date +%s)-${idx}" "$new_cwd"
  # alloc_slot touched the new MARKER already; sleep 1 then re-touch so it sorts
  # strictly AFTER slot 1's just-written .jsonl (1s mtime granularity) — the new
  # slot's resolve_transcript then only sees the .jsonl this launch creates.
  sleep 1
  touch "$MARKER"
  echo "[driver] start_session: concurrent session slot #${ACTIVE} (cwd=$new_cwd)" >&2
  boot_session
}

# --- Step dispatch: ALL standard arms present; stubs fail loudly -------------
# Bring up the first session as slot 1. SCRIPT_JSON's restart / start_session
# steps allocate further slots.
alloc_slot "kiro-clidrv-$$-$(date +%s)" "$RUN_CWD"
boot_session

STEP_OK=true
while IFS= read -r step; do
  $STEP_OK || break
  type="$(jq -r '.type' <<<"$step")"

  # Optional inline session target: switch the active context to slot N before
  # executing the step (mirrors drive-codex-interactive.sh). start_session is
  # exempt — it allocates its OWN slot. A bare {"type":"session","session":N} is
  # a pure focus switch (the case arm below is a no-op once this has run). The
  # target slot must already exist.
  tgt="$(jq -r '.session // empty' <<<"$step")"
  if [[ -n "$tgt" && "$type" != "start_session" && "$tgt" != "$ACTIVE" ]]; then
    if [[ "$tgt" =~ ^[0-9]+$ && "$tgt" -ge 1 && "$tgt" -le "$N_SLOTS" ]]; then
      save_active
      load_slot "$tgt"
      echo "[driver] switch -> session slot $tgt (uuid=$UUID)" >&2
    else
      echo "[driver] switch: invalid session slot '$tgt' (have $N_SLOTS)" >&2
      EXIT_REASON="$NONZERO_2"
      STEP_OK=false
      continue
    fi
  fi

  drive_step_mark "$type" "$SESSION"
  case "$type" in
    send)            send_text "$(jq -r '.text' <<<"$step")" ;;
    slash)           send_slash "$(jq -r '.text' <<<"$step")" ;;
    wait_turn)       wait_turn || STEP_OK=false ;;
    sleep)           sleep "$(jq -r '.seconds // 1' <<<"$step")" ;;
    interrupt)       step_interrupt ;;
    keys)            send_keys "$(jq -r '.keys' <<<"$step")" ;;
    rewind_fork)     step_rewind_fork || STEP_OK=false ;;
    reset_session)   step_reset_session || STEP_OK=false ;;
    restart)         step_restart ;;
    resume)          step_resume || STEP_OK=false ;;
    sigkill)         step_sigkill ;;
    exit_clean)      step_exit_clean ;;
    start_session)   step_start_session "$(jq -r '.cwd // empty' <<<"$step")" ;;
    session)         : ;;  # pure focus switch — handled by the inline target block above
    *)               echo "[driver] unknown step type: $type" >&2; EXIT_REASON="$NONZERO_2"; STEP_OK=false ;;
  esac
  (( $(remaining_seconds) <= 0 )) && { EXIT_REASON="timeout"; STEP_OK=false; }
done < <(jq -c '.[]' <<<"$SCRIPT_JSON")

# Persist the final active state.
save_active

# Best-effort: any slot that never resolved a transcript (e.g. a variant whose
# process died before its first wait_turn) gets one last resolution attempt.
for (( i = 1; i <= N_SLOTS; i++ )); do
  if [[ -z "${SES_TRANSCRIPT[$i]}" ]]; then
    load_slot "$i"
    resolve_transcript || true
    save_active
  fi
done

sleep 0.5

# Tear down every session this run allocated — gated on session-name PRESENCE,
# not on SES_OWNED (#1825), for the same reason cleanup() above is. This is the
# second of the two nets; before #1825 both gated on the same optimistic flag.
for (( i = 1; i <= N_SLOTS; i++ )); do
  if [[ -n "${SES_SESSION[$i]:-}" ]]; then
    tmux kill-session -t "${SES_SESSION[$i]}" 2>/dev/null || true
  fi
done

# Combined stdout log for backward-compat.
{
  echo "=== stdout ==="
  for (( i = 1; i <= N_SLOTS; i++ )); do
    if [[ -f "$DRIVER_LOG.stdout.$i" ]]; then
      echo "--- session slot $i (uuid=${SES_UUID[$i]}) ---"
      cat "$DRIVER_LOG.stdout.$i" 2>/dev/null || true
      echo
    fi
  done
  echo
  echo "=== exit reason: $EXIT_REASON ==="
} > "$DRIVER_LOG"

# --- Write the staging contract (shared epilogue) ----------------------------
# emit_session_contract writes driver.exit-reason, session.uuid + transcript.path
# (slot 1), and the multi-session session.uuids / transcript.paths lists. The
# primary session.uuid is daemon_sid(slot-1 transcript) — for kiro that stem IS
# the UUID. cleanup() also writes driver.exit-reason; this overwrites it with the
# same value, which is fine.
emit_session_contract "$(daemon_sid "${SES_TRANSCRIPT[1]}")"

echo "drive-kiro-cli-interactive: $EXIT_REASON (slots=${N_SLOTS}, primary=$(daemon_sid "${SES_TRANSCRIPT[1]}"), transcript=${SES_TRANSCRIPT[1]})"

# The epilogue completed: EXIT_REASON is this run's real verdict, so cleanup()
# must record it as-is rather than rewrite it as an abort.
REACHED_EPILOGUE=1
drive_exit
