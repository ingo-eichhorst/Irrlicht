#!/usr/bin/env bash
# promote-known-failing_test.sh — runs the real tools/promote-recording.sh on a
# cell that declares known_failing, in a throwaway repository, and reads what the
# person recording gets to see: the exit code, stderr, and what is in the tree.
# atomic-promote_test.sh covers the library's return codes; this covers what the
# script makes of them.
#
# `go` is a stub on PATH, so no validator is compiled: each case says whether
# the phases pass.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$DIR/../../../.." && pwd)"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/irr-promote-kf.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "  PASS: $1"; }
fail() { echo "  FAIL: $1 — $2"; fails=$((fails + 1)); }
assert_eq() { [[ "$3" == "$2" ]] && pass "$1" || fail "$1" "expected [$2] got [$3]"; }
assert_says() {
  grep -qF -- "$2" "$TMP/err" && pass "$1" || fail "$1" "stderr has no [$2]: $(cat "$TMP/err")"
}

# --- a repository holding the real script and its real libraries ----------
REPO="$TMP/repo"
mkdir -p "$REPO/tools/onboarding-factory/scripts/lib" "$TMP/bin"
cp "$ROOT/tools/promote-recording.sh" "$REPO/tools/"
for lib in "$DIR"/*.sh; do
  [[ "$lib" == *_test.sh ]] || cp "$lib" "$REPO/tools/onboarding-factory/scripts/lib/"
done
git init -q "$REPO" || { echo "promote-known-failing_test: git init failed" >&2; exit 1; }

cat > "$TMP/bin/go" <<'STUB'
#!/usr/bin/env bash
case "$*" in
  *cmd/expected-validate*)
    if [[ "$PHASES" == pass ]]; then echo '{"pass":true,"summary":"4/4 phases passed"}'; exit 0; fi
    echo '{"pass":false,"summary":"3/4 phases passed"}'; exit 1 ;;
  *cmd/of\ hookcheck*) echo '{"declares_hooks":false,"has_hook_event":false}' ;;
  *) echo "stub go: unexpected argv: $*" >&2; exit 99 ;;
esac
STUB
chmod +x "$TMP/bin/go"

# new_cell <agent> <folder> <meta-json> — a cell with that spec and a staged run.
new_cell() {
  local cell="$REPO/replaydata/agents/$1/scenarios/$2"
  local staged="$TMP/staging-$2/replaydata/agents/$1/scenarios/$2"
  mkdir -p "$cell" "$staged"
  printf '%s\n' "$3" > "$cell/expected.jsonl"
  printf '{"scenario_id":"%s"}\n' "$2" > "$cell/metadata.json"
  printf '{"ts":"2026-01-01T00:00:00Z","kind":"transcript_new"}\n' > "$staged/events.jsonl"
  printf '{}\n' > "$staged/transcript.jsonl"
}

# promote <pass|fail> <agent> <folder> [option...] — sets rc; stderr in $TMP/err.
promote() {
  local phases="$1" agent="$2" folder="$3"; shift 3
  (cd "$REPO" && PATH="$TMP/bin:$PATH" PHASES="$phases" \
    bash tools/promote-recording.sh "$@" "$TMP/staging-$folder" "$agent" "$folder") >/dev/null 2>"$TMP/err"
  rc=$?
}
recordings() {
  find "$REPO/replaydata/agents/$1/scenarios/$2" -name manifest.json | wc -l | tr -d ' '
}

FLAGGED='{"schema_version":1,"known_failing":true}'

echo "== known_failing and every phase passes: refused, and the way out is named =="
new_cell demo metric-gap "$FLAGGED"
promote pass demo metric-gap
assert_eq "exits 4" 4 "$rc"
assert_eq "nothing is in the tree" 0 "$(recordings demo metric-gap)"
assert_says "names the gate that would refuse it" "tools/replay-fixtures.sh"
assert_says "reports the pass rate" "4/4 phases passed"
assert_says "says to drop the flag" "drop the flag"
assert_says "says the figure is named in the notes" "notes"

echo "== without the flag, the same staged run promotes =="
printf '{"schema_version":1}\n' > "$REPO/replaydata/agents/demo/scenarios/metric-gap/expected.jsonl"
promote pass demo metric-gap
assert_eq "exits 0" 0 "$rc"
assert_eq "one recording is in the tree" 1 "$(recordings demo metric-gap)"

echo "== known_failing and a phase fails: promoted with the notice (#1967) =="
new_cell demo phase-gap "$FLAGGED"
promote fail demo phase-gap
assert_eq "exits 0" 0 "$rc"
assert_eq "one recording is in the tree" 1 "$(recordings demo phase-gap)"
assert_says "prints the notice" "KNOWN-FAILING"

echo "== a Desktop run on a flagged cell is kept: the build grades cli-local only =="
new_cell claudecode desktop-gap "$FLAGGED"
staged="$TMP/staging-desktop-gap/replaydata/agents/claudecode/scenarios/desktop-gap"
printf '{"sessionId":"local_1","cliSessionId":"s1","cwd":"/w"}\n' > "$staged/desktop-registry.json"
printf '{"selected_environment":"Local","requested_workspace":"/w"}\n' > "$staged/desktop-environment.json"
printf '{"sessionId":"s1","cwd":"/w","entrypoint":"claude-desktop"}\n' > "$staged/transcript.jsonl"
printf '{"session_id":"s1","kind":"hook_received","hook_name":"Stop"}\n' > "$staged/hooks.jsonl"
printf '{"pid":7,"command":"claude"}\n' > "$staged/process.json"
printf '{"session_id":"s1","cwd":"/w","pid":7,"launcher":{"host_bundle_id":"com.anthropic.claudefordesktop"}}\n' \
  > "$staged/irrlicht-session.json"
promote pass claudecode desktop-gap --execution-profile desktop-local --desktop-app-version 1.0
assert_eq "exits 0" 0 "$rc"
assert_eq "one recording is in the tree" 1 "$(recordings claudecode desktop-gap)"
assert_says "still names the flag" "known_failing"

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "promote-known-failing_test: ALL PASS"
else
  echo "promote-known-failing_test: $fails FAILED" >&2
  exit 1
fi
