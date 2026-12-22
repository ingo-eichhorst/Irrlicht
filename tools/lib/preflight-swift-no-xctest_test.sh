#!/usr/bin/env bash
# preflight-swift-no-xctest_test.sh — hold tools/preflight.sh's swift group to
# its no-XCTest contract, end to end, against stubbed tools.
#
# A Mac with the Command Line Tools and no Xcode has `swift` but no
# XCTest.framework, so `swift test` cannot run there (the Factory build host).
# The maintainer's decision (2026-12-01) is that such a host does not install
# Xcode: the build half of the gate still runs as a real gate, the test half is
# its own SKIP row naming CI's macos-swift.yml, and the run is not refused for
# it. What this file pins:
#
#   1. CLT-only, build green  → exit 0, `macOS Swift build` PASS, `macOS Swift
#      test` SKIP, and `swift test` is never invoked.
#   2. CLT-only, build red    → exit 1, `macOS Swift build` FAIL — the build
#      half is a gate, not decoration.
#   3. Xcode-shaped host      → the full `macOS Swift build + test` gate runs
#      and does invoke `swift test`: the skip must never reach a host that has
#      XCTest.
#
# The probe's own branches are graded in swift-suite_test.sh; this file grades
# only the wiring around it. uname, xcode-select, xcrun and swift are stubbed on
# PATH, so it answers the same on a CLT-only Mac and on an Xcode Mac and never
# builds the real app. macOS-only all the same, like swift-suite_test.sh: case
# 3 drives swift-suite.sh's real runner (BSD script(1), defaults(1)).
#
# A check this change ADDS, so its red is proven by committed mutations:
# tools/lib/preflight-swift-no-xctest-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to repo root $REPO_ROOT" >&2; exit 1; }

rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1" >&2; rc=1; }

ROOT_TMP=$(mktemp -d -t preflight-swift-no-xctest) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$ROOT_TMP"' EXIT

BIN="$ROOT_TMP/bin"
mkdir -p "$BIN" \
         "$ROOT_TMP/clt/Library/Developer/Frameworks/Testing.framework" \
         "$ROOT_TMP/xcode/Platforms/MacOSX.platform/Developer/Library/Frameworks/XCTest.framework"

cat > "$BIN/uname" <<'STUB'
#!/usr/bin/env bash
if [[ "${1:-}" == "-s" ]]; then echo Darwin; exit 0; fi
exec /usr/bin/uname "$@"
STUB
cat > "$BIN/xcode-select" <<'STUB'
#!/usr/bin/env bash
echo "$STUB_DEV"
STUB
cat > "$BIN/xcrun" <<'STUB'
#!/usr/bin/env bash
if [[ -n "${STUB_PLAT:-}" ]]; then echo "$STUB_PLAT"; exit 0; fi
echo "xcrun: error: unable to lookup item 'PlatformPath' from command line tools installation" >&2
exit 1
STUB
# Records every invocation; `build` answers STUB_BUILD_RC, anything else fails
# fast so a stray `swift test` is visible in the call log and cannot hang.
cat > "$BIN/swift" <<'STUB'
#!/usr/bin/env bash
echo "$*" >> "$STUB_SWIFT_LOG"
if [[ "${1:-}" == "build" ]]; then exit "${STUB_BUILD_RC:-0}"; fi
exit 97
STUB
chmod +x "$BIN"/*

# run_preflight <out-file> <swift-call-log> [VAR=value ...] — prints the exit code.
run_preflight() {
  local out="$1" calls="$2"; shift 2
  : > "$calls"
  (
    # PREFLIGHT_LEDGER=off (#2238): the call log must show the build ran, so a
    # pass CACHED from an earlier run must not answer instead, and a stub
    # toolchain's pass must not land in the worktree's ledger.
    export PATH="$BIN:$PATH" STUB_SWIFT_LOG="$calls" STUB_DEV="" STUB_PLAT="" STUB_BUILD_RC=0 PREFLIGHT_LEDGER=off
    for kv in "$@"; do export "${kv?}"; done
    tools/preflight.sh --only swift > "$out" 2>&1
    echo $?
  )
}

# summary_row <out-file> <gate name> — the result column of that gate's row in
# the closing table, or nothing.
summary_row() {
  awk -v name="$2" '
    /^  summary$/ { insum = 1; next }
    insum {
      line = $0; sub(/^  /, "", line)
      if (index(line, name) == 1) {
        rest = substr(line, length(name) + 1)
        if (rest ~ /^ +[A-Z][A-Z ]*$/) { gsub(/^ +| +$/, "", rest); print rest }
      }
    }' "$1"
}

echo "== CLT only, build green =="
out="$ROOT_TMP/clt-green.out"; calls="$ROOT_TMP/clt-green.calls"
code=$(run_preflight "$out" "$calls" "STUB_DEV=$ROOT_TMP/clt")
[[ "$code" == 0 ]] && pass "exit 0" || { fail "exit $code, expected 0"; sed 's/^/      | /' "$out"; }
[[ "$(summary_row "$out" "macOS Swift build")" == PASS ]] \
  && pass "summary: macOS Swift build PASS" || fail "no 'macOS Swift build  PASS' row"
[[ "$(summary_row "$out" "macOS Swift test")" == SKIP ]] \
  && pass "summary: macOS Swift test SKIP" || fail "no 'macOS Swift test  SKIP' row"
[[ -z "$(summary_row "$out" "macOS Swift build + test")" ]] \
  && pass "the combined build + test row is absent — no PASS for tests nobody ran" \
  || fail "a 'macOS Swift build + test' row was recorded on a host with no XCTest"
grep -q 'macos-swift.yml' "$out" \
  && pass "the skip names CI's macos-swift.yml" || fail "the skip does not name macos-swift.yml"
grep -q '^build' "$calls" && pass "swift build ran" || fail "swift build never ran"
grep -qv '^build' "$calls" \
  && fail "swift was called with something other than build: $(grep -v '^build' "$calls" | tr '\n' ';')" \
  || pass "swift test was never invoked"

echo "== CLT only, build red =="
out="$ROOT_TMP/clt-red.out"; calls="$ROOT_TMP/clt-red.calls"
code=$(run_preflight "$out" "$calls" "STUB_DEV=$ROOT_TMP/clt" "STUB_BUILD_RC=1")
[[ "$code" == 1 ]] && pass "exit 1" || fail "exit $code, expected 1 — a broken build must refuse the run"
[[ "$(summary_row "$out" "macOS Swift build")" == FAIL ]] \
  && pass "summary: macOS Swift build FAIL" || fail "no 'macOS Swift build  FAIL' row"

echo "== Xcode-shaped host =="
out="$ROOT_TMP/xcode.out"; calls="$ROOT_TMP/xcode.calls"
code=$(run_preflight "$out" "$calls" "STUB_DEV=$ROOT_TMP/xcode" \
         "STUB_PLAT=$ROOT_TMP/xcode/Platforms/MacOSX.platform")
[[ -n "$(summary_row "$out" "macOS Swift build + test")" ]] \
  && pass "the full macOS Swift build + test gate ran" \
  || { fail "no 'macOS Swift build + test' row on a host with XCTest"; sed 's/^/      | /' "$out"; }
[[ -z "$(summary_row "$out" "macOS Swift test")" ]] \
  && pass "no no-XCTest SKIP row" || fail "the no-XCTest SKIP row appeared on a host with XCTest"
grep -q '^build --build-tests' "$calls" \
  && pass "the build half builds the tests too, as CI's swift-build job does" \
  || fail "the build half does not pass --build-tests, so it is not CI's swift-build: $(tr '\n' ';' <"$calls")"
grep -q '^test' "$calls" \
  && pass "swift test was invoked" || fail "swift test was never invoked on a host with XCTest"
# The stubbed `swift test` exits 97, so this run is a FAIL by construction; what
# matters is only that it was attempted.
[[ "$code" != 0 ]] && pass "the stubbed suite's failure refuses the run (exit $code)" \
  || fail "exit 0 although the stubbed swift test failed"

if [[ "$rc" -eq 0 ]]; then echo "preflight-swift-no-xctest_test: ALL PASS"; else echo "preflight-swift-no-xctest_test: FAILURES" >&2; fi
exit "$rc"
