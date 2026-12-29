#!/usr/bin/env bash
# swift-fixture-xctest-skip_test.sh — hold every tools/lib fixture that builds
# Swift to the no-XCTest skip (follow-up to #2202).
#
# A Mac with the Command Line Tools and no Xcode (the Factory build host) has
# `swift` but no XCTest.framework. Before this, the five Swift mutation
# fixtures ran there anyway, and every mutation failed as "the mutation broke
# the BUILD rather than the assertion" on `no such module 'XCTest'` — so
# `tools/preflight.sh --only tools`, and every pre-push hook touching tools/,
# failed on a toolchain the host will never have. Each now calls
# swift_mutation_skip_without_xctest (tools/lib/swift-mutation-assert.sh) first.
# What this file pins:
#
#   1. THE TRIPWIRE. Every tools/lib/*_test.sh that runs `swift test`/`swift
#      build`, sources swift-mutation-assert.sh or calls
#      assert_swift_test_goes_red calls the helper as a top-level statement,
#      BEFORE its first such line and before any line that can `exit` — or is
#      named in EXEMPT below with the reason it never builds the real app. A grep cannot tell "runs swift" from
#      "mentions swift", so the exemptions are explicit and checked both ways:
#      one that stops matching the scan is stale. And the scan must find the
#      five fixtures this was written for, or it has gone blind.
#   2. THE FIVE, RUN. Each fixture is copied — working-tree bytes, so a
#      mutation applied by tools/mutate.sh is in the copy — into a scratch git
#      repo with tools/mutate.sh, xcode-select, xcrun and swift stubbed, and
#      run against each answer swift_xctest_probe can give:
#        absent             SKIP line naming the fixture, the probe answer and
#                           the CI step; exit SHELL_LIB_SUITE_SKIP_STATUS; the
#                           reason in $SHELL_LIB_SUITE_SKIP_NOTE; swift and
#                           mutate.sh never called.
#        absent + CI/strict exit 1, FAIL — never the skip status.
#        unknown            runs: mutate.sh and `swift test --filter` are called
#                           (an unfamiliar layout fails loudly, never skips).
#        available          runs, the same (the LOCK: unchanged on Xcode/CI).
#      No real `swift test` runs here: this host cannot, and the lock is about
#      the call being made, not about what XCTest answers.
#
# A check this change ADDS, so its red is proven by committed mutations:
# tools/lib/swift-fixture-xctest-skip-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: swift-fixture-xctest-skip_test — cannot cd to $REPO_ROOT" >&2; exit 1; }

# A missing tool is a hard failure, not a skip: exiting 0 would read as a PASS.
need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: swift-fixture-xctest-skip_test — $1 not found" >&2; exit 1; }; }
need git
need grep
need mktemp

# The runner's ledger and note belong to whoever ran THIS file; the fixture
# copies below get notes of their own.
unset SHELL_LIB_SUITE_SKIP_LOG SHELL_LIB_SUITE_SKIP_NOTE

rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1"; rc=1; }
indent() { sed 's/^/      | /'; }

# The status the shared runner reads as "skipped itself", from the runner, so
# the helper's literal 77 cannot drift from it unnoticed.
# shellcheck source=tools/lib/shell-lib-suite.sh
. tools/lib/shell-lib-suite.sh || { echo "FAIL: cannot load tools/lib/shell-lib-suite.sh" >&2; exit 1; }
SKIP_STATUS=${SHELL_LIB_SUITE_SKIP_STATUS:-}
if [[ -z "$SKIP_STATUS" ]]; then
  echo "FAIL: tools/lib/shell-lib-suite.sh defines no SHELL_LIB_SUITE_SKIP_STATUS" >&2
  exit 1
fi

HELPER=swift_mutation_skip_without_xctest
LIB_DIR=tools/lib

# The five fixtures this was written for, and the ones added since. The scan
# must find every one.
KNOWN=(
  execution-confidence-swift-mutations_test.sh
  keychain-test-isolation-swift-mutations_test.sh
  quotabalance-swift-mutations_test.sh
  quotachiplayout-mutations_test.sh
  sessionlistview-resolvechipmode-mutations_test.sh
  snapshot-reference-set-swift-mutations_test.sh
  workerlist-waiting-swift-mutations_test.sh
)

# Files the scan matches that never build the real app. `name|reason`.
EXEMPT=(
  "mutation-scope_test.sh|copies swift-mutation-assert.sh into a preflight sandbox whose stubbed probe answers absent; its one stand-in Swift fixture exits at the helper or is skipped before it runs, and never builds"
  "preflight-attest_test.sh|stubs swift on PATH for its swift-group cases; its 'swift build' text greps the stub's call log"
  "preflight-swift-no-xctest_test.sh|stubs swift on PATH; its 'swift test' text is pass/fail messages about the stub"
  "shell-lib-errexit_test.sh|names assert_swift_test_goes_red in its exemption map and never calls it"
  "shell-lib-self-skip_test.sh|copies swift-mutation-assert.sh and one Swift fixture into a sandbox whose stubbed probe answers absent, so the copy exits at the helper and never builds"
  "swift-fixture-xctest-skip_test.sh|this tripwire: it names the patterns it scans for, and runs the known fixtures only as copies under a stubbed swift"
  "swift-fixture-xctest-skip-mutations_test.sh|names the helper's own lines as mutation anchors and runs no swift itself"
  "test-mac-script-mutations_test.sh|quotes test-mac.sh's 'swift build' as a mutation anchor, graded against test-mac-script_test.sh's stubbed swift"
  "test-mac-script_test.sh|stubs swift on PATH; never builds the app"
)

# swift_lines <file> — "<lineno>:<text>" for every non-comment line that runs
# swift or reaches swift-mutation-assert.sh. A comment line is one whose first
# non-blank character is `#`.
SWIFT_RE='(^|[^[:alnum:]_.-])swift[[:space:]]+(test|build)([^[:alnum:]_-]|$)|swift-mutation-assert\.sh|assert_swift_test_goes_red'
swift_lines() {
  grep -naE "$SWIFT_RE" "$1" | grep -vE '^[0-9]+:[[:space:]]*#' || true
}
# exit_lines <file> — "<lineno>:<text>" for every non-comment line that can
# end the fixture: one containing an `exit` command.
exit_lines() {
  grep -naE '(^|[^[:alnum:]_-])exit([[:space:]]|;|$)' "$1" | grep -vE '^[0-9]+:[[:space:]]*#' || true
}

echo "== 1. every Swift-building fixture under $LIB_DIR calls $HELPER first =="
detected=()
for f in "$LIB_DIR"/*_test.sh; do
  [[ -e "$f" ]] || continue
  if [[ -n "$(swift_lines "$f")" ]]; then
    detected+=("${f##*/}")
  fi
done
if [[ ${#detected[@]} -eq 0 ]]; then
  fail "the scan found no Swift-building file under $LIB_DIR at all — it has gone blind, not the corpus clean"
fi

is_in() { local x="$1"; shift; local y; for y in "$@"; do [[ "$x" == "$y" ]] && return 0; done; return 1; }
exempt_names=()
for e in "${EXEMPT[@]}"; do exempt_names+=("${e%%|*}"); done

# The floor: the scan reaches the ones it must cover.
for k in "${KNOWN[@]}"; do
  if is_in "$k" "${detected[@]}"; then
    pass "$k is detected as building Swift"
  else
    fail "$k is not detected as building Swift — the tripwire has gone blind to a file it must cover"
  fi
  if is_in "$k" "${exempt_names[@]}"; then
    fail "$k is exempted from the tripwire, but it builds the real app"
  fi
done

# Exemptions are checked both ways: each names a real file the scan still
# matches, or it is stale.
for e in "${EXEMPT[@]}"; do
  name="${e%%|*}"
  if [[ ! -f "$LIB_DIR/$name" ]]; then
    fail "the exemption for $name names no file under $LIB_DIR — remove it"
  elif ! is_in "$name" "${detected[@]}"; then
    fail "the exemption for $name is stale: the scan no longer matches that file"
  fi
done

checked=0
for name in "${detected[@]}"; do
  is_in "$name" "${exempt_names[@]}" && continue
  checked=$((checked + 1))
  f="$LIB_DIR/$name"
  call=$(grep -naE "^${HELPER}[[:space:]]+[^[:space:]#]" "$f" | head -1)
  if [[ -z "$call" ]]; then
    fail "$name builds Swift but never calls $HELPER as a top-level statement — on a Mac with no XCTest it reports every mutation as a build break"
    swift_lines "$f" | head -3 | indent
    continue
  fi
  call_line=${call%%:*}
  # "First" means before anything that can END the fixture or reach swift:
  # every line that can `exit` (a `need` check, the dirty-tree preamble, which
  # exits 0 locally and so would read as a pass) and every swift-reaching line
  # other than the source of the helper's own library. A call placed after
  # either is a skip that a dirty tree or a missing tool can pre-empt.
  first=$( { swift_lines "$f" | grep -vE '^[0-9]+:[[:space:]]*(\.|source)[[:space:]].*swift-mutation-assert\.sh';
             exit_lines "$f"; } | sort -t: -k1,1n | head -1)
  first_line=${first%%:*}
  if [[ -n "$first_line" && "$first_line" -lt "$call_line" ]]; then
    fail "$name calls $HELPER on line $call_line, but line $first_line can already exit or reach swift before it"
    echo "$first" | indent
    continue
  fi
  pass "$name calls $HELPER first (line $call_line)"
done
if [[ "$checked" -lt ${#KNOWN[@]} ]]; then
  fail "only $checked Swift-building file(s) were checked for the call, fewer than the ${#KNOWN[@]} known"
fi

echo
echo "== 2. the known fixtures, copied into a scratch repo and run against each probe answer =="
SCR=$(mktemp -d -t swift-fixture-xctest-skip) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$SCR"' EXIT
BIN="$SCR/bin"
SB="$SCR/repo"
mkdir -p "$BIN" "$SB/tools/lib" "$SB/platforms/macos" \
         "$SCR/clt/Library/Developer/Frameworks/Testing.framework" \
         "$SCR/xcode/Platforms/MacOSX.platform/Developer/Library/Frameworks/XCTest.framework" \
         "$SCR/odd/Platforms/MacOSX.platform/Developer/Library/Frameworks"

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
# Records every call. Answers like a test bundle that ran and failed, so a
# fixture that reaches it gets past its own build-break check.
cat > "$BIN/swift" <<'STUB'
#!/usr/bin/env bash
echo "$*" >> "$STUB_SWIFT_LOG"
echo "Executed 1 test, with 1 failure (0 unexpected) in 0.001 (0.001) seconds"
exit 1
STUB
chmod +x "$BIN"/*
# mutate.sh's contract, minus the mutation: record the target, run the command,
# exit 0 whatever it did (the real one does too; the inner verdict is in its
# output).
cat > "$SB/tools/mutate.sh" <<'STUB'
#!/usr/bin/env bash
echo "$1" >> "$STUB_MUTATE_LOG"
shift 3
"$@"
exit 0
STUB
chmod +x "$SB/tools/mutate.sh"
cp "$LIB_DIR/swift-mutation-assert.sh" "$LIB_DIR/swift-suite.sh" "$SB/tools/lib/" \
  || { echo "FAIL: could not copy the shared Swift libraries into the scratch repo" >&2; exit 1; }
for k in "${KNOWN[@]}"; do
  cp "$LIB_DIR/$k" "$SB/tools/lib/$k" || { echo "FAIL: could not copy $k into the scratch repo" >&2; exit 1; }
done
: > "$SB/platforms/macos/.keep"
# Committed, so each fixture's own dirty-tree preamble sees a clean tree and
# gets as far as its swift calls.
if ! ( cd "$SB" && git init -q . && git add -A &&
       git -c user.email=fixture@example.invalid -c user.name=fixture \
           -c commit.gpgsign=false commit -qm scratch ) >/dev/null 2>&1; then
  echo "FAIL: could not build the scratch git repo" >&2
  exit 1
fi

# probe_env <mode> — the stub settings for one probe answer.
probe_env() {
  case "$1" in
    absent)    echo "STUB_DEV=$SCR/clt STUB_PLAT=" ;;
    unknown)   echo "STUB_DEV=$SCR/xcode STUB_PLAT=$SCR/odd/Platforms/MacOSX.platform" ;;
    available) echo "STUB_DEV=$SCR/xcode STUB_PLAT=$SCR/xcode/Platforms/MacOSX.platform" ;;
    *) echo "FAIL: probe_env knows no mode '$1'" >&2; return 1 ;;
  esac
}

# The vacuity guard: the stubs make the probe answer what each mode is named
# for. Without it, a stub mistake that turned every mode into `unknown` would
# leave the unknown and available cases proving the same thing twice.
for mode in absent unknown available; do
  # shellcheck disable=SC2046  # probe_env's words are VAR=value pairs, split on purpose
  got=$(env PATH="$BIN:$PATH" $(probe_env "$mode") bash -c '. "$1"; swift_xctest_probe' _ "$SB/tools/lib/swift-suite.sh")
  if [[ "$got" == "$mode" ]]; then
    pass "the stubbed probe answers $mode"
  else
    fail "the stubbed probe answered '$got' where the $mode stubs were set — the rig, not the fixtures, is wrong"
  fi
done

# run_fixture <name> <mode> [VAR=value ...] — sets OUT, ST, CALLS, MUTATES, NOTE.
run_fixture() {
  local name="$1" mode="$2"; shift 2
  local swiftlog="$SCR/$name.$mode.swift" mutlog="$SCR/$name.$mode.mutate" note="$SCR/$name.$mode.note"
  : > "$swiftlog"; : > "$mutlog"; : > "$note"
  # shellcheck disable=SC2046  # probe_env's words are VAR=value pairs, split on purpose
  OUT=$(env -u CI -u MUTATION_FIXTURES_STRICT PATH="$BIN:$PATH" HERDR_SESSION=qa-none \
          STUB_SWIFT_LOG="$swiftlog" STUB_MUTATE_LOG="$mutlog" SHELL_LIB_SUITE_SKIP_NOTE="$note" \
          $(probe_env "$mode") "$@" bash "$SB/tools/lib/$name" 2>&1)
  ST=$?
  CALLS=$(cat "$swiftlog"); MUTATES=$(cat "$mutlog"); NOTE=$(cat "$note")
}

for k in "${KNOWN[@]}"; do
  short=${k%_test.sh}
  echo "-- $k"

  run_fixture "$k" absent
  if [[ "$ST" == "$SKIP_STATUS" ]]; then
    pass "absent: exit $SKIP_STATUS, the runner's self-skip status"
  else
    fail "$k did not skip itself on a host with no XCTest (exit $ST, wanted $SKIP_STATUS)"
    echo "$OUT" | head -20 | indent
  fi
  [[ "$OUT" == *"SKIP: $short — "* ]] && pass "absent: the SKIP line names the fixture" \
    || fail "$k: no 'SKIP: $short — ' line on a host with no XCTest"
  [[ "$OUT" == *"swift_xctest_probe=absent"* ]] && pass "absent: ...and the probe's answer" \
    || fail "$k: the SKIP line does not name the probe's answer"
  [[ "$OUT" == *'.github/workflows/mutation-suites.yml'* && -f .github/workflows/mutation-suites.yml ]] \
    && pass "absent: ...and the workflow that grades it" \
    || fail "$k: the SKIP line does not name mutation-suites.yml, the workflow that grades it"
  [[ "$NOTE" == "no XCTest on this host"* ]] && pass "absent: the reason reached \$SHELL_LIB_SUITE_SKIP_NOTE" \
    || fail "$k: the skip wrote no reason for the runner (note: '$NOTE')"
  [[ -z "$CALLS$MUTATES" ]] && pass "absent: neither mutate.sh nor swift was called" \
    || fail "$k ran on a host with no XCTest: swift [$CALLS] mutate [$MUTATES]"

  for strict in CI=true MUTATION_FIXTURES_STRICT=1; do
    run_fixture "$k" absent "$strict"
    if [[ "$ST" == 1 && "$OUT" == *"refuses to skip"* ]]; then
      pass "absent + $strict: exit 1, refusing to skip"
    else
      fail "$k skipped itself under $strict, where a skip reads as a pass (exit $ST)"
      echo "$OUT" | head -10 | indent
    fi
  done

  for mode in unknown available; do
    run_fixture "$k" "$mode"
    bad_calls=$(grep -vE '^test --filter [A-Za-z0-9_]+/[A-Za-z0-9_]+$' <<<"$CALLS" | grep . || true)
    if [[ "$ST" == "$SKIP_STATUS" || -z "$CALLS" ]]; then
      fail "$k skipped itself on a host whose probe answered $mode (exit $ST, swift calls: $(grep -c . <<<"$CALLS"))"
      echo "$OUT" | head -10 | indent
    elif [[ -n "$bad_calls" ]]; then
      fail "$k called swift with something other than 'test --filter <Class>/<method>' on a $mode host: $bad_calls"
    elif [[ -z "$MUTATES" ]]; then
      fail "$k called swift without going through tools/mutate.sh on a $mode host"
    else
      pass "$mode: ran its swift test path ($(grep -c . <<<"$CALLS") 'swift test --filter' call(s) under mutate.sh)"
    fi
  done
done

echo
echo "== 3. the helper's own refusals, driven directly =="
# run_helper <mode> <body> [VAR=value ...] — sources the scratch copy of
# swift-mutation-assert.sh and runs <body> under the stubbed probe. Sets OUT, ST.
run_helper() {
  local mode="$1" body="$2"; shift 2
  # shellcheck disable=SC2046  # probe_env's words are VAR=value pairs, split on purpose
  OUT=$(env -u CI -u MUTATION_FIXTURES_STRICT -u SHELL_LIB_SUITE_SKIP_NOTE PATH="$BIN:$PATH" \
          $(probe_env "$mode") "$@" bash -c '. "$1"; '"$body" _ "$SB/tools/lib/swift-mutation-assert.sh" 2>&1)
  ST=$?
}

run_helper absent 'swift_mutation_skip_without_xctest'
if [[ "$ST" == 1 && "$OUT" == *"called without the fixture's name"* ]]; then
  pass "no fixture name: exit 1, refusing to print a SKIP line that names nothing"
else
  fail "the helper called without a fixture name did not refuse (exit $ST)"
  echo "$OUT" | indent
fi

run_helper absent 'unset -f swift_xctest_probe; swift_mutation_skip_without_xctest probe-gone'
if [[ "$ST" == 1 && "$OUT" == *"swift_xctest_probe is not defined"* ]]; then
  pass "probe not loaded: exit 1, rather than an empty answer that silently runs"
else
  fail "the helper with no swift_xctest_probe loaded did not refuse (exit $ST)"
  echo "$OUT" | indent
fi

run_helper absent 'swift_mutation_skip_without_xctest note-unwritable' \
  SHELL_LIB_SUITE_SKIP_NOTE="$SCR/no-such-dir/note"
if [[ "$ST" == 1 && "$OUT" == *"could not write the skip reason"* ]]; then
  pass "unwritable note: exit 1, not a skip the runner would read as a reasonless 77"
else
  fail "the helper whose skip note could not be written did not refuse (exit $ST)"
  echo "$OUT" | indent
fi

run_helper absent 'swift_mutation_skip_without_xctest outside-the-runner'
if [[ "$ST" == "$SKIP_STATUS" && "$OUT" == *"SKIP: outside-the-runner — "* ]]; then
  pass "run outside the runner (no note to write): still exit $SKIP_STATUS with its SKIP line"
else
  fail "the helper run outside the runner did not skip (exit $ST)"
  echo "$OUT" | indent
fi

echo
if [[ "$rc" -eq 0 ]]; then
  echo "swift-fixture-xctest-skip_test: ALL PASS"
else
  echo "swift-fixture-xctest-skip_test: FAILURES"
fi
exit "$rc"
