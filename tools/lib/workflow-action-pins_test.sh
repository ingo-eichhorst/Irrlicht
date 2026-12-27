#!/usr/bin/env bash
# workflow-action-pins_test.sh — every GitHub Action a workflow uses is named by
# its full commit, with the version behind it as a comment.
#
# A tag such as `@v7` can be moved to other code by whoever controls the
# action's repository, and the next run executes it with the job's token. A
# commit cannot be moved. The comment is what Dependabot reads to propose the
# next version (.github/dependabot.yml, "Pinned action versions"), and what a
# person reads to know which version this is.
#
# This does not ask GitHub whether the commit is the one the comment names; it
# runs offline. Compare them when a pin is changed by hand:
#   git ls-remote https://github.com/<owner>/<action> 'refs/tags/<version>*'
set -uo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

NAME=workflow-action-pins_test
cd "$(dirname "$0")/../.." || { echo "FAIL: cannot cd to the repo root" >&2; exit 1; }
fails=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1"; fails=$((fails + 1)); }
die() { echo "FAIL: $NAME — $1" >&2; exit 1; }
WORK=$(mktemp -d) || die "mktemp"
trap 'rm -rf "$WORK"' EXIT

# uses_lines <file>...: file:line:text of every line with a `uses:` key.
# Comment lines are left out, and so are keys that only end in it (statuses:).
uses_lines() {
  grep -HnE '(^|[^A-Za-z0-9_-])["'"'"']?uses["'"'"']?[[:space:]]*:' "$@" | grep -vE '^[^:]+:[0-9]+:[[:space:]]*#'
}
# unpinned <file>...: those lines that are neither pinned nor an action of this
# repository. One spelling counts as pinned. Anything this cannot read, such as
# a quoted or an inline one, is reported rather than trusted.
unpinned() {
  uses_lines "$@" | grep -vE ':[[:space:]]*(- )?uses: [A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+@[0-9a-f]{40} # v[0-9]+(\.[0-9]+)*$' |
    grep -vE ':[[:space:]]*(- )?uses: \./[A-Za-z0-9_./-]+$'
}

# two_commits <file>...: every action and version that is pinned to more than
# one commit. One of them is wrong, whichever it is.
two_commits() {
  uses_lines "$@" | sed -nE 's/.*uses: ([^@]+)@([0-9a-f]{40}) # (v[0-9.]+)$/\1 \3 \2/p' | sort -u |
    awk '{ if (++n[$1 " " $2] == 2) { print $1 " " $2; bad = 1 } } END { exit !bad }'
}

files=()
while IFS= read -r f; do files+=("$f"); done < <(git ls-files --cached --others --exclude-standard -- '.github/workflows/*.yml' '.github/workflows/*.yaml' '.github/actions/*.yml' '.github/actions/*.yaml')
[[ ${#files[@]} -gt 0 ]] || die "git lists no workflow file, so nothing was checked"
n=$(uses_lines "${files[@]}" | wc -l | tr -d ' ')
[[ "$n" -gt 0 ]] || die "found no action in ${#files[@]} workflow files, so nothing was checked"
if bad=$(unpinned "${files[@]}"); then
  fail "these actions are not pinned as \`owner/action@<40-digit commit> # vX.Y.Z\`:"
  printf '%s\n' "$bad" | sed 's/^/      /'
else
  pass "all $n actions in ${#files[@]} files are pinned to a commit"
fi
if bad=$(two_commits "${files[@]}"); then
  fail "these versions are pinned to more than one commit:"
  printf '%s\n' "$bad" | sed 's/^/      /'
else
  pass "each version stands for one commit"
fi

# ---- the check can fail -------------------------------------------------------
SHA=0123456789abcdef0123456789abcdef01234567
# want <flagged|accepted> <what> <line>
want() {
  printf 'jobs:\n  a:\n    steps:\n%s\n' "$3" >"$WORK/w.yml"
  local got=accepted
  unpinned "$WORK/w.yml" >/dev/null && got=flagged
  if [[ "$got" == "$1" ]]; then pass "$1: $2"; else fail "$got instead of $1: $2"; fi
}
want accepted "a commit with its version"      "      - uses: actions/checkout@$SHA # v7.0.1"
want accepted "an action in a sub-folder"      "        uses: github/codeql-action/init@$SHA # v3"
want accepted "an action of this repository"   "      - uses: ./.github/actions/setup"
want accepted "a comment about an action"      "      # uses: actions/checkout@v7"
want accepted "a key that ends in uses"        "      statuses: read"
want flagged  "a tag"                          "      - uses: actions/checkout@v7"
want flagged  "a full version tag"             "      - uses: actions/checkout@v7.0.1"
want flagged  "a branch"                       "      - uses: actions/checkout@main"
want flagged  "no version at all"              "      - uses: actions/checkout"
want flagged  "a short commit"                 "      - uses: actions/checkout@${SHA:0:12} # v7.0.1"
want flagged  "a commit without its version"   "      - uses: actions/checkout@$SHA"
want flagged  "a tag with a commit in a comment" "      - uses: actions/checkout@v7 # $SHA"
want flagged  "a quoted tag"                   "      - uses: \"actions/checkout@v7\""
want flagged  "a quoted key"                   "      - \"uses\": actions/checkout@v7"
want flagged  "an inline step"                 "      - {uses: actions/checkout@v7}"
want flagged  "a container image by tag"       "      - uses: docker://alpine:3"

# The same on a real workflow, with one pin taken back to its tag.
sed "s|actions/checkout@[0-9a-f]\{40\} # v7.*|actions/checkout@v7|" .github/workflows/test.yml >"$WORK/test.yml"
cmp -s .github/workflows/test.yml "$WORK/test.yml" && die "the mutation of test.yml changed nothing"
if unpinned "$WORK/test.yml" >/dev/null; then pass "flagged: test.yml with checkout back on its tag"; else fail "test.yml with checkout back on its tag went unnoticed"; fi

# And with one digit of the commit changed in one of two files, a pin that has
# the right form and names a commit nobody published. An offline check can only
# see that the two disagree.
sed -E 's|(actions/checkout@)[0-9a-f]|\1x|; s|@x|@0|' .github/workflows/test.yml >"$WORK/other.yml"
cmp -s .github/workflows/test.yml "$WORK/other.yml" && die "the second mutation of test.yml changed nothing"
unpinned "$WORK/other.yml" >/dev/null && die "the second mutation of test.yml broke the form of the pin"
if two_commits .github/workflows/test.yml "$WORK/other.yml" >/dev/null; then pass "flagged: one version with two commits"; else fail "one version with two commits went unnoticed"; fi

echo
if [[ $fails -eq 0 ]]; then echo "ALL PASS"; else echo "$fails FAILED"; exit 1; fi
