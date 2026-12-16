#!/usr/bin/env bash
# steps_test.sh — drive_step_mark (steps.sh, #2223) against a stub tmux.
#
# What a live driver gets from it, minus the agent: one JSON line per step in
# $STAGING/driver-steps.jsonl, a pane snapshot per step when there is a pane,
# a null pane and the reason when there is none or the capture fails, and never
# a non-zero return or an abort under `set -euo pipefail`, the driver's mode.
# The real-driver proofs are replaydata/agents/mistral-vibe-v3/
# driver-stub_test.sh (tmux pane) and tools/onboarding-factory/scripts/lib/
# opencode-v2-driver_test.sh (no pane).
set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
command -v jq >/dev/null || { echo "steps_test: jq is required" >&2; exit 2; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — expected [$2] got [$3]"; fails=$((fails + 1)); return 0; }
assert_eq() { [[ "$2" == "$3" ]] && pass "$1" || fail "$1" "$2" "$3"; return 0; }

# A stub tmux: capture-pane -t <target> prints "pane of <target>" for any
# target but "missing", which fails the way tmux does for a pane that is gone.
mkdir -p "$TMP/bin"
cat > "$TMP/bin/tmux" <<'STUB'
#!/usr/bin/env bash
[[ "$1" == capture-pane ]] || { echo "stub tmux: unexpected $*" >&2; exit 2; }
shift
while [[ $# -gt 0 ]]; do case "$1" in -t) t="$2"; shift 2 ;; *) shift ;; esac; done
if [[ "$t" == missing ]]; then echo "can't find pane: missing" >&2; exit 1; fi
printf 'pane of %s\nsecond line\n' "$t"
STUB
chmod +x "$TMP/bin/tmux"

# run_marks <name> <bash-body>: sources steps.sh in a fresh `set -euo pipefail`
# shell, the mode every driver runs in, with STAGING=$TMP/<name>, then runs the
# body and prints "after" — so a mark that aborted the shell shows as a missing
# "after", not as a quiet pass.
run_marks() {
  local name="$1" body="$2"
  mkdir -p "$TMP/$name"
  PATH="$TMP/bin:$PATH" STAGING="$TMP/$name" bash -c "set -euo pipefail; source '$DIR/steps.sh'; $body; echo after" \
    > "$TMP/$name.out" 2> "$TMP/$name.err"
  echo "$?"
}

echo "== a pane per step, numbered, with the slot =="
rc="$(run_marks a 'ACTIVE=1; drive_step_mark send pane-1; drive_step_mark wait_turn pane-1; ACTIVE=2; drive_step_mark send pane-2')"
L="$TMP/a/driver-steps.jsonl"
assert_eq "exit 0, and the shell ran on past every mark" "0 after" "$rc $(cat "$TMP/a.out")"
assert_eq "one line per mark" "3" "$(wc -l < "$L" | tr -d ' ')"
assert_eq "n, step and slot in order" "1 send 1|2 wait_turn 1|3 send 2" "$(jq -r '"\(.n) \(.step) \(.slot)"' "$L" | paste -sd'|' -)"
assert_eq "slot is a JSON number" "number" "$(jq -r '.slot | type' "$L" | sort -u)"
assert_eq "every ts_ms is 13 digits" "ok" "$(jq -r .ts_ms "$L" | awk '!/^[0-9]{13}$/ {bad=1} END {print bad ? "bad" : "ok"}')"
assert_eq "ts_ms never decreases" "ok" "$(jq -r .ts_ms "$L" | awk 'NR > 1 && $1 < last {bad=1} {last=$1} END {print bad ? "bad" : "ok"}')"
assert_eq "pane paths name n and step" "panes/001-send.txt panes/002-wait_turn.txt panes/003-send.txt" "$(jq -r .pane "$L" | paste -sd' ' -)"
assert_eq "the snapshot is that pane's capture" "pane of pane-2" "$(head -1 "$TMP/a/panes/003-send.txt")"
assert_eq "no pane_error on a good capture" "0" "$(jq -c 'select(has("pane_error"))' "$L" | grep -c . || true)"

echo "== no pane target: the line, no snapshot =="
rc="$(run_marks b 'drive_step_mark send ""; drive_step_mark sleep')"
L="$TMP/b/driver-steps.jsonl"
assert_eq "exit 0 and ran on" "0 after" "$rc $(cat "$TMP/b.out")"
assert_eq "pane null, slot null, reason given" 'null null no pane target|null null no pane target' "$(jq -r '"\(.pane) \(.slot) \(.pane_error)"' "$L" | paste -sd'|' -)"
assert_eq "no panes/ dir is created" "absent" "$([[ -e "$TMP/b/panes" ]] && echo present || echo absent)"

echo "== a capture that fails: the line, tmux's reason, no half-written snapshot =="
rc="$(run_marks c 'ACTIVE=1; drive_step_mark send missing; drive_step_mark send pane-1')"
L="$TMP/c/driver-steps.jsonl"
assert_eq "exit 0 and ran on" "0 after" "$rc $(cat "$TMP/c.out")"
assert_eq "the failed step: pane null, tmux's message" "null|can't find pane: missing" "$(jq -r 'select(.n == 1) | "\(.pane)|\(.pane_error)"' "$L")"
assert_eq "no file is left for the failed capture" "002-send.txt" "$(ls "$TMP/c/panes")"
assert_eq "the next step is still captured, numbered 2" "panes/002-send.txt" "$(jq -r 'select(.n == 2) | .pane' "$L")"

echo "== a step name cannot escape panes/ =="
rc="$(run_marks d 'drive_step_mark "../../x y" pane-1')"
assert_eq "exit 0 and ran on" "0 after" "$rc $(cat "$TMP/d.out")"
assert_eq "the file name is sanitised, the step kept verbatim" "panes/001-______x_y.txt|../../x y" "$(jq -r '"\(.pane)|\(.step)"' "$TMP/d/driver-steps.jsonl")"
assert_eq "nothing was written outside staging" "absent" "$([[ -e "$TMP/x y.txt" || -e "$TMP/x" ]] && echo present || echo absent)"

echo "== no tmux on PATH: still a line, still no abort =="
# jq and tmux both come from Homebrew on the reference host, so the PATH here
# is a dir holding only jq (plus the system dirs, which carry no tmux).
mkdir -p "$TMP/e" "$TMP/jqonly"
ln -s "$(command -v jq)" "$TMP/jqonly/jq"
rc=0
PATH="$TMP/jqonly:/usr/bin:/bin" STAGING="$TMP/e" bash -c "set -euo pipefail; source '$DIR/steps.sh'; drive_step_mark send pane-1; echo after" \
  > "$TMP/e.out" 2> "$TMP/e.err" || rc=$?
if PATH="$TMP/jqonly:/usr/bin:/bin" command -v tmux >/dev/null; then
  fail "the no-tmux PATH really has no tmux" "no tmux" "$(PATH="$TMP/jqonly:/usr/bin:/bin" command -v tmux)"
fi
assert_eq "exit 0 and ran on" "0 after" "$rc $(cat "$TMP/e.out")"
assert_eq "the line says the capture failed" "null" "$(jq -r .pane "$TMP/e/driver-steps.jsonl" 2>/dev/null)"
assert_eq "…with a reason" "yes" "$(jq -r 'if (.pane_error // "") != "" then "yes" else "no" end' "$TMP/e/driver-steps.jsonl" 2>/dev/null)"

echo "== a step log that cannot be written: warned, never aborted =="
mkdir -p "$TMP/g"
: > "$TMP/g/driver-steps.jsonl"
chmod 444 "$TMP/g/driver-steps.jsonl"
rc="$(run_marks g 'drive_step_mark send pane-1')"
chmod 644 "$TMP/g/driver-steps.jsonl"
assert_eq "exit 0 and ran on" "0 after" "$rc $(cat "$TMP/g.out")"
assert_eq "the failure is a warning on stderr" "drive_step_mark: WARNING" "$(grep -o 'drive_step_mark: WARNING' "$TMP/g.err" | head -1)"

echo "== no STAGING dir: a no-op, never a stray file =="
rc=0
( cd "$TMP" && PATH="$TMP/bin:$PATH" STAGING="" bash -c "set -euo pipefail; source '$DIR/steps.sh'; drive_step_mark send pane-1; echo after" ) > "$TMP/f.out" 2>&1 || rc=$?
assert_eq "exit 0 and ran on" "0 after" "$rc $(cat "$TMP/f.out")"
assert_eq "no driver-steps.jsonl appeared in the cwd" "absent" "$([[ -e "$TMP/driver-steps.jsonl" ]] && echo present || echo absent)"

echo "== the ms clock on this host =="
# shellcheck source=steps.sh
source "$DIR/steps.sh"
assert_eq "_drive_steps_now_ms is 13 digits here" "ok" "$([[ "$(_drive_steps_now_ms)" =~ ^[0-9]{13}$ ]] && echo ok || echo "bad: $(_drive_steps_now_ms)")"

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "steps_test: ALL PASS"
else
  echo "steps_test: $fails FAILED" >&2
  exit 1
fi
