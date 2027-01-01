#!/usr/bin/env bash
# bash-operand-error_test.sh — tools/lib/bash-operand-error.sh recognises what
# each bash on this host prints, and both wordings on a host that has only one.
set -uo pipefail # NOT -e: assertions read non-zero statuses

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to repo root $REPO_ROOT" >&2; exit 1; }
# shellcheck source=tools/lib/bash-operand-error.sh
. tools/lib/bash-operand-error.sh

rc=0
want() { # label expected-status text
  local got
  bash_operand_error "$3" && got=0 || got=$?
  if [[ "$got" -eq "$2" ]]; then echo "  PASS: $1"; else echo "FAIL: $1 — wanted $2, got $got on: $3" >&2; rc=1; fi
}

want 'the bash 3.2 wording' 0 '/bin/bash: line 0: [: x: integer expression expected'
want 'the bash 5.3 wording' 0 '/opt/homebrew/bin/bash: line 1: [: x: integer expected'
want 'another error is not taken for it' 1 'bash: line 1: x: command not found'
want 'no output is not taken for it' 1 ''

for b in "$BASH" "$(command -v bash)" /bin/bash /opt/homebrew/bin/bash /usr/local/bin/bash; do
  [[ -x "$b" ]] || continue
  # LC_ALL=C: Homebrew's bash translates the complaint into the host's language.
  # shellcheck disable=SC2016  # expanded by the bash under test
  want "what $b $("$b" -c 'echo "$BASH_VERSION"') prints" 0 "$(LC_ALL=C "$b" -c '[ x -gt 1 ]' 2>&1)"
done

exit "$rc"
