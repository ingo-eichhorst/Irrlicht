#!/usr/bin/env bash
# kiroide-mutations_test.sh — committed mutation fixture for issue #513's
# Kiro IDE adapter (core/adapters/inbound/agents/kiroide) and the Kiro V3
# store package it reads through (core/adapters/inbound/agents/kirov3).
#
# WHY THIS FILE EXISTS. The adapter is new, so its tests have no "before the
# fix" to run red. Each mutation below breaks one thing the tests claim to
# protect and requires the named test to go red with its own message:
#
#   1. the path rule accepts any .jsonl     → kiro-cli's cli/<uuid>.jsonl,
#      nested inside this adapter's root, would mint kiro-ide sessions;
#   2. every attributed session is claimed  → the real kiro-cli V3 session in
#      the shared store would be shown as Kiro IDE;
#   3. the lease is not consulted           → a live IDE chat is invisible
#      until Kiro writes session_start, which it does after the first turn;
#   4. no SharedPIDOwner is declared        → every chat of a Kiro window but
#      one is deleted, since all are leased to one extension host;
#   5. the prompt scan stops at the first row → session_start, written LAST,
#      is never read;
#   6. the tailer ignores a reported context percentage → Kiro sessions show
#      no context fill;
#   7. waiting opens on the user row        → the tailer wipes it in the same
#      call and a waiting session reads as working after a backfill;
#   8. no IdleFlush                         → a session.json status change with
#      no new row never reaches the session.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise: the
# stale/ambiguous-anchor guards, and the byte-for-byte restore that never
# touches git state. Modeled on codex-shared-pid-owner-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  local tool="$1"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: kiroide-mutations — $tool not found" >&2
    exit 1
  fi
  return 0
}
quote_output() { sed 's/^/      | /'; return 0; }
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: kiroide-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "kiroide-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/kiroide-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running this mutation)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkg="$5" run="$6" want="$7"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkg -run '$run' -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guarded source moved and this fixture needs updating — it does NOT mean the"
    echo "      guard is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so it does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the behaviour. A fixture"
    echo "      that cannot compile proves nothing about what it is meant to exercise."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  echo "ok  $label"
}

ADAPTER="core/adapters/inbound/agents/kiroide/adapter.go"
AGENT="core/adapters/inbound/agents/kiroide/agent.go"
ATTR="core/adapters/inbound/agents/kirov3/attribution.go"
PARSER="core/adapters/inbound/agents/kirov3/parser.go"
TAILER="core/pkg/tailer/tailer_metrics.go"
KIROIDE_PKG="./core/adapters/inbound/agents/kiroide/"
KIROV3_PKG="./core/adapters/inbound/agents/kirov3/"

# ── 1. path rule accepts any .jsonl ──
assert_go_test_goes_red \
  "v3SessionID accepting any .jsonl under the root" \
  "$ADAPTER" \
  $'\tif filepath.Base(path) != kirov3.TranscriptFilename {\n\t\treturn ""\n\t}\n\tsessionDir := filepath.Dir(path)\n\tid := filepath.Base(sessionDir)\n\tif !sessionDirPattern' \
  $'\tif filepath.Ext(path) != ".jsonl" {\n\t\treturn ""\n\t}\n\tsessionDir := filepath.Dir(path)\n\tid := filepath.Base(sessionDir)\n\treturn id\n\tif !sessionDirPattern' \
  "$KIROIDE_PKG" "^TestV3SessionID_PathPinning\$" \
  'v3SessionID("/Users/x/.kiro/sessions/cli/'

# ── 2. every attributed session is claimed ──
assert_go_test_goes_red \
  "sessionIDFromPath claiming sessions of every client" \
  "$ADAPTER" \
  $'\tcase kirov3.ClientIDE:\n\t\treturn id' \
  $'\tcase kirov3.ClientIDE, kirov3.ClientCLI, kirov3.ClientOther:\n\t\treturn id' \
  "$KIROIDE_PKG" "^TestSessionIDFromPath_ClaimsOnlyIDESessions\$" \
  "kiro-cli V3 session: sessionIDFromPath"

# ── 3. the lease is not consulted ──
assert_go_test_goes_red \
  "attribution ignoring the session lease" \
  "$ATTR" \
  'if l := ReadLease(a.leaseDir, filepath.Base(sessionDir)); l != nil && l.ClientName != "" {' \
  'if l := ReadLease(a.leaseDir, filepath.Base(sessionDir)); false && l != nil {' \
  "$KIROIDE_PKG" "^TestSessionIDFromPath_LeaseClaimsBeforeSessionStart\$" \
  "leased session without session_start"

# ── 4. no SharedPIDOwner: one run per same-PID path, so each must go red alone ──
for path in assignment periodic; do
  assert_go_test_goes_red \
    "kiro-ide declaring no SharedPIDOwner ($path path)" \
    "$AGENT" \
    $'\t\t\tSharedPIDOwner: OwnsSharedPID,\n' \
    '' \
    "./core/application/services/" "^TestKiroIDE_ConcurrentRootsKeepTheExtensionHostPID\$/^${path}\$" \
    "$path path removed a Kiro IDE root leased to the shared extension host"
done

# ── 5. the prompt scan stops at the first row ──
assert_go_test_goes_red \
  "prompt scan giving up before session_start" \
  "$ATTR" \
  $'\t\tif !bytes.Contains(line, sessionStartNeedle) {\n\t\t\tcontinue\n\t\t}' \
  $'\t\tif !bytes.Contains(line, sessionStartNeedle) {\n\t\t\treturn ClientUnknown\n\t\t}' \
  "$KIROV3_PKG" "^TestAttribution_PromptFallback_SessionStartLast\$" \
  "real kiro-cli session: Client ="

# ── 6. the tailer ignores a reported context percentage ──
assert_go_test_goes_red \
  "tailer ignoring ParsedEvent.ContextUtilizationPct" \
  "$TAILER" \
  $'\tif t.metrics.TotalTokens == 0 && t.reportedContextPct > 0 {' \
  $'\tif false && t.reportedContextPct > 0 {' \
  "./core/pkg/tailer/" "^TestReportedContextPct_IsTheUtilization\$" \
  "want the latest report 83 / warning"

# ── 7. waiting opens on the user row ──
assert_go_test_goes_red \
  "waiting request opened on a row the tailer clears" \
  "$PARSER" \
  $'\tif ev.ClearToolNames {\n\t\tp.waiting = false\n\t\treturn\n\t}\n' \
  '' \
  "$KIROV3_PKG" "^TestParser_WaitingFromSessionStatus\$" \
  "did not leave the session waiting after a backfill"

# ── 8. no IdleFlush ──
assert_go_test_goes_red \
  "IdleFlush not reading session.json" \
  "$PARSER" \
  $'\tp.applyWaiting(p.meta.Read(), ev)\n\tif ev.Skip {' \
  $'\tif ev.Skip {' \
  "$KIROV3_PKG" "^TestParser_WaitingFromSessionStatus\$" \
  "status idle with no new row did not release the waiting session"

if [[ $fails -gt 0 ]]; then
  echo "kiroide-mutations: $fails FAILED"
  exit 1
fi
echo "kiroide-mutations: ALL PASS"
