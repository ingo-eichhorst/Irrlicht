#!/usr/bin/env bash
# nightly-agents-run_test.sh — drives tools/nightly-agents-run.sh (#2231) in a
# scratch upstream and checkout, with a stand-in for the night it starts. It
# checks what the script promises: origin/main's newest commit, a worktree of its
# own that is gone afterwards, a named environment, and exit 2 when no copy could
# be made. (tools/lib/mutation-scope_test.sh has the same checks for its sibling.)
#
# Bash 3.2 compatible.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
RUN="$ROOT/tools/nightly-agents-run.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/nightly-agents-run.XXXXXX")" || exit 1
trap 'rm -rf "$TMP"' EXIT
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t GIT_CONFIG_GLOBAL=/dev/null

fails=0
check() { # <label> <want> <got>
  if [[ "$3" == "$2" ]]; then echo "  PASS: $1"; else echo "  FAIL: $1 — expected [$2] got [$3]"; fails=$((fails + 1)); fi
}
has() { # <label> <part> <got>
  if [[ "$3" == *"$2"* ]]; then echo "  PASS: $1"; else echo "  FAIL: $1 — expected [*$2*] got [$3]"; fails=$((fails + 1)); fi
}

UP="$TMP/upstream"; HC="$TMP/checkout"; LOG="$TMP/ran.log"
NIGHT=tools/onboarding-factory/scripts/nightly-scheduled.sh
mkdir -p "$TMP/bin" "$UP/${NIGHT%/*}"
printf '#!/bin/sh\nexit 99\n' > "$TMP/bin/bash"; chmod +x "$TMP/bin/bash" # the caller's bash, first on its PATH

# commit_night <label> <status>: a commit upstream whose night logs how it was
# started, dirties a tracked file, and answers <status>. The log's path is written
# in, because no variable may reach the night unnamed.
commit_night() {
  { printf 'log=%q; label=%s; status=%s\n' "$LOG" "$1" "$2"
    cat <<'EOS'
echo "$label args=$* cwd=$PWD bash=$(command -v bash) token=${ANTHROPIC_API_KEY-none} home=${CODEX_HOME-none} notify=${IRRLICHT_NIGHTLY_NOTIFY-none} annotate=${IRRLICHT_NIGHTLY_ANNOTATE-none} nights=${IRRLICHT_ONBOARD_NIGHTS_DIR-none} HOME=$HOME" >> "$log"
echo dirty >> tools/onboarding-factory/scripts/nightly-scheduled.sh
exit "$status"
EOS
  } > "$UP/$NIGHT"
  git -C "$UP" add -A && git -C "$UP" commit -q -m "$1" || { echo "  FAIL: cannot commit upstream"; exit 1; }
}
run() {
  : > "$LOG"; RC=0
  OUT="$(cd "$TMP" && ANTHROPIC_API_KEY=secret CODEX_HOME=/x IRRLICHT_NIGHTLY_NOTIFY="$TMP/a notifier" PATH="$TMP/bin:$PATH" "$BASH" "$RUN" "$@" 2>&1)" || RC=$?
  RAN="$(cat "$LOG")"
  LEFT="$(git -C "$HC" worktree list | wc -l | tr -d ' ')/$(find "$HC/.claude/worktrees" -mindepth 1 -maxdepth 1 2>/dev/null | wc -l | tr -d ' ')"
}

git -C "$UP" init -q -b main; commit_night old 0
git clone -q "$UP" "$HC" || { echo "  FAIL: cannot clone"; exit 1; }
echo "local edit" >> "$HC/$NIGHT"
commit_night new 0
before="$(git -C "$HC" rev-parse HEAD; git -C "$HC" status --porcelain)"

run "$HC" --agents codex,pi --dry-run
check "exit 0 is passed on" "0" "$RC"
has "it runs the commit origin/main has now, with the arguments" "new args=--agents codex,pi --dry-run " "$RAN"
has "in a worktree of its own" " cwd=$(cd "$HC" && pwd -P)/.claude/worktrees/nightly-agents." "$RAN"
check "the checkout keeps its commit and its local edit" "$before" "$(git -C "$HC" rev-parse HEAD; git -C "$HC" status --porcelain)"
has "with the notifier, whose path may hold a space, and no variable nobody named" " token=none home=none notify=$TMP/a notifier annotate=none nights=none HOME=$HOME" "$RAN"
has "plain bash is /bin/bash" " bash=/bin/bash " "$RAN"
check "the worktree is gone, though a tracked file was dirty" "1/0" "$LEFT"

for rc in 1 2; do
  commit_night "answers$rc" "$rc"; run "$HC" --agents codex
  check "exit $rc is passed on, and the worktree is gone" "$rc 1/0" "$RC $LEFT"
done

# The scheduler runs it by content, where $0 names no folder.
commit_night bycontent 0; : > "$LOG"; RC=0
(cd "$TMP" && "$BASH" -c "$(cat "$RUN")" nightly-agents-run "$HC" --agents codex) >/dev/null 2>&1 || RC=$?
has "run by content it does the same (exit $RC)" "bycontent args=--agents codex " "$(cat "$LOG")"

git -C "$HC" remote set-url origin "$TMP/gone"; run "$HC" --agents codex
check "no fetch, no night: exit 2, not a run on a stale main" "2 " "$RC $RAN"
has "and it says so" "CANNOT RUN" "$OUT"
run "$TMP" --agents codex
check "a folder that is no checkout is refused" "2 " "$RC $RAN"
run "$HC"
check "no arguments for the night is refused" "2 " "$RC $RAN"

if [[ $fails -gt 0 ]]; then echo "nightly-agents-run_test: $fails FAILED"; exit 1; fi
echo "nightly-agents-run_test: ALL PASS"
