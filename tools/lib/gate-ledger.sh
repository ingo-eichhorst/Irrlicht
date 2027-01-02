#!/usr/bin/env bash
# gate-ledger.sh — the local pass ledger behind tools/preflight.sh's CACHED
# status (#2238). Sourced, never executed.
#
#   . tools/lib/gate-ledger.sh
#   gate_ledger_open "$ROOT_DIR" "${PREFLIGHT_LEDGER-}"   # state: on | off | broken
#   tree=$(gate_ledger_snapshot)                          # the work tree as a git tree id
#   input=$(gate_ledger_input_hash "$tree" core tools/x.sh)   # 1: a path has no entry
#   gate_ledger_toolchain go node                         # sets GATE_LEDGER_TOOLCHAIN
#   when=$(gate_ledger_lookup <id> <scope> <strict> "$input" "$GATE_LEDGER_TOOLCHAIN")
#   gate_ledger_record <id> <scope> <strict> "$input" "$GATE_LEDGER_TOOLCHAIN"
#   gate_ledger_suite_inputs tools/lib/x-mutations_test.sh   # 0 + paths, or 3
#   gate_ledger_close
#
# Shell options, both directions: this file requires nothing of the caller's
# options and changes none of them. Every function returns a status; none
# exits. The caller keeps `$?` reachable (`|| rc=$?` under `-e`).
#
# ---------------------------------------------------------------------------
# What a record means
#
# One line per PASS: <id> <scope> <strict> <input> <toolchain> <passed-at>,
# tab-separated, under a fixed two-line header. A later run reports CACHED
# only on an exact match of the first five fields. Only a PASS is ever
# written: a FAIL, a TIMEOUT, a NOT RUN, a scope SKIP and a self-skip (exit
# 77) never reach gate_ledger_record, because the callers call it from the
# exit-0 branch alone.
#
#   id         the gate's name in preflight's summary table, or a tools/lib
#              file's repo-relative path. `attest:` before either marks a pass
#              an attest run (tools/preflight.sh --attest) made; its input is
#              the whole tree.
#   scope      `full`, or `changed:<digest>` for a gate whose command narrows
#              itself under --changed (preflight decides which). Preflight's
#              gate_cache_lookup lets a full record answer a --changed lookup
#              too; a changed record never answers a full lookup. When neither
#              answers, it asks for the gate's attest record.
#   strict     `strict` for a tools/lib file, and for a gate gate-inputs.sh
#              marks GATE_INPUT_STRICT (today the recording-rig smoke test,
#              which runs shell test files); `any` for every other gate. A
#              strict key is recorded only when CI or MUTATION_FIXTURES_STRICT
#              is set, because a lax mutation suite on a dirty tree exits 0
#              without running.
#   input      gate_ledger_input_hash over the declared paths: their on-disk
#              content, tracked or untracked-but-not-ignored.
#   toolchain  gate_ledger_toolchain over the tools the gate depends on.
#
# What the key does NOT cover, on purpose: HEAD, git history, any environment
# variable other than the strictness pair, files outside the declared set,
# and anything fetched from the network. The declared sets live in
# tools/lib/gate-inputs.sh; docs/ci-gates.md has the table and the probe
# behind it.
#
# ---------------------------------------------------------------------------
# How the input is hashed
#
# A private copy of the index under .build/, then `git add -A` into it and
# `git write-tree`. That is the on-disk tree exactly as `git add -A` sees it:
# tracked files with their uncommitted content, untracked files that are not
# ignored, deleted files gone. The copy keeps the real index's stat cache, so
# only changed files are re-read: measured at 0.1 s for the whole 7,154-file
# tree on the Factory host (2026-12-20, `time` around the three commands).
# The real index is never written; `git add` does write blob objects for
# changed and untracked files into the shared object store, which `git gc`
# prunes like any other unreachable object.
#
# A declared path is then looked up in that tree with `git ls-tree`; a
# directory contributes its subtree id, a file its blob id. A declared path
# with no entry makes the hash fail (status 1) instead of contributing
# nothing, so a stale declaration runs the gate rather than caching it.
#
# ---------------------------------------------------------------------------
# What happens when the ledger cannot be used
#
# Every failure is printed, prefixed `gate-ledger:`, on stderr, and none of
# them is a hit. An unreadable ledger (mode 000) or one that fails to parse
# in full is not read at all: one malformed line distrusts the whole file,
# and it is not rewritten either, because rewriting would drop records this
# code cannot see. Deleting the file resets the cache.
#
# Two preflight runs in the same worktree can race on the rename: the later
# writer wins and the other's record is lost. A lost record costs one re-run
# and never a false CACHED.

# Set by gate_ledger_open. `closed` until then, so a caller that sourced this
# file but never opened it caches nothing.
GATE_LEDGER_STATE=closed
GATE_LEDGER_ROOT=""
GATE_LEDGER_FILE=""
GATE_LEDGER_TOOLCHAIN=""
_GATE_LEDGER_INDEX=""
# This file's directory. The two awk programs live beside it
# (gate-ledger-scan.awk, gate-ledger-tokens.awk); if they cannot be run, a
# lookup is loud and never a hit, and a suite is keyed on the whole tree.
_GATE_LEDGER_LIB=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)

_GATE_LEDGER_HEADER='# preflight gate ledger v1 (#2238): local to this worktree, never committed. Delete it to reset.'
_GATE_LEDGER_COLUMNS=$'# id\tscope\tstrict\tinput\ttoolchain\tpassed-at'

# Files every mutation suite reads whatever it names: the mutation harness and
# the runner that executes it.
GATE_LEDGER_SUITE_HARNESS="tools/mutate.sh tools/lib/mutation-assert.sh tools/lib/swift-mutation-assert.sh tools/lib/shell-lib-suite.sh"

# What a Go test run reads beyond the packages `go list -test -deps` names.
# go list sees imports, not file reads, so these are hand-listed from a grep
# of the tests' file reads (docs/ci-gates.md, "The probe behind the rows"):
# core and onboarding-factory tests open replaydata/, platforms/web/ and
# platforms/herdr/irrlicht-usage, core/cmd/irrlichd/ui_release_tree_test.go
# reads tools/build-release.sh, and onboarding-factory's cmd/replay reads
# tools/replay-fixtures.sh. A read added later is not caught by anything.
# The workspace's go.work and every module's go.mod/go.sum are added from
# gate_ledger_workspace_modfiles, not listed here.
GATE_LEDGER_GO_TEST_READS="replaydata platforms/web platforms/herdr tools/build-release.sh tools/replay-fixtures.sh"

# Go packages whose own tests walk the whole repository
# (tools/onboarding-factory/internal/matrix/vocabulary_test.go reads every
# source and doc file outside testdata): a suite that tests one is keyed on
# the whole tree.
GATE_LEDGER_GO_WHOLE_TREE_TESTS="tools/onboarding-factory/internal/matrix"

# How many shell files one suite's closure may scan before it is called
# unbounded and keyed on the whole tree instead.
GATE_LEDGER_SUITE_SCAN_LIMIT=40

# A scanned file matching this (outside a comment line) searches the whole
# repository, so no list of paths bounds what it reads.
_GATE_LEDGER_UNBOUNDED_RE='git[[:space:]]+(ls-files|grep)|find[[:space:]]+"?[$][{]?(REPO_ROOT|ROOT_DIR|ROOT)[}]?"?([[:space:]]|$)|find[[:space:]]+[.]([[:space:]]|$)'

_gate_ledger_loud() {
  printf 'gate-ledger: %s\n' "$*" >&2
}

# _gate_ledger_strict — true when this run is strict: the same test every
# mutation suite applies before deciding whether a dirty tree is a failure.
_gate_ledger_strict() {
  [[ -n "${CI:-}" ]] || [[ -n "${MUTATION_FIXTURES_STRICT:-}" ]]
}

# gate_ledger_open <repo-root> [setting] — setting is empty (the default
# ledger, <root>/.build/preflight-ledger.tsv), `off` (no lookup and no
# record: for tests that drive preflight with stubbed tools), or a path.
# Returns 0 for on and off, 2 for broken; broken has said why.
gate_ledger_open() {
  local root="${1:-}" setting="${2:-}" dir
  GATE_LEDGER_STATE=broken
  GATE_LEDGER_ROOT=""
  GATE_LEDGER_FILE=""
  _GATE_LEDGER_INDEX=""
  if [[ "$setting" = off ]]; then
    GATE_LEDGER_STATE=off
    return 0
  fi
  if [[ -z "$root" ]] || ! root=$(cd "$root" 2>/dev/null && pwd -P); then
    _gate_ledger_loud "cannot enter the repository root '${1:-}' — every gate runs and nothing is cached."
    return 2
  fi
  if ! git -C "$root" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    _gate_ledger_loud "$root is not a git work tree, so no input can be hashed — every gate runs and nothing is cached."
    return 2
  fi
  GATE_LEDGER_ROOT=$root
  case "$setting" in
    '') GATE_LEDGER_FILE="$root/.build/preflight-ledger.tsv" ;;
    /*) GATE_LEDGER_FILE="$setting" ;;
    *) GATE_LEDGER_FILE="$PWD/$setting" ;;
  esac
  dir=${GATE_LEDGER_FILE%/*}
  if ! mkdir -p "$dir" 2>/dev/null; then
    _gate_ledger_loud "cannot create $dir for the ledger — every gate runs and nothing is cached."
    return 2
  fi
  _GATE_LEDGER_INDEX="$dir/.preflight-ledger-index.$$"
  GATE_LEDGER_STATE=on
  return 0
}

# gate_ledger_close — remove this process's private index.
gate_ledger_close() {
  if [[ -n "$_GATE_LEDGER_INDEX" ]]; then
    rm -f "$_GATE_LEDGER_INDEX" "$_GATE_LEDGER_INDEX.lock"
  fi
  return 0
}

# gate_ledger_snapshot — print the tree id of the work tree as it is on disk.
# 2 when it cannot (said on stderr).
gate_ledger_snapshot() {
  [[ "$GATE_LEDGER_STATE" = on ]] || return 2
  local root=$GATE_LEDGER_ROOT idx=$_GATE_LEDGER_INDEX real err tree
  if [[ ! -s "$idx" ]]; then
    real=$(git -C "$root" rev-parse --path-format=absolute --git-path index 2>/dev/null)
    # -p keeps the real index's mtime, which git's racy-clean check compares
    # each entry against; a copy stamped "now" would vouch for entries the
    # real index still treats as possibly stale. Not reproduced here (Apple
    # git 2.50 caught a same-size, same-mtime edit through ctime with either
    # copy, 20 of 20 tries each), so this is the conservative choice.
    if [[ -z "$real" ]] || [[ ! -s "$real" ]] || ! cp -p "$real" "$idx" 2>/dev/null; then
      rm -f "$idx"
      if ! GIT_INDEX_FILE=$idx git -C "$root" read-tree --empty 2>/dev/null; then
        _gate_ledger_loud "cannot create a private index at $idx — this gate is not cached."
        return 2
      fi
    fi
  fi
  if ! err=$(GIT_INDEX_FILE=$idx git -C "$root" add -A -- . 2>&1 >/dev/null); then
    _gate_ledger_loud "cannot snapshot the work tree (git add -A: ${err:-no message}) — this gate is not cached."
    rm -f "$idx"
    return 2
  fi
  if ! tree=$(GIT_INDEX_FILE=$idx git -C "$root" write-tree 2>/dev/null) || [[ -z "$tree" ]]; then
    _gate_ledger_loud "cannot write the snapshot tree — this gate is not cached."
    return 2
  fi
  printf '%s\n' "$tree"
}

# gate_ledger_input_hash <tree> <path...> — print one digest over the entries
# the paths have in <tree>. `.` stands for the whole tree. 1 when a path has
# no entry (named on stderr), 2 when the tree cannot be listed.
gate_ledger_input_hash() {
  local tree="${1:-}"
  if [[ $# -gt 0 ]]; then shift; fi
  if [[ -z "$tree" ]] || [[ $# -eq 0 ]]; then
    _gate_ledger_loud "input_hash needs a tree and at least one path."
    return 2
  fi
  local p sorted whole=0 norm=() want=() listing="" missing=""
  # Normalised before the sort, not inside it: bash 3.2 cannot parse a `case`
  # arm without its leading `(` inside `$(...)`.
  for p in "$@"; do
    while :; do
      case $p in
        ./*) p=${p#./} ;;
        */) p=${p%/} ;;
        *) break ;;
      esac
    done
    norm+=("${p:-.}")
  done
  sorted=$(printf '%s\n' "${norm[@]}" | LC_ALL=C sort -u)
  # A path inside another declared path is dropped: the outer one's subtree id
  # already covers it, and `git ls-tree T -- tools tools/x.sh` descends into
  # tools/ and never prints the `tools` entry itself.
  local k covered
  while IFS= read -r p; do
    [[ -n "$p" ]] || continue
    if [[ "$p" = . ]]; then whole=1; continue; fi
    covered=0
    for k in ${want[@]+"${want[@]}"}; do
      case "$p" in "$k"/*) covered=1 ;; *) ;; esac  # outside $k
    done
    if [[ "$covered" = 0 ]]; then want+=("$p"); fi
  done <<<"$sorted"
  if [[ ${#want[@]} -gt 0 ]] &&
    ! listing=$(git -C "$GATE_LEDGER_ROOT" -c core.quotePath=false ls-tree --full-tree "$tree" -- "${want[@]}" 2>/dev/null); then
    _gate_ledger_loud "cannot list tree $tree."
    return 2
  fi
  for p in ${want[@]+"${want[@]}"}; do
    case $'\n'"$listing"$'\n' in
      *$'\t'"$p"$'\n'*) ;;
      *) missing="$missing $p" ;;
    esac
  done
  if [[ -n "$missing" ]]; then
    _gate_ledger_loud "declared input(s)$missing match nothing in the work tree — a stale declaration, so this is not cached."
    return 1
  fi
  {
    printf 'gate-ledger input v1\n'
    if [[ "$whole" = 1 ]]; then printf '040000 tree %s\t.\n' "$tree"; fi
    if [[ -n "$listing" ]]; then printf '%s\n' "$listing"; fi
  } | git hash-object --stdin
}

# _gate_ledger_version_of <cmd...> — the command's whole output on one line,
# `absent` when it is not installed, or `exit <n> <output>` when it fails.
# Deterministic either way, so a host without a tool keys the same on every
# run. The whole output and not the first line: shellcheck prints its version
# on the second.
_gate_ledger_version_of() {
  local out rc
  if ! command -v "$1" >/dev/null 2>&1; then
    printf 'absent'
    return 0
  fi
  if out=$("$@" 2>&1); then
    rc=0
  else
    rc=$?
  fi
  out=${out//$'\n'/ }
  if [[ "$rc" -ne 0 ]]; then out="exit $rc $out"; fi
  printf '%s' "$out"
}

# _gate_ledger_ars_version — the ars binary tools/ars-gate.sh would run: the
# one on PATH, else the one in GOBIN (or the first GOPATH's bin). ars-gate.sh
# installs ARS_VERSION only when neither exists, so the binary is the version,
# not the pin.
_gate_ledger_ars_version() {
  local a="" d=""
  if ! a=$(command -v ars 2>/dev/null); then
    a=""
    d=$(go env GOBIN 2>/dev/null) || d=""
    if [[ -z "$d" ]]; then
      d=$(go env GOPATH 2>/dev/null) || d=""
      d="${d%%:*}/bin"
    fi
    if [[ -x "$d/ars" ]]; then a="$d/ars"; fi
  fi
  if [[ -z "$a" ]]; then
    printf 'ars absent'
    return 0
  fi
  # The content hash as well as the version: a `go install` from a checkout
  # reports `ars version dev` whatever it was built from (measured on the
  # Factory host, 2026-12-21).
  printf 'ars %s; blob %s; %s' "$a" "$(git hash-object "$a" 2>/dev/null || echo unreadable)" "$(_gate_ledger_version_of "$a" --version)"
}

_gate_ledger_tool_version() {
  case "$1" in
    go) _gate_ledger_version_of go version ;;
    node) printf 'node %s; npm %s' "$(_gate_ledger_version_of node --version)" "$(_gate_ledger_version_of npm --version)" ;;
    swift)
      # xcodebuild exits non-zero on a Command Line Tools host. That answer is
      # as stable as a version, so the Swift build still caches there.
      printf 'swift %s; developer dir %s; xcodebuild %s' "$(_gate_ledger_version_of swift --version)" \
        "$(_gate_ledger_version_of xcode-select -p)" "$(_gate_ledger_version_of xcodebuild -version)" ;;
    jq) _gate_ledger_version_of jq --version ;;
    # A test that skips itself without tmux passes either way; `absent`
    # keys that pass apart from one that ran.
    tmux) _gate_ledger_version_of tmux -V ;;
    ars) _gate_ledger_ars_version ;;
    posix)
      # posix-lint.sh: `dash -n`, shellcheck and checkbashisms. dash has no
      # version flag, so its resolved path stands in for one.
      printf 'dash %s; shellcheck %s; checkbashisms %s' "$(command -v dash || echo absent)" \
        "$(_gate_ledger_version_of shellcheck --version)" "$(_gate_ledger_version_of checkbashisms --version)" ;;
    shell)
      # The bash the tools/lib files run under (shell_lib_suite_exec calls
      # plain `bash`), plus the tools most of them shell out to.
      printf 'bash %s; jq %s; python3 %s; shellcheck %s; git %s' \
        "$(_gate_ledger_version_of bash --version)" "$(_gate_ledger_version_of jq --version)" \
        "$(_gate_ledger_version_of python3 --version)" "$(_gate_ledger_version_of shellcheck --version)" \
        "$(_gate_ledger_version_of git --version)" ;;
    *) return 1 ;;
  esac
}

# gate_ledger_toolchain <tool...> — set GATE_LEDGER_TOOLCHAIN to one digest
# over the named tools' versions (_gate_ledger_tool_version's names: go node
# swift jq tmux ars posix shell). A tool that is not installed contributes
# `absent`, so installing it changes the digest. Each version is
# asked once per process. Sets a variable rather than printing, so the memo
# survives: a `$(...)` call would discard it with its subshell.
gate_ledger_toolchain() {
  local IFS=$' \t\n'
  local t v text=""
  # The last list's digest is reused while the list repeats: the suite runner
  # asks for `shell go node swift` once per tools/lib file.
  if [[ -n "${_GATE_LEDGER_TC_DIGEST-}" ]] && [[ "$*" = "${_GATE_LEDGER_TC_ARGS-}" ]]; then
    GATE_LEDGER_TOOLCHAIN=$_GATE_LEDGER_TC_DIGEST
    return 0
  fi
  GATE_LEDGER_TOOLCHAIN=""
  for t in "$@"; do
    # The memo is named after $t, so $t must be a plain word before it
    # reaches eval; _gate_ledger_tool_version's case is the list of names.
    case "$t" in '' | *[!a-z]*)
      _gate_ledger_loud "unknown toolchain name '$t'."
      return 2 ;;
      *) ;; # a plain word
    esac
    eval "v=\${_GATE_LEDGER_TC_$t-}"
    if [[ -z "$v" ]]; then
      if ! v=$(_gate_ledger_tool_version "$t"); then
        _gate_ledger_loud "unknown toolchain name '$t'."
        return 2
      fi
      eval "_GATE_LEDGER_TC_$t=\$v"
    fi
    text="$text$t: $v"$'\n'
  done
  GATE_LEDGER_TOOLCHAIN=$(printf 'gate-ledger toolchain v1\n%s' "$text" | git hash-object --stdin) || return 2
  [[ -n "$GATE_LEDGER_TOOLCHAIN" ]] || return 2
  _GATE_LEDGER_TC_ARGS="$*"
  _GATE_LEDGER_TC_DIGEST=$GATE_LEDGER_TOOLCHAIN
}

# _gate_ledger_scan <lookup|keep> <file> — validate the whole ledger and, for
# `lookup`, print the passed-at of the last record matching GL_ID GL_SCOPE
# GL_STRICT GL_INPUT GL_TC (exit 0 hit, 1 miss); for `keep`, print every
# record except those a new record for GL_ID/GL_SCOPE/GL_STRICT replaces
# (exit 0). Exit 3 and one line saying why on any malformed line.
_gate_ledger_scan() {
  GL_MODE="$1" GL_HEADER="$_GATE_LEDGER_HEADER" GL_COLUMNS="$_GATE_LEDGER_COLUMNS" \
    awk -F '\t' -f "$_GATE_LEDGER_LIB/gate-ledger-scan.awk" "$2"
}

# gate_ledger_lookup <id> <scope> <strict> <input> <toolchain> — print the
# passed-at of a matching record. 0 hit, 1 miss (including: no ledger yet,
# ledger off or broken), 2 the ledger exists and cannot be trusted (said on
# stderr). Never 0 for a ledger it could not read in full.
gate_ledger_lookup() {
  [[ "$GATE_LEDGER_STATE" = on ]] || return 1
  local f=$GATE_LEDGER_FILE out rc
  [[ -e "$f" ]] || return 1
  if [[ ! -r "$f" ]]; then
    _gate_ledger_loud "cannot read the ledger $f — nothing is reported CACHED from it. Fix its permissions or delete it."
    return 2
  fi
  # `|| rc=$?`, never `rc=$?` on the next line: under a caller's -e a failing
  # assignment aborts before that line (shell-lib-errexit_test.sh).
  rc=0
  out=$(GL_ID="$1" GL_SCOPE="$2" GL_STRICT="$3" GL_INPUT="$4" GL_TC="$5" _gate_ledger_scan lookup "$f") || rc=$?
  case "$rc" in
    0)
      printf '%s\n' "$out"
      return 0 ;;
    1) return 1 ;;
    *)
      _gate_ledger_loud "the ledger $f is unreadable or malformed (${out:-awk exit $rc}) — nothing is reported CACHED from it. Delete it to reset."
      return 2 ;;
  esac
}

# gate_ledger_record <id> <scope> <strict> <input> <toolchain> — add one PASS,
# replacing the previous record for the same id, scope class (full or
# changed) and strictness. Written to a temp file beside the ledger and
# renamed over it. 0 recorded; 2 not (said on stderr), and an existing ledger
# that cannot be read or parsed is left exactly as it is.
gate_ledger_record() {
  [[ "$GATE_LEDGER_STATE" = on ]] || return 2
  local f=$GATE_LEDGER_FILE dir kept="" tmp now rc
  dir=${f%/*}
  if [[ -e "$f" ]]; then
    if [[ ! -r "$f" ]]; then
      _gate_ledger_loud "cannot read the ledger $f, so this pass is NOT recorded (writing would drop records it cannot see). Fix its permissions or delete it."
      return 2
    fi
    rc=0
    kept=$(GL_ID="$1" GL_SCOPE="$2" GL_STRICT="$3" _gate_ledger_scan keep "$f") || rc=$?
    if [[ "$rc" -ne 0 ]]; then
      _gate_ledger_loud "the ledger $f is malformed (${kept:-awk exit $rc}), so this pass is NOT recorded. Delete it to reset."
      return 2
    fi
  fi
  now=$(date -u +%Y-%m-%dT%H:%M:%SZ) || return 2
  if ! tmp=$(mktemp "$dir/.preflight-ledger.XXXXXX" 2>/dev/null); then
    _gate_ledger_loud "cannot create a temp file in $dir — this pass is NOT recorded."
    return 2
  fi
  if ! {
    printf '%s\n%s\n' "$_GATE_LEDGER_HEADER" "$_GATE_LEDGER_COLUMNS" &&
      if [[ -n "$kept" ]]; then printf '%s\n' "$kept"; fi &&
      printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$4" "$5" "$now"
  } >"$tmp"; then
    rm -f "$tmp"
    _gate_ledger_loud "cannot write the ledger $f — this pass is NOT recorded."
    return 2
  fi
  # The file about to replace the ledger must pass the same scan every reader
  # applies, so a key that would write a malformed line (a tab in the id, a
  # digest that is not hex) is refused here rather than poisoning the ledger.
  if ! _gate_ledger_scan keep "$tmp" >/dev/null; then
    rm -f "$tmp"
    _gate_ledger_loud "refusing to record a malformed key for '${1:-}' — not recorded."
    return 2
  fi
  if ! mv -f "$tmp" "$f"; then
    rm -f "$tmp"
    _gate_ledger_loud "cannot write the ledger $f — this pass is NOT recorded."
    return 2
  fi
  return 0
}

# ---------------------------------------------------------------------------
# Per-suite input sets (#2238)
#
# gate_ledger_suite_inputs <tools/lib/x-mutations_test.sh> — print the
# repo-relative paths one mutation suite reads, one per line, sorted. Exit 3
# (reason on stderr) when no list bounds it; the ledger treats that as "the
# whole tree". Never exit 0 with nothing printed. It keys a suite's pass
# record; which suites a diff selects is tools/lib/mutation-subjects.tsv's to
# say (tools/lib/mutation-scope.sh).
#
# The derivation, for a *-mutations_test.sh file only (every other tools/lib
# test is keyed on the whole tree):
#   1. the suite and GATE_LEDGER_SUITE_HARNESS;
#   2. every path literal on a non-comment line of the suite, resolved
#      against the repo root, the file's own directory, tools/lib and tools —
#      with and without its first segment, so `$REPO_ROOT/tools/x.sh` and
#      `$DIR/x_test.sh` both resolve — kept when it exists;
#   3. step 2 again for every shell or workflow file found (the lock tests it
#      names, the scripts those drive), up to GATE_LEDGER_SUITE_SCAN_LIMIT;
#   4. for every `./pkg` or `./pkg/...` literal and every named .go file, the
#      in-repo directories of `go list -test -deps`, their modules' go.mod and
#      go.sum, and GATE_LEDGER_GO_TEST_READS;
#   5. for every path inside a directory holding package.json or
#      Package.swift, that whole package, plus the files its tests import
#      from outside it (_gate_ledger_package_reads);
#   6. ignored paths dropped (they are build output, not inputs).
# A scanned file that lists or greps the whole repository (see
# _GATE_LEDGER_UNBOUNDED_RE), a closure wider than the limit, or a failing
# `go list` makes the suite unbounded.
#
# This is a heuristic over shell and workflow literals. A read that a Go, JS
# or Swift test builds from path pieces is invisible to it and is DROPPED,
# not widened, unless a hand-kept list above names it
# (GATE_LEDGER_GO_TEST_READS, GATE_LEDGER_GO_WHOLE_TREE_TESTS,
# _gate_ledger_package_reads). CI never reads a ledger, and neither does
# tools/mutation-run.sh, which executes every suite once a week and before a
# release, so a read missed here can leave a stale CACHED locally until then.

# _gate_ledger_package_reads <package-dir> — files a package's tests read
# from outside it, hand-listed from a grep of its test sources for `..` and
# repo-root joins (2026-12-21). gate-ledger_test.sh's literal_reads checks
# these lists against what the tests name: path literals, literals joined
# onto a directory the same source names (a bare file name passed to a
# helper that joins a repo directory), and the paths `npm test` reaches
# through shell (its script, and every shell file that names, `source`d ones
# included). Its comment lists the shapes it cannot see. Two entries below
# are there only because that check cannot tell them from a read, and a
# wider set costs a re-run, never a false CACHED: `.env.example`, a fixture
# string in release-files.test.js's .dockerignore matcher table, and
# tools/mutate.sh, which frame-src-mutation.sh names after the `return` its
# sourced half stops at.
_gate_ledger_package_reads() {
  case "$1" in
    platforms/web) printf '%s\n' core/cmd/irrlichtrelay/push_diagnostic.go core/domain/notify/engine.go \
      core/domain/session/session.go core/domain/session/metrics.go core/domain/session/session_error.go \
      platforms/macos/Irrlicht/Theme/Tokens.swift platforms/macos/Irrlicht/Views/HistoryAutonomyView.swift \
      tools/build-release.sh examples/relay/Dockerfile .dockerignore site .env.example ;;
    platforms/claude-code) printf '%s\n' platforms/web ;;
    platforms/herdr) printf '%s\n' platforms/claude-code/lib tools/irrlicht-design-system/colors_and_type.css core/domain/session/session.go ;;
    platforms/vscode) printf '%s\n' core/domain/session/session.go platforms/web/irrlicht.css \
      tools/lib/checker-assert.sh tools/mutate.sh ;;
    platforms/macos) printf '%s\n' core/domain/session/metrics.go core/cmd/irrlichd/testdata/push/session_updated.golden.json \
      .github/workflows/macos-swift.yml platforms/web/snapshots/quotaBalanceCases.json \
      platforms/web/snapshots/planCostCases.json platforms/web/snapshots/planHistoryCases.json \
      platforms/web/snapshots/numbersOnlyNotes.json \
      platforms/web/snapshots/historyMachinesCases.json ;;
    *) ;; # the tests of any other package read only their own tree
  esac
  return 0
}

# _gate_ledger_root — print the repository root: GATE_LEDGER_ROOT when
# gate_ledger_open set one, else git's top level for the current directory
# (`gate_ledger_open ... off` leaves it empty). 1 when neither exists, said
# on stderr. The one resolver gate_ledger_suite_inputs and
# gate_ledger_workspace_modfiles share, so the two cannot disagree.
_gate_ledger_root() {
  local root=${GATE_LEDGER_ROOT:-}
  if [[ -z "$root" ]] &&
    { ! root=$(git rev-parse --show-toplevel 2>/dev/null) || [[ -z "$root" ]] ||
      ! root=$(cd "$root" 2>/dev/null && pwd -P); }; then
    _gate_ledger_loud "not inside a git work tree, and no repository root was given"
    return 1
  fi
  printf '%s\n' "$root"
}

# gate_ledger_workspace_modfiles — go.work, go.work.sum and the go.mod/go.sum
# of every module go.work uses, one per line, those that exist. In workspace
# mode the build list is chosen over all of them, so a version bump in any
# module's go.mod changes what every other module builds against. The module
# list is Go's own parse of go.work (`go work edit -json`, as
# tools/security-scan.sh reads it since #1291), so a quoted or raw-string
# `use` path cannot drop out, and a new module joins without an edit here.
# GOTOOLCHAIN=local: computing a key never downloads a toolchain. Exit 2
# (loud) whenever it cannot vouch for the list rather than print a shorter
# one: no repository root (_gate_ledger_root), go.work unreadable or naming
# no module, a Use entry whose DiskPath is missing, empty or not a string,
# and a `use` path that is absolute or leaves the repository. gate-ledger_test.sh
# has a case for each.
gate_ledger_workspace_modfiles() {
  local root json mods m f
  root=$(_gate_ledger_root) || return 2
  [[ -e "$root/go.work" ]] || return 0
  # jq fails (exit 5) on a Use entry without a non-empty string DiskPath:
  # `.DiskPath` alone prints `null` for a missing one, which then names no
  # go.mod and drops out silently.
  if ! json=$(cd "$root" && GOTOOLCHAIN=local go work edit -json go.work 2>/dev/null) ||
    ! mods=$(printf '%s\n' "$json" | jq -r '[.Use[]?] | if length == 0 then error("no use")
        else .[] | .DiskPath | if type == "string" and length > 0 then . else error("bad DiskPath") end end' 2>/dev/null) ||
    [[ -z "$mods" ]]; then
    _gate_ledger_loud "cannot read the modules of $root/go.work (go work edit -json | jq): no module, or a use entry without a disk path."
    return 2
  fi
  while IFS= read -r m; do
    case "$m" in
      /*)
        _gate_ledger_loud "$root/go.work uses $m, an absolute path; only a module inside the repository can be keyed."
        return 2 ;;
      *) ;; # relative: checked against the root next
    esac
    # Lexically, as Go joins it to go.work's directory: `..` past the root
    # leaves the repository.
    if ! printf '%s\n' "$m" | awk -F/ '{ d = 0; for (i = 1; i <= NF; i++) { if ($i == "..") d--; else if ($i != "" && $i != ".") d++; if (d < 0) exit 1 } }'; then
      _gate_ledger_loud "$root/go.work uses $m, which leaves the repository; only a module inside it can be keyed."
      return 2
    fi
  done <<<"$mods"
  for f in go.work go.work.sum; do
    if [[ -e "$root/$f" ]]; then printf '%s\n' "$f"; fi
  done
  while IFS= read -r m; do
    m=${m#./}
    m=${m%/}
    [[ -n "$m" ]] && [[ "$m" != . ]] || continue
    for f in go.mod go.sum; do
      if [[ -e "$root/$m/$f" ]]; then printf '%s\n' "$m/$f"; fi
    done
  done <<<"$mods"
  if [[ -e "$root/go.mod" ]]; then printf '%s\n' go.mod; fi
  if [[ -e "$root/go.sum" ]]; then printf '%s\n' go.sum; fi
  return 0
}

gate_ledger_suite_inputs() {
  # The lists below are split on whitespace; a caller's IFS must not change that.
  local IFS=$' \t\n'
  local suite="${1:-}" root
  root=$(_gate_ledger_root) || return 3
  case "$suite" in
    "$root"/*) suite=${suite#"$root"/} ;;
    /*)
      _gate_ledger_loud "$suite is outside $root"
      return 3 ;;
    *) ;; # already relative to the root
  esac
  suite=${suite#./}
  if [[ ! -f "$root/$suite" ]]; then
    _gate_ledger_loud "no such suite: $suite"
    return 3
  fi
  case "${suite##*/}" in
    *-mutations_test.sh) ;;
    *)
      _gate_ledger_loud "$suite is not a *-mutations_test.sh suite; it is keyed on the whole tree"
      return 3 ;;
  esac

  local set=$'\n' queue=("$suite") scanned=$'\n' f n=0 kind p rec first d
  local go_pats=() h urc toks
  for h in "$suite" $GATE_LEDGER_SUITE_HARNESS; do
    if [[ -e "$root/$h" ]]; then set="$set$h"$'\n'; fi
  done

  while [[ ${#queue[@]} -gt 0 ]]; do
    f=${queue[0]}
    queue=(${queue[@]+"${queue[@]:1}"})
    case "$scanned" in *$'\n'"$f"$'\n'*) continue ;; *) ;; esac  # not scanned yet
    scanned="$scanned$f"$'\n'
    n=$((n + 1))
    if [[ "$n" -gt "$GATE_LEDGER_SUITE_SCAN_LIMIT" ]]; then
      _gate_ledger_loud "$suite reaches more than $GATE_LEDGER_SUITE_SCAN_LIMIT scripts; keyed on the whole tree"
      return 3
    fi
    # A scan that cannot run narrows nothing: it keys the suite on the whole
    # tree, as a whole-repository search does.
    urc=0
    GL_RE="$_GATE_LEDGER_UNBOUNDED_RE" awk '!/^[[:space:]]*#/ && $0 ~ ENVIRON["GL_RE"] { found = 1; exit } END { exit !found }' "$root/$f" || urc=$?
    if [[ "$urc" -eq 0 ]]; then
      _gate_ledger_loud "$f (reached from $suite) searches the whole repository; keyed on the whole tree"
      return 3
    fi
    if [[ "$urc" -ne 1 ]] || ! toks=$(GL_FDIR="${f%/*}" awk -f "$_GATE_LEDGER_LIB/gate-ledger-tokens.awk" "$root/$f"); then
      _gate_ledger_loud "cannot scan $f (reached from $suite); keyed on the whole tree"
      return 3
    fi
    while IFS=$'\t' read -r kind p rec; do
      [[ -n "$p" ]] && [[ -e "$root/$p" ]] || continue
      if [[ "$kind" = G ]]; then
        if [[ -d "$root/$p" ]]; then
          if [[ "$rec" = 1 ]]; then go_pats+=("./$p/..."); else go_pats+=("./$p"); fi
        fi
        continue
      fi
      case "$set" in *$'\n'"$p"$'\n'*) continue ;; *) ;; esac  # not in the set yet
      set="$set$p"$'\n'
      case "$p" in *.go) go_pats+=("./${p%/*}") ;; *) ;; esac  # no Go file, no package to list
      [[ -f "$root/$p" ]] || continue
      case "$p" in
        *.sh | *.bash | *.yml | *.yaml) queue+=("$p") ;;
        *.*) ;;
        *)
          first=""
          IFS= read -r first <"$root/$p" 2>/dev/null || true
          case "$first" in '#!'*sh*) queue+=("$p") ;; *) ;; esac ;;  # no shell script, so nothing to follow
      esac
    done <<<"$toks"
  done

  # A Go pattern counts only if git can see a .go file there (a direct child,
  # or any below for `/...`): the same tracked-or-untracked-not-ignored rule
  # the paths get below. A token naming an ignored directory (`.build`) would
  # otherwise fail `go list` and key the whole suite on the whole tree. A
  # pattern over a package in GATE_LEDGER_GO_WHOLE_TREE_TESTS unbounds the
  # suite.
  local gp gd gfiles visible_pats=()
  for gp in ${go_pats[@]+"${go_pats[@]}"}; do
    gd=${gp#./}
    gd=${gd%/...}
    if ! gfiles=$(git -C "$root" --literal-pathspecs ls-files -co --exclude-standard -- "$gd" 2>/dev/null); then
      _gate_ledger_loud "cannot list the files git sees under $gd; keyed on the whole tree"
      return 3
    fi
    case "$gp" in
      */...) gfiles=$(printf '%s\n' "$gfiles" | awk '/\.go$/') ;;
      *) gfiles=$(printf '%s\n' "$gfiles" | GL_D="$gd/" awk 'index($0, ENVIRON["GL_D"]) == 1 && substr($0, length(ENVIRON["GL_D"]) + 1) ~ /^[^\/]+\.go$/') ;;
    esac
    if [[ -z "$gfiles" ]]; then continue; fi
    for h in $GATE_LEDGER_GO_WHOLE_TREE_TESTS; do
      case "$h" in "$gd" | "$gd"/*)
        echo "gate-ledger: $suite tests $h, whose tests walk the whole repository; keyed on the whole tree" >&2
        return 3 ;;
        *) ;; # not under $gd
      esac
    done
    visible_pats+=("$gp")
  done
  go_pats=(${visible_pats[@]+"${visible_pats[@]}"})

  if [[ ${#go_pats[@]} -gt 0 ]]; then
    local golist dir mod
    if ! golist=$(cd "$root" && go list -test -deps -f '{{if not .Standard}}{{.Dir}}{{"\t"}}{{with .Module}}{{.Dir}}{{end}}{{end}}' "${go_pats[@]}" 2>/dev/null); then
      _gate_ledger_loud "go list failed for $suite's packages; keyed on the whole tree"
      return 3
    fi
    while IFS=$'\t' read -r dir mod; do
      case "$dir" in "$root"/*) set="$set${dir#"$root"/}"$'\n' ;; *) ;; esac  # outside the repository: nothing here to hash
      case "$mod" in
        "$root"/*)
          mod=${mod#"$root"/}
          set="$set$mod/go.mod"$'\n'
          if [[ -e "$root/$mod/go.sum" ]]; then set="$set$mod/go.sum"$'\n'; fi ;;
        *) ;; # empty, or a module outside the repository
      esac
    done <<<"$golist"
    for h in $GATE_LEDGER_GO_TEST_READS; do
      if [[ -e "$root/$h" ]]; then set="$set$h"$'\n'; fi
    done
    if ! h=$(gate_ledger_workspace_modfiles); then
      _gate_ledger_loud "cannot read go.work's modules; $suite keyed on the whole tree"
      return 3
    fi
    set="$set$h"$'\n'
  fi

  # Package roots: walk up from every member; a package.json or Package.swift
  # brings the whole package and its out-of-package reads.
  local extra=$'\n'
  while IFS= read -r p; do
    [[ -n "$p" ]] || continue
    if [[ -d "$root/$p" ]]; then d=$p; else d=${p%/*}; [[ "$d" != "$p" ]] || d=""; fi
    while [[ -n "$d" ]]; do
      if [[ -e "$root/$d/package.json" ]] || [[ -e "$root/$d/Package.swift" ]]; then
        extra="$extra$d"$'\n'
        extra="$extra$(_gate_ledger_package_reads "$d")"$'\n'
      fi
      case "$d" in */*) d=${d%/*} ;; *) d="" ;; esac
    done
  done <<<"$set"

  # Keep a candidate only when git sees it: a tracked or untracked,
  # not-ignored file, or a directory holding one, compared byte for byte.
  # `[[ -e ]]` alone says yes to `.Claude/x` on a case-insensitive filesystem
  # (pr-merge-candidates' fixtures name one) and to a directory holding only
  # ignored build output, and neither has an entry to hash.
  local all out
  all=$(printf '%s\n%s\n' "$set" "$extra" | LC_ALL=C sort -u)
  out=$(printf '%s\n' "$all" | awk 'NF' | tr '\n' '\0' |
    xargs -0 git -C "$root" --literal-pathspecs ls-files -co --exclude-standard -- 2>/dev/null |
    GL_ALL="$all" awk '
      BEGIN { n = split(ENVIRON["GL_ALL"], a, "\n"); for (i = 1; i <= n; i++) if (a[i] != "") want[a[i]] = 1 }
      {
        p = $0
        while (p != "") {
          if (p in want) keep[p] = 1
          if (index(p, "/") == 0) break
          sub(/\/[^\/]*$/, "", p)
        }
      }
      END { for (p in keep) print p }' | LC_ALL=C sort)
  if [[ -z "$out" ]]; then
    _gate_ledger_loud "derived nothing for $suite"
    return 3
  fi
  printf '%s\n' "$out"
}

# ---------------------------------------------------------------------------
# The per-file cache tools/lib/shell-lib-suite.sh calls (opt-in: only when
# its caller sets SHELL_LIB_SUITE_CACHE).

GATE_LEDGER_SUITE_HIT=""
_GATE_LEDGER_SK_ID=""
_GATE_LEDGER_SK_PATHS=""
_GATE_LEDGER_SK_INPUT=""
_GATE_LEDGER_SK_TC=""

# gate_ledger_suite_key <file> — compute and keep the key of one tools/lib
# file: id = its repo-relative path, inputs = gate_ledger_suite_inputs or the
# whole tree, toolchain = shell go node swift. 1 when it cannot.
gate_ledger_suite_key() {
  local file="${1:-}" dir base rel paths tree input
  _GATE_LEDGER_SK_ID=""
  [[ "$GATE_LEDGER_STATE" = on ]] || return 1
  dir=$(cd "$(dirname "$file")" 2>/dev/null && pwd -P) || return 1
  base=${file##*/}
  case "$dir/$base" in
    "$GATE_LEDGER_ROOT"/*) rel=${dir#"$GATE_LEDGER_ROOT"/}/$base ;;
    *) return 1 ;;
  esac
  paths=$(gate_ledger_suite_inputs "$rel" 2>/dev/null) || paths=.
  gate_ledger_toolchain shell go node swift || return 1
  tree=$(gate_ledger_snapshot) || return 1
  # shellcheck disable=SC2086  # one path per line, none with whitespace
  if ! input=$(IFS=$'\n'; gate_ledger_input_hash "$tree" $paths 2>/dev/null); then
    paths=.
    input=$(gate_ledger_input_hash "$tree" .) || return 1
  fi
  _GATE_LEDGER_SK_ID=$rel
  _GATE_LEDGER_SK_PATHS=$paths
  _GATE_LEDGER_SK_INPUT=$input
  _GATE_LEDGER_SK_TC=$GATE_LEDGER_TOOLCHAIN
  return 0
}

# gate_ledger_suite_lookup <file> — 0 when the file's exact inputs passed a
# strict run before, with GATE_LEDGER_SUITE_HIT set to
# "CACHED <hash> (passed <ts>)", the line the runner prints.
# Only strict records exist for tools/lib files, so a lax run may use them
# too: it would have run the same file the same way or skipped it.
gate_ledger_suite_lookup() {
  local when
  # shellcheck disable=SC2034  # this IS the function's output, read by shell-lib-suite.sh
  GATE_LEDGER_SUITE_HIT=""
  gate_ledger_suite_key "$1" || return 1
  when=$(gate_ledger_lookup "$_GATE_LEDGER_SK_ID" full strict "$_GATE_LEDGER_SK_INPUT" "$_GATE_LEDGER_SK_TC") || return 1
  # shellcheck disable=SC2034  # the function's output (above)
  GATE_LEDGER_SUITE_HIT="CACHED ${_GATE_LEDGER_SK_INPUT:0:12} (passed $when)"
  return 0
}

# gate_ledger_suite_record — after the file last keyed by gate_ledger_suite_key
# exited 0: record it when this run is strict and its inputs are what they
# were before it ran (a mutation left applied, or an edit made meanwhile,
# changes them). 0 recorded or nothing to record; 2 not recorded, said why.
gate_ledger_suite_record() {
  local tree post
  [[ -n "$_GATE_LEDGER_SK_ID" ]] || return 2
  _gate_ledger_strict || return 0
  tree=$(gate_ledger_snapshot) || return 2
  # shellcheck disable=SC2086  # one path per line, none with whitespace
  post=$(IFS=$'\n'; gate_ledger_input_hash "$tree" $_GATE_LEDGER_SK_PATHS 2>/dev/null) || post=""
  if [[ "$post" != "$_GATE_LEDGER_SK_INPUT" ]]; then
    _gate_ledger_loud "$_GATE_LEDGER_SK_ID passed, but its inputs changed while it ran — not recorded."
    return 2
  fi
  gate_ledger_record "$_GATE_LEDGER_SK_ID" full strict "$_GATE_LEDGER_SK_INPUT" "$_GATE_LEDGER_SK_TC"
}

# The attest run's per-file records: id `attest:<repo-relative path>`, and the
# whole tree as the input. Only an attest run (tools/preflight.sh --attest)
# writes them, so one can only mean that this file passed in an attest run on
# this exact tree: a record from any other run, or one keyed on a derived
# input set, never answers an attestation. Only an attest run reads them too:
# shell-lib-suite.sh records an attest run's pass under the file's plain key
# as well, and that is the record any other run finds.
_GATE_LEDGER_SA_FILE=""
_GATE_LEDGER_SA_ID=""
_GATE_LEDGER_SA_TREE=""
_GATE_LEDGER_SA_TC=""

# gate_ledger_suite_attest_key <file> — compute and keep the attest key of one
# tools/lib file. 1 when it cannot.
gate_ledger_suite_attest_key() {
  local file="${1:-}" dir
  _GATE_LEDGER_SA_ID=""
  [[ "$GATE_LEDGER_STATE" = on ]] || return 1
  dir=$(cd "$(dirname "$file")" 2>/dev/null && pwd -P) || return 1
  case "$dir/" in
    "$GATE_LEDGER_ROOT"/*) ;;
    *) return 1 ;;
  esac
  gate_ledger_toolchain shell go node swift || return 1
  _GATE_LEDGER_SA_TC=$GATE_LEDGER_TOOLCHAIN
  _GATE_LEDGER_SA_TREE=$(gate_ledger_snapshot) || return 1
  _GATE_LEDGER_SA_FILE=$file
  _GATE_LEDGER_SA_ID="attest:${dir#"$GATE_LEDGER_ROOT"/}/${file##*/}"
  return 0
}

# gate_ledger_suite_attest_lookup <file> — 0 when an attest run passed the file
# on this exact tree, with GATE_LEDGER_SUITE_HIT set as
# gate_ledger_suite_lookup sets it.
gate_ledger_suite_attest_lookup() {
  local when
  # shellcheck disable=SC2034  # this IS the function's output, read by shell-lib-suite.sh
  GATE_LEDGER_SUITE_HIT=""
  gate_ledger_suite_attest_key "$1" || return 1
  when=$(gate_ledger_lookup "$_GATE_LEDGER_SA_ID" full strict "$_GATE_LEDGER_SA_TREE" "$_GATE_LEDGER_SA_TC") || return 1
  # shellcheck disable=SC2034  # the function's output (above)
  GATE_LEDGER_SUITE_HIT="CACHED ${_GATE_LEDGER_SA_TREE:0:12} (attested $when)"
  return 0
}

# gate_ledger_suite_attest_record — after the file last keyed by
# gate_ledger_suite_attest_key exited 0: record it when this run is strict and
# the tree is what it was before the file ran. 0 recorded or nothing to
# record; 2 not recorded, said why.
gate_ledger_suite_attest_record() {
  local before=$_GATE_LEDGER_SA_TREE
  [[ -n "$_GATE_LEDGER_SA_ID" ]] || return 2
  _gate_ledger_strict || return 0
  gate_ledger_suite_attest_key "$_GATE_LEDGER_SA_FILE" || return 2
  if [[ "$_GATE_LEDGER_SA_TREE" != "$before" ]]; then
    _gate_ledger_loud "$_GATE_LEDGER_SA_ID passed, but the tree changed while it ran — not recorded."
    return 2
  fi
  gate_ledger_record "$_GATE_LEDGER_SA_ID" full strict "$_GATE_LEDGER_SA_TREE" "$_GATE_LEDGER_SA_TC"
}
