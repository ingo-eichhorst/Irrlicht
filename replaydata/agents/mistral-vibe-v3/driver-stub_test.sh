#!/usr/bin/env bash
# driver-stub_test.sh — run the mistral-vibe-v3 driver end to end against a
# stub `vibe` and a stub `tmux`, no model and no credential. Plain bash, run
# directly or via tools/onboarding-factory/scripts/smoke-test.sh.
#
# What a live recording cannot cheaply tell you, and this can:
#   - the journal archive: the stub replays the #2188 capture's four committed
#     journal segments (core/adapters/inbound/agents/vibe/testdata/vibe-3.1.5/)
#     the way Vibe 3.1.5 wrote them — one at a time, each grown in two writes
#     with the first ending mid-line, the segment before the previous one
#     unlinked as each new one appears — so by the end the live journal holds
#     two segments, and the transcript the driver hands the rig must still be
#     all four, byte for byte (journal-archive_test.sh covers the archive's
#     parts one by one);
#   - the turn count over that archive (three completed turns, the fourth
#     interrupted), which the driver's wait_turn blocks on;
#   - the staging contract: session.uuid is the unified/<id> folder, and
#     transcript.path is the merged journal, with segments.json — where each
#     segment starts in it (#2199) — beside it;
#   - that a subagent's child-* store and a store that existed before the run
#     are neither bound nor archived (the earlier store's name sorts after the
#     session's, so a resolve that skipped the launch-time set would see two
#     candidates and refuse);
#   - the launch: the absolute vibe the driver probed, with the env prefix the
#     tmux pane needs (VIBE_HOME, IRRLICHT_BIND_ADDR, PATH);
#   - that the archiver does not outlive the driver;
#   - every refusal before launch: no VIBE_HOME, a relative one, no vibe on
#     PATH, a 2.x vibe, and a save_dir outside the isolated home;
#   - a hole in the journal (the stub names its second segment one record too
#     high) fails the run with exit 4;
#   - a second new store beside the session's is refused with exit 2, not
#     guessed between;
#   - a slash step: recipe-lint reads `slash` as elicited and dispatched, a
#     non-chaining slash reaches the pane as its literal keystrokes and Enter
#     without raising the turn count, and an unstaged slash (/clear, /new,
#     /branch, /loop) or a slash before the first plain send is refused with
#     exit 3 before any pane is launched or any key is typed, and so are a
#     slash with no wait_turn since the last send, one whose text does not
#     start with "/", an argument Vibe would ignore, and a step after a /goal
#     whose turn count or timing the goal's own turns would spoil; a script jq
#     cannot parse aborts before launch as a driver fault;
#   - /compact's landing: the driver goes on once the journal records the
#     compaction, and fails the run with exit 2 when it never does, when Vibe
#     records that it failed, and when the only one there is from before the
#     slash. The compaction records are this file's own (the lay-compact stub),
#     written to the shape read in Vibe's source, not captured from a run;
#   - the session lifetimes (exit_clean, restart, resume, sigkill,
#     start_session) against a second stub, vibe-live, that keeps a session
#     per process and does what the 2026-12-27 probes saw Vibe 3.2.9 do: each
#     session reaches the staging contract with its own turns, and a step whose
#     effect did not happen fails the run.
#
# Every driver run gets HOME=$TMP/home, so a driver that fell back to
# $HOME/.vibe would write into the test's directory, never the operator's.
#
# What it does NOT show: Vibe's TUI timing, its real roll cadence, or the
# daemon's view — those need the credentialed recording.
#
# The stub tmux runs a pane's command with the PATH of a pretend tmux SERVER
# (a directory holding a decoy 2.x `vibe`), unless the command sets PATH
# itself, which is how the real server behaves (measured 2026-11-30: a pane on
# a fresh server found ~/.local/bin/vibe 2.19.1 first).

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../../.." && pwd)"
DRIVER="$HERE/driver-interactive.sh"
SID="6fa8ed43-24d0-e578-676b-b084370488a3"
CORPUS="$ROOT/core/adapters/inbound/agents/vibe/testdata/vibe-3.1.5/unified/$SID/journal"

command -v jq >/dev/null || { echo "driver-stub_test: jq is required" >&2; exit 2; }
segments=()
while IFS= read -r f; do segments+=("$f"); done < <(find "$CORPUS" -maxdepth 1 -name '*.jsonl' 2>/dev/null | sort)
if [[ ${#segments[@]} -ne 4 ]]; then
  echo "driver-stub_test: expected the 4 committed 3.1.5 journal segments under $CORPUS, found ${#segments[@]}" >&2
  exit 2
fi

TMP="$(mktemp -d)"
cleanup_test() {
  local p
  for p in "$TMP"/tmux/*.pid; do
    [[ -f "$p" ]] && kill "$(cat "$p")" 2>/dev/null
  done
  # A stub killed above can still be writing its last file.
  rm -rf "$TMP" 2>/dev/null || { sleep 1; rm -rf "$TMP"; }
  return 0
}
trap cleanup_test EXIT

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1"; fails=$((fails + 1)); return 0; }
check() { # <label> <expected> <got>
  if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1 — expected [$2] got [$3]"; fi
  return 0
}

# --- the stubs -----------------------------------------------------------------
mkdir -p "$TMP/bin" "$TMP/server-bin" "$TMP/tmux"

# The 3.x stub: --version answers 3.1.5; a launch records its argv and env,
# then replays the corpus as rolling segments and stays up until killed.
cat > "$TMP/bin/vibe" <<'STUB'
#!/usr/bin/env bash
if [[ "${1:-}" == "--version" ]]; then echo "vibe ${FAKE_VIBE_VERSION:-3.1.5}"; exit 0; fi
[[ -n "${FAKE_VIBE_LIVE:-}" ]] && exec vibe-live "$@"
printf '%s\n' "$0" "$@" > "$FAKE_STATE/vibe.argv"
env > "$FAKE_STATE/vibe.env"
u="$VIBE_HOME/logs/session/unified"
j="$u/$FAKE_SID/journal"
mkdir -p "$j" "$u/child-d21b4c8ff71a3c91b862ce47/journal"
# FAKE_VIBE_SECOND_STORE: a second, non-child store appears beside the
# session's, which the driver must refuse to choose between. Its first segment
# is a hard link to the session's, created empty: the session's first write
# below (`head … >` truncates and writes the same inode) fills both at once.
# That narrows, not closes, the window in which a poll could see only the
# second store non-empty and bind it: from the few forks between two separate
# writes to the gap between resolve_transcript's two per-store `-s` checks.
if [[ -n "${FAKE_VIBE_SECOND_STORE:-}" ]]; then
  mkdir -p "$u/eeeeeeee-second-store/journal"
  : > "$j/0000000000000001.jsonl"
  ln "$j/0000000000000001.jsonl" "$u/eeeeeeee-second-store/journal/0000000000000001.jsonl"
fi
printf '{"working_directory":"%s"}\n' "$PWD" > "$u/$FAKE_SID/meta.json"
cp "$FAKE_CORPUS/0000000000000001.jsonl" "$u/child-d21b4c8ff71a3c91b862ce47/journal/0000000000000001.jsonl"
laid=()
while IFS= read -r seg; do
  name="${seg##*/}"
  # FAKE_VIBE_GAP: name the second segment one record too high, a hole in the
  # journal's numbering that the driver must refuse to hand on.
  [[ -n "${FAKE_VIBE_GAP:-}" && "$name" == 0000000000000015.jsonl ]] && name=0000000000000016.jsonl
  # Two writes, the first ending 40 characters into a line, three archiver
  # ticks apart: the archiver sees the segment partial, then grown.
  half=$(( ($(wc -l < "$seg") + 1) / 2 ))
  head -n "$half" "$seg" > "$j/$name"
  cut_line="$(sed -n "$((half + 1))p" "$seg")"
  printf '%s' "${cut_line:0:40}" >> "$j/$name"
  sleep 0.3
  [[ -n "$cut_line" ]] && printf '%s\n' "${cut_line:40}" >> "$j/$name"
  tail -n "+$((half + 2))" "$seg" >> "$j/$name"
  laid+=("$name")
  n=${#laid[@]}
  (( n >= 3 )) && rm -f "$j/${laid[$((n - 3))]}"
  sleep 0.3
done < <(find "$FAKE_CORPUS" -maxdepth 1 -name '*.jsonl' | sort)
echo done > "$FAKE_STATE/vibe.laid"
exec sleep 600
STUB
# vibe-live — the stub the lifetime sections launch (FAKE_VIBE_LIVE): it takes
# prompts from the keys the driver sends its pane, one store per session.
# Modelled on what the 2026-12-27 probes saw 3.2.9 do (driver-interactive.sh,
# "session lifetimes"): no store before the first prompt; one segment per turn,
# an empty one opened at its end, two on disk; --resume goes on in that store
# and finishes a turn a kill cut short; /exit ends the process. Not modelled on
# anything seen: keys sent while the pane says "Initializing" are dropped, so a
# driver that does not wait loses its prompt; and a prompt with "slow" in it
# does not complete its turn in the process that took it.
#   FAKE_VIBE_NO_EXIT      /exit does nothing
#   FAKE_VIBE_STUCK        a launch with no prompt never leaves "Initializing"
#   FAKE_VIBE_RESUME_FRESH --resume starts a new session instead
cat > "$TMP/bin/vibe-live" <<'STUB'
#!/usr/bin/env bash
d="$FAKE_STATE/tmux" u="$VIBE_HOME/logs/session/unified"
screen="$d/$FAKE_PANE.screen" keys="$d/$FAKE_PANE.keys"
sid="" prompt="" seen=0 typed=""
printf '%s|%s\n' "$PWD" "$*" >> "$FAKE_STATE/live.launches"
trap 'echo "$FAKE_PANE" >> "$FAKE_STATE/live.signalled"; exit 0' TERM HUP
while [[ $# -gt 0 ]]; do
  case "$1" in
    --resume) sid="$2"; shift 2 ;;
    --approval-policy) shift 2 ;;
    --*) shift ;;
    *) prompt="$1"; shift ;;
  esac
done
[[ -n "${FAKE_VIBE_RESUME_FRESH:-}" ]] && sid=""
turn() { # <text>
  local text="$1" j last name seq seg
  if [[ -z "$sid" ]]; then
    mkdir -p "$u"
    sid="$(printf '%08d-live-0000-0000-%012d' "$(( $(ls "$u" | wc -l) + 1 ))" "$$")"
  fi
  j="$u/$sid/journal"; mkdir -p "$j"
  last="$(find "$j" -name '*.jsonl' | sort | tail -1)"
  if [[ -z "$last" ]]; then seq=1; else
    name="${last##*/}"; name="${name%.jsonl}"; seq=$(( 10#$name + $(wc -l < "$last") ))
  fi
  seg="${last:-$j/$(printf '%016d' 1).jsonl}"
  rec() { # <status>
    jq -nc --argjson s "$seq" --arg id "turn-$seq" --arg st "$1" --arg t "$text" \
      '{type: "projection_delta", sequence: $s, payload: {prompt: $t, state: {session: {latestTurn: {id: $id, status: $st}}}}}' >> "$seg"
  }
  rec in_progress
  [[ "$text" == *slow* ]] || finish
}
finish() { # complete the turn the newest segment ends in, if it is running
  local j="$u/$sid/journal" seg name seq id
  seg="$(find "$j" -name '*.jsonl' | sort | tail -1)"
  id="$(tail -1 "$seg" | jq -r '.payload.state.session.latestTurn | select(.status == "in_progress") | .id')"
  [[ -n "$id" ]] || return 0
  name="${seg##*/}"; name="${name%.jsonl}"; seq=$(( 10#$name + $(wc -l < "$seg") ))
  jq -nc --argjson s "$seq" --arg id "$id" \
    '{type: "projection_delta", sequence: $s, payload: {state: {session: {latestTurn: {id: $id, status: "completed"}}}}}' >> "$seg"
  : > "$j/$(printf '%016d' "$((seq + 1))").jsonl"
  find "$j" -name '*.jsonl' | sort -r | tail -n +3 | while IFS= read -r f; do rm -f "$f"; done
}
printf 'Type /help for more information\nInitializing\n' > "$screen"
while [[ -z "$prompt" && -n "${FAKE_VIBE_STUCK:-}" ]]; do sleep 0.2; done
sleep 0.4
{ echo 'Type /help for more information'; [[ -n "$sid" ]] && echo "Resumed session ${sid: -8}."; } > "$screen"
[[ -f "$keys" ]] && seen="$(wc -l < "$keys")"
[[ -n "$sid" ]] && finish
[[ -n "$prompt" ]] && turn "$prompt"
while :; do
  while [[ -f "$keys" ]] && (( seen < $(wc -l < "$keys") )); do
    seen=$((seen + 1))
    line="$(sed -n "${seen}p" "$keys")"
    case "$line" in
      "-l -- "*) typed="${line#-l -- }" ;;
      Enter)
        if [[ "$typed" == /exit ]]; then
          [[ -n "${FAKE_VIBE_NO_EXIT:-}" ]] || { echo "$FAKE_PANE" >> "$FAKE_STATE/live.exited"; exit 0; }
        else turn "$typed"; fi ;;
    esac
  done
  sleep 0.1
done
STUB
# lay-compact <n> <landed|failed|relist> — append what a manual compaction
# writes to the session's journal, as the n-th one. No 3.x journal holding one
# is committed, so these records are written from the published 3.1.5 source
# (driver-interactive.sh names the files), cut to the fields that source sets
# on them; the hashes are left out. The order is the source's: the reserved
# command, its core_input, the checkpoint entry in progress, the same entry
# replaced by its terminal form, the receipt. The next segment then opens empty
# and all but the last two are unlinked, as at a turn end.
#   relist — no compaction: the FIRST one's terminal entry is appended again,
#     which compute_projection_delta's changed-suffix rewrite can do.
cat > "$TMP/bin/lay-compact" <<'STUB'
#!/usr/bin/env bash
n="$1" outcome="$2"
j="$VIBE_HOME/logs/session/unified/$FAKE_SID/journal"
for (( i = 0; i < 400; i++ )); do [[ -f "$FAKE_STATE/vibe.laid" ]] && break; sleep 0.05; done
[[ -f "$FAKE_STATE/vibe.laid" ]] || { echo "lay-compact: the stub vibe never finished its segments" > "$FAKE_STATE/lay-compact.err"; exit 1; }
last="$(find "$j" -name '*.jsonl' | sort | tail -1)"
name="${last##*/}"; name="${name%.jsonl}"
seq=$(( 10#$name + $(wc -l < "$last") ))
seg="$j/$(printf '%016d' "$seq").jsonl"
rec() { # <type> <payload>
  jq -nc --argjson s "$seq" --arg t "$1" --argjson p "$2" \
    '{payload: $p, recovery_journal_record_version: 1, sequence: $s, type: $t}' >> "$seg"
  seq=$((seq + 1))
}
entry() { # <n> <generationStatus> <message> <details>
  jq -nc --arg id "checkpoint-compaction-$(printf '%08d' "$1")-0000-5000-8000-000000000000" \
    --arg g "$2" --arg m "$3" --argjson d "$4" --arg sid "$FAKE_SID" \
    '{type: "checkpoint", id: $id, sessionId: $sid, turnId: null, createdAt: 1, updatedAt: 1,
      generationStatus: $g, relatedEntryId: null, inputEntryId: null, kind: "compaction",
      message: $m, details: $d}'
}
delta() { jq -nc --arg op "$1" --argjson e "$2" '{watermark: 1, delta: [{op: $op, entry: $e} + (if $op == "replace_entry" then {id: $e.id} else {} end)]}'; }
done_details='{"trigger":"manual","attempt":1,"summaryLength":42}'
if [[ "$outcome" == relist ]]; then
  rec projection_delta "$(delta append_entry "$(entry 1 completed "Context compacted" "$done_details")")"
  exit 0
fi
rec command_reserved '{"client_command_id":"compact-'"$n"'","method":"app_server/session/compact","params":{"instructions":""}}'
rec core_input '{"input":{"command":{"type":"compact","extra_instructions":""}}}'
rec projection_delta "$(delta append_entry "$(entry "$n" in_progress "Compacting context" '{"trigger":"manual","attempt":1}')")"
sleep 0.5
if [[ "$outcome" == failed ]]; then
  rec projection_delta "$(delta replace_entry "$(entry "$n" completed "Context compaction failed" '{"trigger":"manual","attempt":1,"error":{"code":"invalid_compaction_summary"},"reason":"empty_summary"}')")"
  rec receipt_succeeded '{"client_command_id":"compact-'"$n"'","response":{"type":"failed","error":{"code":"invalid_compaction_summary"}}}'
else
  rec projection_delta "$(delta replace_entry "$(entry "$n" completed "Context compacted" "$done_details")")"
  rec receipt_succeeded '{"client_command_id":"compact-'"$n"'","response":{"type":"succeeded","summary":"s"}}'
fi
: > "$j/$(printf '%016d' "$seq").jsonl"
find "$j" -name '*.jsonl' | sort -r | tail -n +3 | while IFS= read -r f; do rm -f "$f"; done
STUB
# The decoy a stale tmux server's PATH would find.
cat > "$TMP/server-bin/vibe" <<'STUB'
#!/usr/bin/env bash
if [[ "${1:-}" == "--version" ]]; then echo "vibe 2.19.1"; exit 0; fi
echo "DECOY $0 $*" > "$FAKE_STATE/decoy.ran"
exec sleep 600
STUB
cat > "$TMP/bin/tmux" <<'STUB'
#!/usr/bin/env bash
# A tmux that models one server: panes run with the server's PATH.
d="$FAKE_STATE/tmux"
echo "$*" >> "$d/calls.log"
sub="${1:-}"; shift || true
target=""
case "$sub" in
  new-session)
    name="" cwd="$PWD"
    while [[ $# -gt 0 ]]; do
      case "$1" in
        -d) shift ;;
        -s) name="$2"; shift 2 ;;
        -x|-y) shift 2 ;;
        -c) cwd="$2"; shift 2 ;;
        --) shift; break ;;
        *) break ;;
      esac
    done
    printf '%s\n' "$@" > "$d/$name.argv"
    ( cd "$cwd" && FAKE_PANE="$name" PATH="$FAKE_SERVER_PATH" exec "$@" ) </dev/null >/dev/null 2>&1 &
    echo $! > "$d/$name.pid"
    echo $! >> "$d/panes.pids"
    exit 0 ;;
  kill-session|has-session|pipe-pane|capture-pane|send-keys|list-panes)
    while [[ $# -gt 0 ]]; do
      case "$1" in -t) target="$2"; shift 2 ;; *) break ;; esac
    done ;;
  *) echo "stub tmux: unsupported subcommand '$sub'" >&2; exit 2 ;;
esac
pidf="$d/$target.pid"
alive() { [[ -f "$pidf" ]] && kill -0 "$(cat "$pidf")" 2>/dev/null; }
case "$sub" in
  kill-session) alive && kill "$(cat "$pidf")" 2>/dev/null; rm -f "$pidf"; exit 0 ;;
  has-session)  alive ;;
  # One line per pipe-pane, through the command the driver gave it.
  pipe-pane)    [[ "${1:-}" == -o ]] && echo "pane $target" | sh -c "$2"; exit 0 ;;
  # What capture-pane prints: the pane's screen, which only vibe-live writes,
  # or FAKE_TMUX_PANE, or nothing. The slash-refuse section's bare-launch and
  # unparseable-script cases set FAKE_TMUX_PANE to the banner's "Type /help",
  # so a mutation that removes their refusal bare-launches past wait_tui_ready
  # at once rather than waiting out the deadline.
  capture-pane)
    if [[ -f "$d/$target.screen" ]]; then cat "$d/$target.screen"
    elif [[ -n "${FAKE_TMUX_PANE:-}" ]]; then printf '%s\n' "$FAKE_TMUX_PANE"; fi
    exit 0 ;;
  send-keys)
    prev="$(tail -1 "$d/$target.keys" 2>/dev/null)"
    printf '%s\n' "$*" >> "$d/$target.keys"
    # An Enter after a typed /compact compacts, as FAKE_COMPACT says: landed
    # (the default), failed, never (nothing is journaled), or once (the first
    # lands, a later one only re-lists the first). FAKE_COMPACT_ON_STATUS: an
    # Enter after /status lays a whole compaction before it returns, so one
    # nobody waited for is in the journal by the time the next slash is typed.
    if [[ "$*" == Enter && "$prev" == "-l -- /compact"* ]]; then
      n="$(grep -c '^-l -- /compact' "$d/$target.keys")"
      mode="${FAKE_COMPACT:-landed}"
      [[ "$mode" == once ]] && { if (( n == 1 )); then mode=landed; else mode=relist; fi; }
      [[ "$mode" == never ]] || lay-compact "$n" "$mode" </dev/null >/dev/null 2>&1 &
    elif [[ "$*" == Enter && "$prev" == "-l -- /status" && -n "${FAKE_COMPACT_ON_STATUS:-}" ]]; then
      lay-compact 9 landed
    fi
    exit 0 ;;
  # FAKE_TMUX_PANE_PID: the pane pid to answer with instead ("none": none).
  list-panes)
    if [[ "${FAKE_TMUX_PANE_PID:-}" == none ]]; then exit 0; fi
    alive && { [[ -n "${FAKE_TMUX_PANE_PID:-}" ]] && echo "$FAKE_TMUX_PANE_PID" || cat "$pidf"; }
    exit 0 ;;
esac
STUB
chmod +x "$TMP/bin/vibe" "$TMP/bin/vibe-live" "$TMP/server-bin/vibe" "$TMP/bin/tmux" "$TMP/bin/lay-compact"

export FAKE_STATE="$TMP" FAKE_SID="$SID" FAKE_CORPUS="$CORPUS"
export FAKE_SERVER_PATH="$TMP/server-bin:/usr/bin:/bin"
BASE_PATH="$TMP/bin:$PATH"

# run_driver <staging> <script-json> [NAME=value…] — run the driver with a
# budget of its own (DRIVER_STUB_TIMEOUT_S, 30 s by default; the mutation
# fixture lowers it, since one of its mutations leaves the driver waiting out
# the whole budget) and echo its exit code. An inherited VIBE_HOME is dropped
# first; the assignments given here, PATH included, win over the defaults.
run_driver() {
  local staging="$1" script="$2"; shift 2
  mkdir -p "$staging"
  rm -f "$TMP/vibe.laid"   # an earlier run's; lay-compact waits for this run's
  echo '{}' > "$staging/settings.json"
  env -u VIBE_HOME HOME="$TMP/home" PATH="$BASE_PATH" IRRLICHT_BIND_ADDR=127.0.0.1:7899 "$@" \
    bash "$DRIVER" "$staging" "unused-uuid" "${DRIVER_STUB_TIMEOUT_S:-30}" "$staging/settings.json" "$script" \
    > "$staging/run.out" 2> "$staging/run.err"
  echo $?
}

new_sessions() { grep -c '^new-session' "$TMP/tmux/calls.log" 2>/dev/null || true; }
send_keys_calls() { grep -c '^send-keys' "$TMP/tmux/calls.log" 2>/dev/null || true; }

# refused_before_launch <label> <want-rc> <want-exit-reason> <script-json>
#                       <stderr-pattern> [NAME=value…]
# Run the driver on a script it must refuse before launch. Passes when the exit
# code is <want-rc> ("nonzero": anything but 0), driver.exit-reason is
# <want-exit-reason> ("-": not checked — a refusal before `trap cleanup EXIT`
# writes none), the stderr matches <stderr-pattern>, and no pane was launched
# and no key sent. A refusal returns before launch (0.1–0.3 s, measured); the
# 3 s budget only bounds the run a mutation that removed a refusal turns into
# a launch.
refused_before_launch() {
  local label="$1" want_rc="$2" want_reason="$3" script="$4" pat="$5"
  local st panes keys rc reason DRIVER_STUB_TIMEOUT_S=3
  shift 5
  st="$TMP/refuse-$RANDOM"
  panes="$(new_sessions)"
  keys="$(send_keys_calls)"
  rc="$(run_driver "$st" "$script" "$@")"
  reason="$(cat "$st/driver.exit-reason" 2>/dev/null)"
  if { [[ "$want_rc" == nonzero && "$rc" != 0 ]] || [[ "$rc" == "$want_rc" ]]; } \
     && [[ "$want_reason" == "-" || "$reason" == "$want_reason" ]] \
     && [[ "$(new_sessions)" == "$panes" && "$(send_keys_calls)" == "$keys" ]] \
     && grep -q -- "$pat" "$st/run.err"; then
    pass "$label"
  else
    fail "$label — rc=$rc, exit-reason=${reason:-<none>}, panes $panes -> $(new_sessions), send-keys $keys -> $(send_keys_calls), stderr: $(tr '\n' ' ' < "$st/run.err" | cut -c1-240)"
  fi
  return 0
}

# DRIVER_STUB_ONLY=e2e|refusals|gap|twostores|slash-lint|slash-typed|slash-landing|slash-refuse|life-lint|life-end|life-killed|life-resume|life-beside|life-exit|life-kill|life-ready|life-unbound
# runs one section, so the mutation fixture can exercise the section a
# mutation targets instead of the whole file (`time bash tools/lib/vibe3-column-mutations_test.sh`: about 45 s
# for its first 20 mutations on 2026-12-01, against 1m47s when every mutation
# ran the whole file; 1m27s for 29, with the three slash sections' nine, on
# 2026-12-02 at a load average of about 6; 3m31s for 38 on 2026-12-22, when
# slash-landing's four each ran about half a minute). Unset runs them all. An unknown
# name is refused: a typo that ran nothing would pass.
ONLY="${DRIVER_STUB_ONLY:-}"
case "$ONLY" in
  ''|e2e|refusals|gap|twostores|slash-lint|slash-typed|slash-landing|slash-refuse) ;;
  life-lint|life-end|life-killed|life-resume|life-beside|life-exit|life-kill|life-ready|life-unbound) ;;
  *) echo "driver-stub_test: unknown DRIVER_STUB_ONLY='$ONLY' (e2e, refusals, gap, twostores, slash-lint, slash-typed, slash-landing, slash-refuse, life-lint, life-end, life-killed, life-resume, life-beside, life-exit, life-kill, life-ready or life-unbound)" >&2; exit 2 ;;
esac
want_section() { [[ -z "$ONLY" || "$ONLY" == "$1" ]]; }
# The lifetime sections mostly wait, so a whole run does them together at its
# end, each in a process of its own.
LIFE_SECTIONS=(life-lint life-end life-killed life-resume life-beside life-exit life-kill life-ready life-unbound)

# --- 1. the end-to-end run -------------------------------------------------------
if want_section e2e; then
  echo "== a three-turn run over rolling segments =="
  VH="$TMP/vh"
  mkdir -p "$VH/logs/session/unified/ffffffff-pre-existing/journal" "$TMP/home"
  cp "${segments[0]}" "$VH/logs/session/unified/ffffffff-pre-existing/journal/0000000000000001.jsonl"
  ST="$TMP/staging"
  # The trailing sleep is the recipe's own settle step, as in a real cell. The
  # stub lays its last segment about 2 s after launch (four segments, 0.6 s
  # apart, so each lives 1.2 s against the archiver's 0.1 s tick); "the stub
  # laid all four segments" below fails first, and says so, if a loaded host
  # ever stretches that past the driver's epilogue.
  SCRIPT='[{"type":"send","text":"Reply with exactly the word: ok"},{"type":"send","text":"two"},{"type":"send","text":"three"},{"type":"wait_turn"},{"type":"sleep","seconds":3}]'
  rc="$(run_driver "$ST" "$SCRIPT" VIBE_HOME="$VH")"
  check "driver exits 0" "0" "$rc"
  check "driver.exit-reason is ok" "ok" "$(cat "$ST/driver.exit-reason" 2>/dev/null)"
  check "session.uuid is the unified/<id> folder" "$SID" "$(cat "$ST/session.uuid" 2>/dev/null)"
  check "transcript.path is the merged journal" "$ST/vibe3-journal/$SID/transcript.jsonl" "$(cat "$ST/transcript.path" 2>/dev/null)"
  check "the stub laid all four segments" "done" "$(cat "$TMP/vibe.laid" 2>/dev/null)"
  # #2223: one timestamped line and one pane snapshot per step, through the
  # driver's real dispatcher (replaydata/_lib/drive/steps.sh).
  check "driver-steps.jsonl names every step, in order" "send,send,send,wait_turn,sleep" \
    "$(jq -r .step "$ST/driver-steps.jsonl" 2>/dev/null | paste -sd, -)"
  check "every step line carries a 13-digit ts_ms, never decreasing" "ok" \
    "$(jq -r .ts_ms "$ST/driver-steps.jsonl" 2>/dev/null | awk 'BEGIN{r="ok"; n=0} !/^[0-9]{13}$/ || $1 < last {r="bad: " $0} {last=$1; n++} END{print (n == 5 ? r : "lines=" n)}')"
  check "every step's pane was captured to panes/<n>-<step>.txt" "panes/001-send.txt panes/002-send.txt panes/003-send.txt panes/004-wait_turn.txt panes/005-sleep.txt" \
    "$(jq -r .pane "$ST/driver-steps.jsonl" 2>/dev/null | while read -r p; do [[ -f "$ST/$p" ]] && printf '%s ' "$p"; done | sed 's/ $//')"
  live="$(find "$VH/logs/session/unified/$SID/journal" -name '*.jsonl' | wc -l | tr -d ' ')"
  check "the live journal kept only two segments (the shape the archive exists for)" "2" "$live"
  cat "${segments[@]}" > "$TMP/want.jsonl"
  if cmp -s "$TMP/want.jsonl" "$ST/vibe3-journal/$SID/transcript.jsonl"; then
    pass "the merged journal is all four segments, byte for byte"
  else
    fail "the merged journal is all four segments, byte for byte — got $(wc -l < "$ST/vibe3-journal/$SID/transcript.jsonl" 2>/dev/null || echo 0) of $(wc -l < "$TMP/want.jsonl") lines"
  fi
  # The segment layout replay maps each segment-relative file_size through
  # (#2199): segment N starts at line N of the merged journal, so its offset
  # is the byte count of the N-1 lines before it, computed here from the
  # merged bytes, not read back from the driver.
  want_layout=""
  for f in "${segments[@]}"; do
    name="${f##*/}"
    want_layout+="$name $(awk -v n=$(( 10#${name%.jsonl} - 1 )) 'NR <= n' "$ST/vibe3-journal/$SID/transcript.jsonl" | wc -c | tr -d ' '),"
  done
  check "segments.json beside the merged journal places segment N at line N" "$want_layout" \
    "$(jq -r 'select(.schema_version == 1) | .segments[] | "\(.name) \(.offset | tojson)"' "$ST/vibe3-journal/$SID/segments.json" 2>/dev/null | tr '\n' ',')"
  check "only this run's session was archived" "$SID" "$(ls "$ST/vibe3-journal" 2>/dev/null | tr '\n' ' ' | sed 's/ $//')"
  grep -q "wait_turn\[s1\]: count=3 (expected >= 3)" "$ST/run.err" \
    && pass "wait_turn returned on three completed turns" \
    || fail "wait_turn returned on three completed turns — $(grep 'wait_turn' "$ST/run.err" | tail -1)"

  echo "== the launch =="
  argv_file="$(ls "$TMP"/tmux/*.argv 2>/dev/null | head -1)"
  check "exactly one pane was launched" "1" "$(new_sessions)"
  check "the pane ran the probed vibe, by absolute path" "$TMP/bin/vibe" "$(grep -v '=' "$argv_file" | sed -n 2p)"
  [[ -f "$TMP/decoy.ran" ]] && fail "the decoy on the tmux server's PATH ran: $(cat "$TMP/decoy.ran")" \
                            || pass "the decoy on the tmux server's PATH did not run"
  check "VIBE_HOME reached the pane" "VIBE_HOME=$VH" "$(grep '^VIBE_HOME=' "$TMP/vibe.env")"
  check "IRRLICHT_BIND_ADDR reached the pane" "IRRLICHT_BIND_ADDR=127.0.0.1:7899" "$(grep '^IRRLICHT_BIND_ADDR=' "$TMP/vibe.env")"
  check "PATH reached the pane" "PATH=$BASE_PATH" "$(grep '^PATH=' "$TMP/vibe.env")"
  check "the first send is the positional prompt" "Reply with exactly the word: ok" "$(tail -1 "$TMP/vibe.argv")"
  grep -qx -- '--approval-policy' "$TMP/vibe.argv" && grep -qx -- 'ask' "$TMP/vibe.argv" \
    && pass "launched with --approval-policy ask" || fail "launched with --approval-policy ask — argv: $(tr '\n' ' ' < "$TMP/vibe.argv")"
  keys="$(cat "$TMP"/tmux/*.keys 2>/dev/null)"
  grep -q -- "-l -- two" <<<"$keys" && grep -q -- "-l -- three" <<<"$keys" \
    && pass "the later sends were typed into the pane" || fail "the later sends were typed into the pane — keys: $keys"

  echo "== teardown =="
  apid="$(sed -n 's/.*journal archiver started (pid \([0-9]*\),.*/\1/p' "$ST/run.err" | head -1)"
  if [[ -z "$apid" ]]; then
    fail "the archiver announced its pid"
  elif kill -0 "$apid" 2>/dev/null; then
    fail "the archiver (pid $apid) outlived the driver"
  else
    pass "the archiver (pid $apid) is gone after the driver"
  fi
  # Every pane the stub tmux ever started (panes.pids — kill-session forgets
  # nothing), polled to a deadline: the stub's kill does not wait, so a single
  # look could race the kill. A pane is `sleep 600` once its stub is done.
  # shellcheck source=../../../tools/lib/await-gone.sh
  . "$ROOT/tools/lib/await-gone.sh"
  panes_gone() {
    local p
    AWAIT_GONE_LOOKED=0
    AWAIT_GONE_ALIVE=""
    [[ -s "$TMP/tmux/panes.pids" ]] || return 0
    # shellcheck disable=SC2034  # AWAIT_GONE_LOOKED / AWAIT_GONE_ALIVE are read by the sourced await-gone.sh
    AWAIT_GONE_LOOKED=1
    while IFS= read -r p; do
      if kill -0 "$p" 2>/dev/null; then AWAIT_GONE_ALIVE+="pid $p "; fi
    done < "$TMP/tmux/panes.pids"
    return 0
  }
  await_gone 3 600 panes_gone "a stub pane's own sleep"
  case $? in
    0) pass "no pane outlived the driver (gone on look $AWAIT_GONE_LOOKS)" ;;
    1) fail "no pane outlived the driver — still there after ${AWAIT_GONE_ELAPSED}s: $AWAIT_GONE_LAST" ;;
    *) fail "no pane outlived the driver — could not look: $AWAIT_GONE_REASON" ;;
  esac
fi

# --- 2. refusals before launch ---------------------------------------------------
if want_section refusals; then
  echo "== refusals: nothing is launched =="
  R='[{"type":"send","text":"x"},{"type":"wait_turn"}]'
  refused_before_launch "no VIBE_HOME" 1 - "$R" "VIBE_HOME is required"
  refused_before_launch "a relative VIBE_HOME" 1 - "$R" "VIBE_HOME must be absolute" VIBE_HOME=relative/vh
  refused_before_launch "a 2.x vibe on PATH" 1 - "$R" "is not a 3.x Vibe" VIBE_HOME="$TMP/vh2" FAKE_VIBE_VERSION=2.19.1
  mkdir -p "$TMP/novibe"
  ln -s "$TMP/bin/tmux" "$TMP/novibe/tmux"
  refused_before_launch "no vibe on PATH" 1 - "$R" "no 'vibe' executable on PATH" VIBE_HOME="$TMP/vh3" PATH="$TMP/novibe:/usr/bin:/bin"
  mkdir -p "$TMP/vh4"
  printf '[session_logging]\nsave_dir = "%s"\n' "$TMP/elsewhere" > "$TMP/vh4/config.toml"
  refused_before_launch "a save_dir outside VIBE_HOME" 1 - "$R" "which is OUTSIDE the isolated VIBE_HOME" VIBE_HOME="$TMP/vh4"
fi

# --- 3. a hole in the journal fails the run ------------------------------------
if want_section gap; then
  echo "== a journal gap: exit 4, and the driver says why =="
  GST="$TMP/gap-staging"
  rc="$(run_driver "$GST" '[{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"},{"type":"sleep","seconds":2}]' VIBE_HOME="$TMP/vh-gap" FAKE_VIBE_GAP=1)"
  check "the run exits 4" "4" "$rc"
  check "driver.exit-reason names the gap" "nonzero(4)" "$(cat "$GST/driver.exit-reason" 2>/dev/null)"
  grep -q "JOURNAL GAP in session $SID" "$GST/run.err" && grep -q "continues at record 15, but the next archived segment is 0000000000000016" "$GST/run.err" \
    && pass "the gap is named: record 15 expected, segment 0016 found" \
    || fail "the gap is named — stderr: $(grep -A2 'JOURNAL GAP' "$GST/run.err" | tr '\n' ' ' | cut -c1-240)"
fi

# --- 4. two new stores are refused, not guessed between ---------------------------
if want_section twostores; then
  echo "== two new stores: exit 2, and the driver says why =="
  TST="$TMP/twostores-staging"
  rc="$(run_driver "$TST" '[{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"}]' VIBE_HOME="$TMP/vh-two" FAKE_VIBE_SECOND_STORE=1)"
  check "two new stores: exit 2" "2" "$rc"
  check "two new stores: driver.exit-reason is a driver fault" "nonzero(2)" "$(cat "$TST/driver.exit-reason" 2>/dev/null)"
  grep -q "refusing to guess this slot's session store" "$TST/run.err" \
    && pass "two new stores: the refusal is named" \
    || fail "two new stores: the refusal is named — stderr: $(grep 'wait_turn' "$TST/run.err" | tr '\n' ' ' | cut -c1-200)"
fi

# --- 5–8. slash steps, four sections so a mutation runs only the one it targets
if want_section slash-lint; then
  echo "== slash: recipe-lint's reading of the driver =="
  # recipe-lint gates a recording on these readings of the driver's source: a
  # step type missing from DRIVE_ELICITS is a semantic_gap, an arm whose body
  # names not_implemented is a stub, not a handled type, and with
  # DRIVE_SLASH_REQUIRES_STEP_TYPE=true a send whose text starts with "/" is a
  # semantic_gap — the slash step is the one refuse_unstaged_slashes reads.
  # shellcheck source=../../../tools/onboarding-factory/scripts/lib/recipe-lint.sh
  . "$ROOT/tools/onboarding-factory/scripts/lib/recipe-lint.sh"
  grep -qx slash <<<"$(driver_elicits_from_file "$DRIVER")" \
    && pass "slash: recipe-lint reads slash as a step type the driver elicits" \
    || fail "slash: recipe-lint reads slash as a step type the driver elicits — got: $(driver_elicits_from_file "$DRIVER" | tr '\n' ' ')"
  grep -qx slash <<<"$(driver_step_types_from_file "$DRIVER")" \
    && pass "slash: recipe-lint reads slash as a dispatched arm, not a stub" \
    || fail "slash: recipe-lint reads slash as a dispatched arm, not a stub — got: $(driver_step_types_from_file "$DRIVER" | tr '\n' ' ')"
  check "slash: recipe-lint requires a slash to use the slash step, not a send" \
    "true" "$(driver_slash_requires_step_type "$DRIVER")"
fi

if want_section slash-typed; then
  echo "== slash: typed into the pane, no turn expected =="
  SST="$TMP/slash-staging"
  rc="$(run_driver "$SST" '[{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"},{"type":"slash","text":"/help"},{"type":"slash","text":"/status"},{"type":"wait_turn"},{"type":"slash","text":"/compact keep the decisions"},{"type":"slash","text":"/model"}]' VIBE_HOME="$TMP/vh-slash")"
  check "slash: driver exits 0" "0" "$rc"
  check "slash: driver.exit-reason is ok" "ok" "$(cat "$SST/driver.exit-reason" 2>/dev/null)"
  # The first send is the launch positional, so the pane's keys are the four
  # probed slashes alone, each as literal text (-l), then Enter. /compact
  # carries an argument: the staging check reads only its command word.
  sname="$(sed -n 's/.*tmux started: \([^ ]*\) .*/\1/p' "$SST/run.err" | head -1)"
  check "slash: the pane got each slash as literal keys then Enter, and nothing else" \
    "-l -- /help|Enter|-l -- /status|Enter|-l -- /compact keep the decisions|Enter|-l -- /model|Enter|" "$(tr '\n' '|' 2>/dev/null < "$TMP/tmux/${sname:-none}.keys")"
  [[ "$(grep -c 'slash\[s1\]: .* (no turn expected)' "$SST/run.err")" == "4" ]] \
    && pass "slash: each slash is logged as expecting no turn" \
    || fail "slash: each slash is logged as expecting no turn — stderr: $(grep 'slash' "$SST/run.err" | tr '\n' ' ' | cut -c1-240)"
  # The stub always completes three turns, so a slash that raised the expected
  # count would still be satisfied; the second wait_turn's own expectation is
  # what shows the two slashes before it left the count alone. Only two sit
  # there, so a count they raised (to three) is met at once rather than
  # waited out.
  waits="$(grep -o 'wait_turn\[s1\]: count=[0-9]* (expected >= [0-9]*)' "$SST/run.err")"
  check "slash: the turn count is unaffected — both wait_turns expect one turn" \
    "(expected >= 1)|(expected >= 1)|" "$(grep -o '(expected >= [0-9]*)' <<<"$waits" | tr '\n' '|')"
  check "slash: /compact is waited for — it landed before the next slash was typed" \
    "landed,/model" "$(sed -n -e 's/.*\/compact landed.*/landed/p' -e 's/.*slash\[s1\]: \(\/model\) .*/\1/p' "$SST/run.err" | paste -sd, -)"
  check "slash: the driver says that the landing of the other three is not verified" \
    "/help /status /model " "$(sed -n 's/.*slash\[s1\]: \(\/[a-z]*\) .*landing not verified.*/\1/p' "$SST/run.err" | tr '\n' ' ')"
  # The 1-6 and 2-7 recipes in one: /rewind's picker driven by keys, and a
  # /goal with its objective as the last step but a sleep.
  SST="$TMP/slash-rewind-staging"
  rc="$(run_driver "$SST" '[{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"},{"type":"slash","text":"/rewind"},{"type":"keys","keys":"Enter"},{"type":"keys","keys":"C-c"},{"type":"send","text":"Reply with exactly the word: three"},{"type":"wait_turn"},{"type":"slash","text":"/goal say three numbers"},{"type":"sleep","seconds":0},{"type":"slash","text":"/goal clear"}]' VIBE_HOME="$TMP/vh-slash-rewind")"
  check "slash: a /rewind and a /goal are staged" "0,ok" "$rc,$(cat "$SST/driver.exit-reason" 2>/dev/null)"
  sname="$(sed -n 's/.*tmux started: \([^ ]*\) .*/\1/p' "$SST/run.err" | head -1)"
  check "slash: /rewind, its keys, the next send and /goal reach the pane in order" \
    "-l -- /rewind|Enter|Enter|C-c|-l -- Reply with exactly the word: three|Enter|-l -- /goal say three numbers|Enter|-l -- /goal clear|Enter|" "$(tr '\n' '|' 2>/dev/null < "$TMP/tmux/${sname:-none}.keys")"
  check "slash: the driver does not say of a /goal that no turn is expected" \
    "/rewind (no turn expected)|/goal say three numbers (Vibe runs turns of its own)|/goal clear (Vibe runs turns of its own)|" \
    "$(sed -n 's/.*slash\[s1\]: \(.*)\); landing not verified.*/\1/p' "$SST/run.err" | tr '\n' '|')"
fi

if want_section slash-landing; then
  echo "== slash: a /compact that did not take effect fails the run =="
  # compact_fails <label> <stderr-pattern> <script-json> [NAME=value…] — the
  # run must end as a driver fault (exit 2) for the named reason. 10 s: the
  # stub lays its own segments for about 2.4 s, a compaction takes 0.5 s, and
  # the cases that never land wait out the rest.
  compact_fails() {
    local label="$1" pat="$2" script="$3" st rc DRIVER_STUB_TIMEOUT_S=10
    shift 3
    st="$TMP/landing-$RANDOM"
    rc="$(run_driver "$st" "$script" VIBE_HOME="$TMP/vh-landing-$RANDOM" "$@")"
    if [[ "$rc" == 2 && "$(cat "$st/driver.exit-reason" 2>/dev/null)" == "nonzero(2)" ]] && grep -q -- "$pat" "$st/run.err"; then
      pass "$label"
    else
      fail "$label — rc=$rc, exit-reason=$(cat "$st/driver.exit-reason" 2>/dev/null), stderr: $(grep -E 'slash|compact' "$st/run.err" | tr '\n' ' ' | cut -c1-300)"
    fi
    LANDING_ERR="$st/run.err"
    return 0
  }
  S1='{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"}'
  NEVER="/compact never landed"
  compact_fails "slash: a /compact Vibe never journals fails the run" "$NEVER" \
    "[$S1,{\"type\":\"slash\",\"text\":\"/compact\"}]" FAKE_COMPACT=never
  compact_fails "slash: a compaction Vibe records as failed fails the run, by its error code" \
    "/compact failed: Context compaction failed (invalid_compaction_summary)" \
    "[$S1,{\"type\":\"slash\",\"text\":\"/compact\"}]" FAKE_COMPACT=failed
  compact_fails "slash: an earlier /compact's record, re-listed after the slash, is not the second's landing" "$NEVER" \
    "[$S1,{\"type\":\"slash\",\"text\":\"/compact\"},{\"type\":\"slash\",\"text\":\"/compact\"}]" FAKE_COMPACT=once
  check "slash: of those two, the first landed" "1" "$(grep -c '/compact landed' "$LANDING_ERR")"
  compact_fails "slash: a compaction journaled before the slash, after the last wait_turn, is not its landing" "$NEVER" \
    "[$S1,{\"type\":\"slash\",\"text\":\"/status\"},{\"type\":\"slash\",\"text\":\"/compact\"}]" FAKE_COMPACT=never FAKE_COMPACT_ON_STATUS=1
  [[ -f "$TMP/lay-compact.err" ]] && fail "slash: $(cat "$TMP/lay-compact.err")"
fi

if want_section slash-refuse; then
  echo "== slash: refused before launch, nothing typed =="
  # Only the probed slashes are staged; the rest are refused whatever they do.
  # /clear chains a second session (probed), /new is its alias, /branch was
  # never typed on 3.x, and /loop's turns come on a timer. Every refusal names
  # both reasons, so one pattern covers the four.
  for cmd in /clear /new /branch /loop; do
    refused_before_launch "slash: $cmd is refused before launch" 3 "nonzero(3)" \
      '[{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"},{"type":"slash","text":"'"$cmd"'"},{"type":"send","text":"Reply with exactly the word: fresh"},{"type":"wait_turn"}]' \
      "slash '$cmd' is not staged for mistral-vibe-v3.*binds no slot for a chained session yet; /loop's turns come on a timer" \
      VIBE_HOME="$TMP/vh-slash-$RANDOM"
  done
  refused_before_launch "slash: a slash with an argument is refused by its command word" 3 "nonzero(3)" \
    '[{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"},{"type":"slash","text":"/clear now"},{"type":"wait_turn"}]' \
    "slash '/clear' is not staged" VIBE_HOME="$TMP/vh-slash-$RANDOM"
  S1='{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"}'
  # Vibe 3.1.5 sends a slash typed behind whitespace to the model as a prompt.
  refused_before_launch "slash: a text that does not start with / is refused before launch" 3 "nonzero(3)" \
    "[$S1,{\"type\":\"slash\",\"text\":\" /help\"}]" \
    "slash text ' /help' does not start with '/'" VIBE_HOME="$TMP/vh-slash-$RANDOM"
  refused_before_launch "slash: an argument Vibe would ignore is refused before launch" 3 "nonzero(3)" \
    "[$S1,{\"type\":\"slash\",\"text\":\"/model some-other-model\"}]" \
    "slash '/model' was not seen to take an argument" VIBE_HOME="$TMP/vh-slash-$RANDOM"
  refused_before_launch "slash: a slash right after the launch send is refused before launch" 3 "nonzero(3)" \
    '[{"type":"send","text":"Reply with exactly the word: ok"},{"type":"slash","text":"/compact"},{"type":"wait_turn"}]' \
    "slash '/compact' has no wait_turn since the last send" VIBE_HOME="$TMP/vh-slash-$RANDOM"
  refused_before_launch "slash: a slash after a later unwaited send is refused before launch" 3 "nonzero(3)" \
    "[$S1,{\"type\":\"send\",\"text\":\"two\"},{\"type\":\"sleep\",\"seconds\":0},{\"type\":\"slash\",\"text\":\"/compact\"},{\"type\":\"wait_turn\"}]" \
    "slash '/compact' has no wait_turn since the last send" VIBE_HOME="$TMP/vh-slash-$RANDOM"
  # A /goal's turns complete without a send and one may be running at any
  # moment, so only a sleep or another /goal may stand behind one.
  while IFS='|' read -r what step; do
    refused_before_launch "slash: after a /goal, $what is refused before launch" 3 "nonzero(3)" \
      "[$S1,{\"type\":\"slash\",\"text\":\"/goal say three numbers\"},{\"type\":\"sleep\",\"seconds\":0},$step]" \
      "after a /goal, whose own turns complete without a send" VIBE_HOME="$TMP/vh-slash-$RANDOM"
  done <<'ROWS'
send|{"type":"send","text":"two"}
wait_turn|{"type":"wait_turn"}
interrupt|{"type":"interrupt"}
slash|{"type":"slash","text":"/compact"}
keys|{"type":"keys","keys":"C-c"}
exit_clean|{"type":"exit_clean"}
ROWS
  # A probed slash is still refused when the first step is not a plain send,
  # which is what makes the launch bare. FAKE_TMUX_PANE: see the stub tmux.
  bare_launch_refused() { # <label> <script-json>
    refused_before_launch "slash: $1" 3 "nonzero(3)" "$2" \
      "slash '/help' would be typed into a bare-launched TUI" \
      VIBE_HOME="$TMP/vh-slash-$RANDOM" FAKE_TMUX_PANE="Type /help for more information"
  }
  bare_launch_refused "a slash as the first step is refused before launch" \
    '[{"type":"slash","text":"/help"},{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"}]'
  bare_launch_refused "a slash after a leading sleep is refused before launch" \
    '[{"type":"sleep","seconds":0},{"type":"slash","text":"/help"},{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"}]'
  bare_launch_refused "a slash after a ! shell escape is refused before launch" \
    '[{"type":"send","text":"!true"},{"type":"slash","text":"/help"},{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"}]'
  bare_launch_refused "a slash after a send that a leading sleep keeps off the launch is refused" \
    '[{"type":"sleep","seconds":0},{"type":"send","text":"Reply with exactly the word: ok"},{"type":"wait_turn"},{"type":"slash","text":"/help"}]'
  for step in restart resume start_session; do
    refused_before_launch "slash: a slash in a recipe with a $step is refused before launch" 3 "nonzero(3)" \
      "[$S1,{\"type\":\"slash\",\"text\":\"/help\"},{\"type\":\"$step\"}]" \
      "slash '/help' in a recipe that relaunches vibe" VIBE_HOME="$TMP/vh-slash-$RANDOM"
  done

  echo "== slash: a script jq cannot parse aborts before launch =="
  # refuse_unstaged_slashes reads the script before the launch; a script it
  # cannot read must not pass as one with no slashes.
  refused_before_launch "slash: a script jq cannot parse aborts before launch, as a driver fault" nonzero "nonzero(2)" \
    'not json [' "aborted before the epilogue" \
    VIBE_HOME="$TMP/vh-slash-$RANDOM" FAKE_TMUX_PANE="Type /help for more information"
fi

# --- session lifetimes, against vibe-live ------------------------------------------
if [[ "$ONLY" == life-lint ]]; then
  echo "== lifetimes: recipe-lint's reading of the driver =="
  # shellcheck source=../../../tools/onboarding-factory/scripts/lib/recipe-lint.sh
  . "$ROOT/tools/onboarding-factory/scripts/lib/recipe-lint.sh"
  LIFE="exit_clean restart resume sigkill start_session"
  in_order() { grep -xE "${LIFE// /|}" | sort | paste -sd' ' -; }
  check "lifetimes: recipe-lint reads all five steps as elicited" "$LIFE" "$(driver_elicits_from_file "$DRIVER" | in_order)"
  check "lifetimes: recipe-lint reads all five steps as dispatched, not stubs" "$LIFE" "$(driver_step_types_from_file "$DRIVER" | in_order)"
  grep -qx reset_session <<<"$(driver_elicits_from_file "$DRIVER")" \
    && fail "lifetimes: reset_session, still a stub, is not elicited" \
    || pass "lifetimes: reset_session, still a stub, is not elicited"
fi

# live_run <name> <script-json> [NAME=value…] — run the driver on vibe-live in
# a VIBE_HOME and a run cwd of its own, with a budget of LIFE_BUDGET_S. Sets LST (staging), LRC (exit code) and
# LCWD (the run cwd, resolved as the driver resolves it).
live_run() {
  local name="$1" script="$2" DRIVER_STUB_TIMEOUT_S="${LIFE_BUDGET_S:-30}"; shift 2
  LST="$TMP/$name"; mkdir -p "$LST-cwd"
  LCWD="$(cd "$LST-cwd" && pwd -P)"
  rm -f "$TMP"/live.*
  LRC="$(run_driver "$LST" "$script" VIBE_HOME="$TMP/vh-$name" IRRLICHT_ONBOARD_CWD="$LST-cwd" FAKE_VIBE_LIVE=1 "$@")"
}
# live_prompts — per line of session.uuids, the prompts in the transcript that
# transcript.paths names on the same line: "a,b|c|".
live_prompts() {
  local p
  while IFS= read -r p; do
    printf '%s|' "$(jq -r '.payload.prompt // empty' "$p" 2>/dev/null | paste -sd, -)"
  done < "$LST/transcript.paths"
}
live_ids_match() { # every id is its transcript's directory, and no two are equal
  paste -d'|' "$LST/session.uuids" "$LST/transcript.paths" | while IFS='|' read -r id p; do
    [[ -n "$id" && "$(basename "$(dirname "$p")")" == "$id" ]] && echo "$id"
  done | sort -u | grep -c .
}
lines_in() { cat "$1" 2>/dev/null | grep -c . || true; }   # 0 for a missing file
LP='{"type":"send","text":"one"},{"type":"wait_turn"}'

if [[ "$ONLY" == life-end ]]; then
  echo "== lifetimes: a clean exit, a SIGKILL when idle, a SIGKILL mid-turn =="
  live_run life-end "[$LP,{\"type\":\"exit_clean\"},{\"type\":\"restart\"},{\"type\":\"send\",\"text\":\"two\"},{\"type\":\"wait_turn\"},{\"type\":\"sigkill\"},{\"type\":\"restart\"},{\"type\":\"send\",\"text\":\"slow three\"},{\"type\":\"sleep\",\"seconds\":1},{\"type\":\"sigkill\"}]"
  check "life-end: driver exits 0" "0" "$LRC"
  check "life-end: three sessions, each beside its own transcript" "3" "$(live_ids_match)"
  check "life-end: each session's transcript holds its own prompt, in run order" "one|two|slow three|" "$(live_prompts)"
  check "life-end: each restart ran in a cwd of its own" "$LCWD $LCWD-2 $LCWD-3" "$(cut -d'|' -f1 "$TMP/live.launches" | paste -sd' ' -)"
  check "life-end: one vibe quit by itself, on /exit" "1" "$(lines_in "$TMP/live.exited")"
  check "life-end: the other two died without a signal they could catch" "0" "$(lines_in "$TMP/live.signalled")"
  check "life-end: the segment layout is beside every transcript" "3" \
    "$(while IFS= read -r p; do [[ -s "$(dirname "$p")/segments.json" ]] && echo x; done < "$LST/transcript.paths" | grep -c x)"
fi

if [[ "$ONLY" == life-killed ]]; then
  echo "== lifetimes: --resume after a turn that a sigkill cut short =="
  live_run life-killed "[$LP,{\"type\":\"send\",\"text\":\"slow two\"},{\"type\":\"sleep\",\"seconds\":1},{\"type\":\"sigkill\"},{\"type\":\"resume\"},{\"type\":\"send\",\"text\":\"three\"},{\"type\":\"wait_turn\"}]"
  check "life-killed: driver exits 0" "0" "$LRC"
  check "life-killed: the last wait counts the killed turn, which the resume finished" "1" "$(grep -c 'count=3 (expected >= 3)' "$LST/run.err")"
  check "life-killed: one session, with all three prompts" "1 one,slow two,three|" "$(lines_in "$LST/session.uuids") $(live_prompts)"
fi

if [[ "$ONLY" == life-resume ]]; then
  echo "== lifetimes: --resume goes on in the same session =="
  live_run life-resume "[$LP,{\"type\":\"exit_clean\"},{\"type\":\"resume\"},{\"type\":\"send\",\"text\":\"two\"},{\"type\":\"wait_turn\"}]"
  check "life-resume: driver exits 0" "0" "$LRC"
  check "life-resume: one session, with both turns in one gapless transcript" "1 one,two|" "$(lines_in "$LST/session.uuids") $(live_prompts)"
  check "life-resume: the second launch named that session, in the same cwd" \
    "$LCWD|--trust --approval-policy ask --resume $(cat "$LST/session.uuid" 2>/dev/null)" "$(sed -n 2p "$TMP/live.launches")"
  grep -q 'wait_turn\[s1\]: count=2 (expected >= 2)' "$LST/run.err" \
    && pass "life-resume: the turn after it is the session's second" \
    || fail "life-resume: the turn after it is the session's second — $(grep 'wait_turn' "$LST/run.err" | tail -1)"
  check "life-resume: the slot's pane log keeps both lifetimes" "2" "$(lines_in "$LST/driver.log.stdout.1")"
fi

if [[ "$ONLY" == life-beside ]]; then
  echo "== lifetimes: a second session beside the first, in one cwd =="
  live_run life-beside "[$LP,{\"type\":\"start_session\"},{\"type\":\"send\",\"text\":\"two\"},{\"type\":\"wait_turn\"},{\"type\":\"send\",\"text\":\"three\",\"session\":1},{\"type\":\"wait_turn\",\"session\":1}]"
  check "life-beside: driver exits 0" "0" "$LRC"
  check "life-beside: two sessions, each beside its own transcript" "2" "$(live_ids_match)"
  check "life-beside: session 1 took the third prompt, session 2 the second" "one,three|two|" "$(live_prompts)"
  check "life-beside: both ran in the run's cwd" "$LCWD $LCWD" "$(cut -d'|' -f1 "$TMP/live.launches" | paste -sd' ' -)"
fi

# life_fails <label> <want-rc> <want-exit-reason> <stderr-pattern> <budget-s>
#            <script-json> [NAME=value…]
# Those cases wait their whole <budget seconds> out, and the launches before the
# failure must fit in it too: with 4 to 8 s they failed on a loaded host.
life_fails() {
  local label="$1" want_rc="$2" want_reason="$3" pat="$4" LIFE_BUDGET_S="$5" script="$6"
  shift 6
  live_run "life-fail-$RANDOM" "$script" "$@"
  if [[ "$LRC" == "$want_rc" && "$(cat "$LST/driver.exit-reason" 2>/dev/null)" == "$want_reason" ]] && grep -q -- "$pat" "$LST/run.err"; then
    pass "$label"
  else
    fail "$label — rc=$LRC, exit-reason=$(cat "$LST/driver.exit-reason" 2>/dev/null), stderr: $(grep -v 'archiver' "$LST/run.err" | tail -3 | tr '\n' ' ' | cut -c1-300)"
  fi
  return 0
}

if [[ "$ONLY" == life-exit ]]; then
  echo "== lifetimes: an /exit vibe ignores fails the run =="
  # 15 s: DRIVE_EXIT_CLEAN_CAP_S, which the driver waits out.
  life_fails "life-fail: a vibe that ignores /exit" 2 "nonzero(2)" "exit_clean\[s1\]: FAILED" 40 \
    "[$LP,{\"type\":\"exit_clean\"},{\"type\":\"restart\"}]" FAKE_VIBE_NO_EXIT=1
  check "life-fail: no step ran after it" "1" "$(lines_in "$TMP/live.launches")"
  life_fails "life-fail: an exit_clean on a vibe that is already gone" 2 "nonzero(2)" "exit_clean\[s1\]: FAILED .* was gone before /exit" 20 \
    "[$LP,{\"type\":\"sigkill\"},{\"type\":\"exit_clean\"}]"
fi

if [[ "$ONLY" == life-kill ]]; then
  echo "== lifetimes: a sigkill that killed nothing fails the run =="
  life_fails "life-fail: a sigkill with no pane to kill" 2 "nonzero(2)" "sigkill\[s1\]: FAILED .* has no pane" 20 \
    "[$LP,{\"type\":\"sigkill\"}]" FAKE_TMUX_PANE_PID=none
  # A zombie answers kill -0 until its parent reaps it: a pid that outlives a
  # kill -9.
  perl -e '$| = 1; my $p = fork; exit 0 unless $p; print "$p\n"; sleep 60' > "$TMP/zombie.pid" &
  zparent=$!
  for (( i = 0; i < 100; i++ )); do [[ -s "$TMP/zombie.pid" ]] && break; sleep 0.05; done
  life_fails "life-fail: a pid that outlives kill -9" 2 "nonzero(2)" "sigkill\[s1\]: FAILED .* is still there" 20 \
    "[$LP,{\"type\":\"sigkill\"}]" FAKE_TMUX_PANE_PID="$(cat "$TMP/zombie.pid")"
  kill "$zparent" 2>/dev/null; wait "$zparent" 2>/dev/null
fi

if [[ "$ONLY" == life-ready ]]; then
  echo "== lifetimes: a relaunch that never got ready fails the run =="
  life_fails "life-fail: a restarted vibe that never takes keys" 1 "readiness_timeout" "launch\[s2\]: the pane never showed 'Type /help' without 'Initializing'" 15 \
    "[$LP,{\"type\":\"restart\"},{\"type\":\"send\",\"text\":\"two\"}]" FAKE_VIBE_STUCK=1
  life_fails "life-fail: a --resume that did not reopen the session" 1 "readiness_timeout" "launch\[s1\]: the pane never showed 'Resumed session" 15 \
    "[$LP,{\"type\":\"exit_clean\"},{\"type\":\"resume\"},{\"type\":\"send\",\"text\":\"two\"},{\"type\":\"wait_turn\"}]" FAKE_VIBE_RESUME_FRESH=1
fi

if [[ "$ONLY" == life-unbound ]]; then
  echo "== lifetimes: a session the run could not name fails it =="
  # Every step binds its slot first, through one bind_before; two stand for all.
  for step in exit_clean restart; do
    life_fails "life-fail: $step on a session that had no prompt" 2 "nonzero(2)" "$step\[s1\]: no session store to bind" 10 \
      "[{\"type\":\"sleep\",\"seconds\":0},{\"type\":\"$step\"}]"
  done
  life_fails "life-fail: a last session that had no prompt" 2 "nonzero(2)" "slot 2 of 2 has no session store" 15 \
    "[$LP,{\"type\":\"start_session\"}]"
fi

if [[ -z "$ONLY" ]]; then
  life_pids=()
  for section in "${LIFE_SECTIONS[@]}"; do
    DRIVER_STUB_ONLY="$section" "$BASH" "$HERE/driver-stub_test.sh" > "$TMP/$section.out" 2>&1 &
    life_pids+=("$!")
  done
  for i in "${!LIFE_SECTIONS[@]}"; do
    section="${LIFE_SECTIONS[$i]}"
    rc=0; wait "${life_pids[$i]}" || rc=$?
    grep -v '^driver-stub_test: ' "$TMP/$section.out"
    # No PASS line means it checked nothing, whatever it exited with.
    if [[ "$rc" != 0 ]] || ! grep -q '^  PASS: ' "$TMP/$section.out"; then
      fail "section $section — exit $rc, last line: $(tail -1 "$TMP/$section.out")"
    fi
  done
fi

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "driver-stub_test: ALL PASS"
else
  echo "driver-stub_test: $fails FAILED" >&2
  exit 1
fi
