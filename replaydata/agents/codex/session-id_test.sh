#!/usr/bin/env bash
# session-id_test.sh — daemon_sid must name a codex session the way the daemon
# does (sessionIDFromPath in core/adapters/inbound/agents/codex/session_meta.go).
# Seen red with slots.sh's filename-stem default, which session-id.sh replaces.
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../../_lib/drive/slots.sh
source "$HERE/../../_lib/drive/slots.sh"
# shellcheck source=session-id.sh
source "$HERE/session-id.sh"

command -v jq >/dev/null || { echo "FAIL: jq is required" >&2; exit 1; }
TMP="$(mktemp -d)" || exit 1
trap 'rm -rf "$TMP"' EXIT

fails=0
check() { # <what> <want> <got>
  if [[ "$2" == "$3" ]]; then
    printf '  PASS: %s\n' "$1"
  else
    printf '  FAIL: %s: got %q, want %q\n' "$1" "$3" "$2" >&2
    fails=$((fails + 1))
  fi
}

A=01a29f98-01dd-76f1-8306-b86015a3190b
B=01a29f98-2d62-7400-8ca3-6d08ee9cb756

echo "== daemon_sid: a codex rollout's id is its thread UUID =="
printf '{"type":"session_meta","payload":{"id":"%s"}}\n{"type":"event_msg","payload":{}}\n' "$A" \
  > "$TMP/rollout-2026-12-22T22-11-09-$A.jsonl"
check "from the header" "$A" "$(daemon_sid "$TMP/rollout-2026-12-22T22-11-09-$A.jsonl")"
printf '{"type":"session_meta","payload":{"id":"%s"}}\n' "$B" > "$TMP/rollout-2026-12-22T22-11-09-$A.jsonl"
check "the header wins over the filename" "$B" "$(daemon_sid "$TMP/rollout-2026-12-22T22-11-09-$A.jsonl")"
: > "$TMP/rollout-2026-12-22T22-11-20-$B.jsonl"
check "from the filename while the header is unwritten" "$B" "$(daemon_sid "$TMP/rollout-2026-12-22T22-11-20-$B.jsonl")"
check "from the filename when the file is gone" "$B" "$(daemon_sid "$TMP/gone/rollout-2026-12-22T22-11-20-$B.jsonl")"
check "a later segment maps to its thread" "$A" "$(daemon_sid "/x/rollout-2026-12-22T22-11-09-${A}_$B.jsonl")"
check "no transcript" "" "$(daemon_sid "")"

echo "== driver-interactive.sh: the override is sourced after slots.sh =="
order="$(grep -nE '^source .*/(slots|session-id)\.sh"' "$HERE/driver-interactive.sh" | sed -E 's/.*\/([a-z-]+)\.sh"/\1/' | tr '\n' ' ')"
check "source order" "slots session-id " "$order"

[[ $fails -eq 0 ]] || { echo "session-id_test: $fails FAILED" >&2; exit 1; }
echo "session-id_test: ALL PASS"
