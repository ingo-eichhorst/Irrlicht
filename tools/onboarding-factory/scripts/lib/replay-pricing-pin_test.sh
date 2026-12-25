#!/usr/bin/env bash
# replay-pricing-pin_test.sh — which prices the recording rig's replay step
# uses (lib/replay-prices.sh). Plain bash, no framework. Run directly or via
# smoke-test.sh.
#
# WHY. `of record check` grades a staged run's cost from reports/staged.json,
# which run-cell.sh's replay_one writes. Two things went wrong with it:
#
#   #2229  priced from this host's list alone, the same run graded green in
#          check and red in `of record verify`, whose golden is priced from the
#          committed snapshot (claudecode/3-5_workflow-fanout, 0.255223 and 0);
#   #2233  priced from the snapshot alone, a model released after it costs 0.
#          pi 1.11.0 ran gpt-6.2-sol, Irrlicht itself showed 0.022852, and the
#          cell was red on `cost_usd: want >0 got 0`.
#
# So the snapshot decides every model it has, and the host's list, which is the
# one the recording daemon priced the run from, only adds the others.
#
# HOW. Both runners are top-to-bottom scripts that spawn a daemon, so the
# replay step is EXTRACTED from their source text and eval'd against a stub
# replay binary that writes the IRRLICHT_MODEL_CAPACITY_CACHE it was given
# into its --out file; the price list itself is built by the real function from
# two small lists:
#
#   run-cell.sh        the replay_one function (`replay_one() {` to `}`);
#   run-cell-multi.sh  the one line that runs $REPLAY_BIN.
#
# Each script must name $REPLAY_BIN (or ${REPLAY_BIN}) on exactly one line, and
# that line must be the one extracted, so a renamed function or a second,
# unpinned call refuses (exit 2) rather than grading nothing. REPO_ROOT and the
# staging directory are temporary directories whose names hold a space: the
# value must be absolute and survive word splitting. The caller's environment carries a
# decoy value in one pass and none in the other, so a step that inherited the
# variable cannot pass either.
#
# The variable must also appear on no other non-comment line of either runner.
# An export or a script-level assignment would reach the rig's irrlichd, whose
# LiteLLM refresh (FetchAndCacheLiteLLMData) writes the file the variable
# names: the committed snapshot itself.
#
# MUTATION FIXTURES: tools/lib/record-check-mutations_test.sh drops the
# variable from each runner in turn and requires this file to go red.

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
SCRIPTS_DIR="$(cd "$DIR/.." && pwd)"
REAL_REPO_ROOT="$(cd "$SCRIPTS_DIR/../../.." && pwd)"
PRICES_LIB="$DIR/replay-prices.sh"
RUN_CELL="$SCRIPTS_DIR/run-cell.sh"
RUN_CELL_MULTI="$SCRIPTS_DIR/run-cell-multi.sh"
SNAPSHOT_REL="tools/onboarding-factory/cmd/replay/testdata/model-capacity-cache.json"
TESTMAIN="$REAL_REPO_ROOT/tools/onboarding-factory/cmd/replay/testmain_test.go"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() {
  echo "  FAIL: $1 — expected [$2] got [$3]"
  fails=$((fails + 1))
  return 0
}
assert_eq() {
  if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1" "$2" "$3"; fi
  return 0
}
refuse() {
  echo "replay-pricing-pin_test: CANNOT RUN — $*" >&2
  exit 2
}

# --- The snapshot itself ---------------------------------------------------
echo "== the pinned snapshot is the one the replay goldens use =="
if [[ -s "$REAL_REPO_ROOT/$SNAPSHOT_REL" ]]; then
  pass "$SNAPSHOT_REL exists and is not empty"
else
  fail "$SNAPSHOT_REL exists and is not empty" "a non-empty file" "missing or empty"
fi
# testmain_test.go builds the path as filepath.Join("testdata",
# "model-capacity-cache.json") relative to cmd/replay. If that ever moves, the
# rig and the goldens price from different files again.
if grep -qF '"testdata", "model-capacity-cache.json"' "$TESTMAIN"; then
  pass "cmd/replay's TestMain pins testdata/model-capacity-cache.json"
else
  fail "cmd/replay's TestMain pins testdata/model-capacity-cache.json" \
    'filepath.Join("testdata", "model-capacity-cache.json") in testmain_test.go' "not found"
fi

# --- A stub replay binary ---------------------------------------------------
STUB="$TMP/replay"
cat >"$STUB" <<'EOF'
#!/bin/sh
# Writes the IRRLICHT_MODEL_CAPACITY_CACHE it was run with to its --out file.
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    --out) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
[ -n "$out" ] || { echo "stub replay: no --out" >&2; exit 3; }
printf '%s\n' "${IRRLICHT_MODEL_CAPACITY_CACHE-<unset>}" >"$out"
EOF
chmod +x "$STUB"

FAKE_ROOT="$TMP/repo root"
mkdir -p "$FAKE_ROOT"
FAKE_STAGING="$TMP/staging dir"
WANT="$FAKE_STAGING/reports/prices.json"
DECOY="$TMP/host/.local/share/irrlicht/model-capacity-cache.json"

# --- The price list ----------------------------------------------------------
echo "== the snapshot decides, the host's list only adds =="
[[ -r "$PRICES_LIB" ]] || refuse "$PRICES_LIB is missing"
# shellcheck source=replay-prices.sh
. "$PRICES_LIB"
command -v jq >/dev/null 2>&1 || refuse "jq not found"

LISTS="$TMP/lists root"
mkdir -p "$LISTS/$(dirname "$SNAPSHOT_REL")" "$(dirname "$DECOY")" "$TMP/env host"
echo '{"config":{"version":"snap","models":{"both":{"pricing":{"input_per_mtok":1}}}}}' >"$LISTS/$SNAPSHOT_REL"
echo '{"config":{"version":"host","models":{"both":{"pricing":{"input_per_mtok":9}},"newer":{"pricing":{"input_per_mtok":2}}}}}' >"$DECOY"
echo '{"config":{"models":{"from-env":{"pricing":{"input_per_mtok":3}}}}}' >"$TMP/env host/list.json"

# price <model> <home> [host list variable] — the input price in the list the
# real function builds, "none" when it has none.
price() {
  local out="$TMP/built.json"
  rm -f "$out"
  (
    HOME="$2"
    if [[ -n "${3:-}" ]]; then export IRRLICHT_MODEL_CAPACITY_CACHE="$3"; else unset IRRLICHT_MODEL_CAPACITY_CACHE; fi
    write_replay_prices "$LISTS" "$out"
  ) 2>"$TMP/prices.err" || { echo "<write_replay_prices failed>"; return 0; }
  jq -r --arg m "$1" '.config.models[$m].pricing.input_per_mtok // "none"' "$out"
}
assert_eq "a model only the host's list has is priced from it" 2 "$(price newer "$TMP/host")"
assert_eq "a model both lists have keeps the snapshot's price" 1 "$(price both "$TMP/host")"
assert_eq "the host list the daemon reads from the variable is the one used" 3 "$(price from-env "$TMP/host" "$TMP/env host/list.json")"
assert_eq "no host list: the snapshot alone" "1 none" "$(price both "$TMP/nobody") $(price newer "$TMP/nobody")"
assert_eq "no host list: it says so" 1 "$(grep -c 'no usable price list on this host' "$TMP/prices.err")"
mkdir -p "$TMP/broken/.local/share/irrlicht"
echo '{"config":' >"$TMP/broken/.local/share/irrlicht/model-capacity-cache.json"
assert_eq "an unreadable host list: the snapshot alone" 1 "$(price both "$TMP/broken")"
assert_eq "an unreadable host list: it says so" 1 "$(grep -c 'no usable price list on this host' "$TMP/prices.err")"
echo '{}' >"$TMP/broken/.local/share/irrlicht/model-capacity-cache.json"
assert_eq "a host list that is no price list: the snapshot alone" 1 "$(price both "$TMP/broken")"
assert_eq "a host list that is no price list: it says so" 1 "$(grep -c 'no usable price list on this host' "$TMP/prices.err")"
echo '{"config":{"models":{}}}' >"$TMP/broken/.local/share/irrlicht/model-capacity-cache.json"
assert_eq "a host list without a model: the snapshot alone" 1 "$(price both "$TMP/broken")"
assert_eq "a host list without a model: it says so" 1 "$(grep -c 'no usable price list on this host' "$TMP/prices.err")"
: >"$LISTS/$SNAPSHOT_REL"
assert_eq "an empty snapshot is a failure" "<write_replay_prices failed>" "$(price both "$TMP/host")"
assert_eq "an empty snapshot: the message names it" 1 "$(grep -c "no prices in $LISTS/$SNAPSHOT_REL" "$TMP/prices.err")"
rm "$LISTS/$SNAPSHOT_REL"
assert_eq "no snapshot is a failure, never an empty list" "<write_replay_prices failed>" "$(price both "$TMP/host")"

# replay_lines <script> — every non-comment line that names $REPLAY_BIN or
# ${REPLAY_BIN}. The assignment `REPLAY_BIN=...` has no `$`, so it is not one.
replay_lines() { grep -E '[$][{]?REPLAY_BIN' "$1" | grep -v '^[[:space:]]*#'; }
# pin_lines <script> — every non-comment line that names the variable.
pin_lines() { grep -F 'IRRLICHT_MODEL_CAPACITY_CACHE' "$1" | grep -v '^[[:space:]]*#'; }

# --- run-cell.sh: replay_one ------------------------------------------------
n="$(replay_lines "$RUN_CELL" | grep -c .)"
[[ "$n" == 1 ]] || refuse "run-cell.sh names \$REPLAY_BIN on $n lines, want exactly 1 (inside replay_one)"
n="$(grep -c '^replay_one() {$' "$RUN_CELL")"
[[ "$n" == 1 ]] || refuse "run-cell.sh defines 'replay_one() {' $n times, want 1"
REPLAY_ONE="$(sed -n '/^replay_one() {$/,/^}$/p' "$RUN_CELL")"
case "$REPLAY_ONE" in
  *"$(replay_lines "$RUN_CELL")"*) ;;
  *) refuse "run-cell.sh's \$REPLAY_BIN line is not inside the extracted replay_one" ;;
esac

# run_replay_one <decoy|unset> — prints what the stub saw, or a refusal note.
run_replay_one() {
  local mode="$1" out="$TMP/run-cell-$1.json"
  rm -f "$out"
  (
    if [[ "$mode" == decoy ]]; then
      export IRRLICHT_MODEL_CAPACITY_CACHE="$DECOY"
    else
      unset IRRLICHT_MODEL_CAPACITY_CACHE
    fi
    # Read by the eval'd function, which the linter cannot follow.
    # shellcheck disable=SC2034
    REPO_ROOT="$FAKE_ROOT" REPLAY_BIN="$STUB" STAGING="$FAKE_STAGING"
    eval "$REPLAY_ONE"
    replay_one "$TMP/transcript.jsonl" "$out"
  ) >/dev/null 2>&1 || { echo "<replay_one returned non-zero>"; return 0; }
  cat "$out"
}

echo "== run-cell.sh replay_one pins the pricing cache =="
assert_eq "replay_one, caller exports a host cache path" "$WANT" "$(run_replay_one decoy)"
assert_eq "replay_one, caller sets nothing" "$WANT" "$(run_replay_one unset)"

# --- run-cell-multi.sh: its one replay line --------------------------------
n="$(replay_lines "$RUN_CELL_MULTI" | grep -c .)"
[[ "$n" == 1 ]] || refuse "run-cell-multi.sh names \$REPLAY_BIN on $n lines, want exactly 1"
MULTI_LINE="$(replay_lines "$RUN_CELL_MULTI")"

run_multi_line() {
  local mode="$1" staging="$FAKE_STAGING"
  rm -rf "$staging"
  mkdir -p "$staging/reports"
  (
    if [[ "$mode" == decoy ]]; then
      export IRRLICHT_MODEL_CAPACITY_CACHE="$DECOY"
    else
      unset IRRLICHT_MODEL_CAPACITY_CACHE
    fi
    # Read by the eval'd line below, which the linter cannot follow.
    # shellcheck disable=SC2034
    REPO_ROOT="$FAKE_ROOT" REPLAY_BIN="$STUB" STAGING="$staging" a="claudecode" staged_t="$TMP/transcript.jsonl"
    eval "$MULTI_LINE"
  ) >/dev/null 2>&1
  if [[ -s "$staging/reports/claudecode.staged.json" ]]; then
    cat "$staging/reports/claudecode.staged.json"
  else
    echo "<no report written>"
  fi
}

echo "== run-cell-multi.sh's replay line pins the pricing cache =="
assert_eq "multi replay, caller exports a host cache path" "$WANT" "$(run_multi_line decoy)"
assert_eq "multi replay, caller sets nothing" "$WANT" "$(run_multi_line unset)"

# --- Built before it is used ------------------------------------------------
echo "== each runner builds the list before it replays =="
# line_of <script> <text> — the number of the first line that starts with it,
# blanks aside, 0 if there is none. A commented-out line does not start with it.
line_of() {
  WANT_LINE="$2" awk '
    BEGIN { want = ENVIRON["WANT_LINE"]; sub(/^[ \t]+/, "", want) }
    { line = $0; sub(/^[ \t]+/, "", line) }
    index(line, want) == 1 { print NR; found = 1; exit }
    END { if (!found) print 0 }' "$1"
}
BUILD='write_replay_prices "$REPO_ROOT" "$STAGING/reports/prices.json" || exit 1'
for pair in "$RUN_CELL|replay_one \"\$STAGED_TRANSCRIPT\"" "$RUN_CELL_MULTI|$MULTI_LINE"; do
  script="${pair%%|*}"
  built="$(line_of "$script" "$BUILD")" used="$(line_of "$script" "${pair#*|}")"
  [[ "$used" -gt 0 ]] || refuse "$(basename "$script") has no replay call to compare with"
  if [[ "$built" -gt 0 && "$built" -lt "$used" ]]; then order=before; else order="line $built, replay on line $used"; fi
  assert_eq "$(basename "$script") builds the price list before its replay" before "$order"
done

# --- Nowhere else -----------------------------------------------------------
echo "== the variable is set on the replay command and nowhere else =="
for script in "$RUN_CELL" "$RUN_CELL_MULTI"; do
  assert_eq "$(basename "$script") names IRRLICHT_MODEL_CAPACITY_CACHE only on its replay line" \
    "$(replay_lines "$script")" "$(pin_lines "$script")"
done

if [[ $fails -gt 0 ]]; then
  echo "replay-pricing-pin_test: $fails failure(s)"
  exit 1
fi
echo "replay-pricing-pin_test: all passed"
