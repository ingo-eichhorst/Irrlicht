#!/usr/bin/env bash
# driver-stub_test.sh — run the mistral-vibe-v3 driver end to end against a
# stub `vibe` and a stub `tmux`, no model and no credential. Plain bash, run
# directly or via tools/onboarding-factory/scripts/smoke-test.sh.
#
# What a live recording cannot cheaply tell you, and this can:
#   - the journal archive: the stub replays the #2188 capture's four committed
#     journal segments (core/adapters/inbound/agents/vibe/testdata/vibe-3.1.5/)
#     the way Vibe 3.1.5 wrote them — one at a time, the segment before the
#     previous one unlinked as each new one appears — so by the end the live
#     journal holds two segments, and the transcript the driver hands the rig
#     must still be all four, byte for byte;
#   - the turn count over that archive (three completed turns, the fourth
#     interrupted), which the driver's wait_turn blocks on;
#   - the staging contract: session.uuid is the unified/<id> folder, and
#     transcript.path is the merged journal;
#   - that a subagent's child-* store and a store that existed before the run
#     are neither bound nor archived;
#   - the launch: the absolute vibe the driver probed, with the env prefix the
#     tmux pane needs (VIBE_HOME, IRRLICHT_BIND_ADDR, PATH);
#   - that the archiver does not outlive the driver;
#   - every refusal before launch: no VIBE_HOME, a relative one, no vibe on
#     PATH, a 2.x vibe, and a save_dir outside the isolated home.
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
CORPUS="$ROOT/core/adapters/inbound/agents/vibe/testdata/vibe-3.1.5/unified/6fa8ed43-24d0-e578-676b-b084370488a3/journal"
SID="6fa8ed43-24d0-e578-676b-b084370488a3"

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
  rm -rf "$TMP"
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
printf '%s\n' "$0" "$@" > "$FAKE_STATE/vibe.argv"
env > "$FAKE_STATE/vibe.env"
u="$VIBE_HOME/logs/session/unified"
j="$u/$FAKE_SID/journal"
mkdir -p "$j" "$u/child-d21b4c8ff71a3c91b862ce47/journal"
printf '{"working_directory":"%s"}\n' "$PWD" > "$u/$FAKE_SID/meta.json"
cp "$FAKE_CORPUS/0000000000000001.jsonl" "$u/child-d21b4c8ff71a3c91b862ce47/journal/0000000000000001.jsonl"
laid=()
while IFS= read -r seg; do
  cp "$seg" "$j/.tmp" && mv "$j/.tmp" "$j/$(basename "$seg")"
  laid+=("$(basename "$seg")")
  n=${#laid[@]}
  (( n >= 3 )) && rm -f "$j/${laid[$((n - 3))]}"
  sleep 0.6
done < <(find "$FAKE_CORPUS" -maxdepth 1 -name '*.jsonl' | sort)
echo done > "$FAKE_STATE/vibe.laid"
exec sleep 600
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
    ( cd "$cwd" && PATH="$FAKE_SERVER_PATH" exec "$@" ) </dev/null >/dev/null 2>&1 &
    echo $! > "$d/$name.pid"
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
  pipe-pane)    exit 0 ;;
  capture-pane) exit 0 ;;
  send-keys)    printf '%s\n' "$*" >> "$d/$target.keys"; exit 0 ;;
  list-panes)   alive && cat "$pidf"; exit 0 ;;
esac
STUB
chmod +x "$TMP/bin/vibe" "$TMP/server-bin/vibe" "$TMP/bin/tmux"

export FAKE_STATE="$TMP" FAKE_SID="$SID" FAKE_CORPUS="$CORPUS"
export FAKE_SERVER_PATH="$TMP/server-bin:/usr/bin:/bin"
BASE_PATH="$TMP/bin:$PATH"

# run_driver <staging> <script-json> [NAME=value…] — run the driver with a
# budget of its own (DRIVER_STUB_TIMEOUT_S, 30 s by default; the mutation
# fixture lowers it, since three of its mutations leave the driver waiting out
# the whole budget) and echo its exit code. An inherited VIBE_HOME is dropped
# first; the assignments given here, PATH included, win over the defaults.
run_driver() {
  local staging="$1" script="$2"; shift 2
  mkdir -p "$staging"
  echo '{}' > "$staging/settings.json"
  env -u VIBE_HOME PATH="$BASE_PATH" IRRLICHT_BIND_ADDR=127.0.0.1:7899 "$@" \
    bash "$DRIVER" "$staging" "unused-uuid" "${DRIVER_STUB_TIMEOUT_S:-30}" "$staging/settings.json" "$script" \
    > "$staging/run.out" 2> "$staging/run.err"
  echo $?
}

new_sessions() { grep -c '^new-session' "$TMP/tmux/calls.log" 2>/dev/null || true; }

# --- 1. the end-to-end run -------------------------------------------------------
echo "== a three-turn run over rolling segments =="
VH="$TMP/vh"
mkdir -p "$VH/logs/session/unified/0aaaaaaa-pre-existing/journal"
cp "${segments[0]}" "$VH/logs/session/unified/0aaaaaaa-pre-existing/journal/0000000000000001.jsonl"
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
live="$(find "$VH/logs/session/unified/$SID/journal" -name '*.jsonl' | wc -l | tr -d ' ')"
check "the live journal kept only two segments (the shape the archive exists for)" "2" "$live"
cat "${segments[@]}" > "$TMP/want.jsonl"
if cmp -s "$TMP/want.jsonl" "$ST/vibe3-journal/$SID/transcript.jsonl"; then
  pass "the merged journal is all four segments, byte for byte"
else
  fail "the merged journal is all four segments, byte for byte — got $(wc -l < "$ST/vibe3-journal/$SID/transcript.jsonl" 2>/dev/null || echo 0) of $(wc -l < "$TMP/want.jsonl") lines"
fi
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
left=0
for p in "$TMP"/tmux/*.pid; do [[ -f "$p" ]] && kill -0 "$(cat "$p")" 2>/dev/null && left=$((left + 1)); done
check "no pane outlived the driver" "0" "$left"

# --- 2. refusals before launch ---------------------------------------------------
echo "== refusals: nothing is launched =="
refuses() { # <label> <stderr-pattern> <env assignments…>
  local label="$1" pat="$2" st before rc
  shift 2
  st="$TMP/refuse-$RANDOM"
  before="$(new_sessions)"
  rc="$(run_driver "$st" '[{"type":"send","text":"x"},{"type":"wait_turn"}]' "$@")"
  if [[ "$rc" == "1" && "$(new_sessions)" == "$before" ]] && grep -q -- "$pat" "$st/run.err"; then
    pass "$label"
  else
    fail "$label — rc=$rc, panes ${before} -> $(new_sessions), stderr: $(tr '\n' ' ' < "$st/run.err" | cut -c1-200)"
  fi
  return 0
}
refuses "no VIBE_HOME" "VIBE_HOME is required"
refuses "a relative VIBE_HOME" "VIBE_HOME must be absolute" VIBE_HOME=relative/vh
refuses "a 2.x vibe on PATH" "is not a 3.x Vibe" VIBE_HOME="$TMP/vh2" FAKE_VIBE_VERSION=2.19.1
mkdir -p "$TMP/novibe"
ln -s "$TMP/bin/tmux" "$TMP/novibe/tmux"
refuses "no vibe on PATH" "no 'vibe' executable on PATH" VIBE_HOME="$TMP/vh3" PATH="$TMP/novibe:/usr/bin:/bin"
mkdir -p "$TMP/vh4"
printf '[session_logging]\nsave_dir = "%s"\n' "$TMP/elsewhere" > "$TMP/vh4/config.toml"
refuses "a save_dir outside VIBE_HOME" "which is OUTSIDE the isolated VIBE_HOME" VIBE_HOME="$TMP/vh4"

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "driver-stub_test: ALL PASS"
else
  echo "driver-stub_test: $fails FAILED" >&2
  exit 1
fi
