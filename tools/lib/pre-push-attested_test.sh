#!/usr/bin/env bash
# pre-push-attested_test.sh — hold tools/git-hooks/pre-push to its refusal of an
# unattested branch push: the real hook and the real tools/push-attested.sh in
# a sandbox repository with a local bare remote, a covered-gate list with one
# covering and one empty host, a stubbed `gh` that names the login, and a
# stubbed tools/preflight.sh that logs its calls.
#
# The refusal is something this change ADDS, so its red is proven by committed
# mutations: tools/lib/pre-push-attested-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to repo root $REPO_ROOT" >&2; exit 1; }
TMP=$(mktemp -d -t pre-push-attested) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT
unset PUSH_ATTESTED PREPUSH_UNATTESTED PREPUSH_BUDGET
export CALLS="$TMP/calls.log" REMOTE="$TMP/remote.git" STUB_LOGIN=covering
export PATH="$TMP/bin:$PATH"
LIST=tools/lib/local-preflight-covered.tsv
rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1" >&2; sed 's/^/      | /' "$CALLS" "$TMP/out" >&2; rc=1; }

mkdir -p "$TMP/bin" || exit 1
cat >"$TMP/bin/gh" <<'STUB'
#!/usr/bin/env bash
echo "gh $*" >>"$CALLS"
[[ -n "$STUB_LOGIN" ]] || exit 1
echo "$STUB_LOGIN"
STUB
chmod +x "$TMP/bin/gh"

# setup — a fresh sandbox: main is pushed, feat/x has one commit that is not.
setup() {
  rm -rf "$TMP/sb" "$REMOTE"
  : >"$CALLS"; : >"$TMP/out"
  mkdir -p "$TMP/sb/tools/lib" "$TMP/sb/tools/git-hooks" &&
    cp tools/push-attested.sh "$TMP/sb/tools/" &&
    cp tools/lib/local-preflight.sh "$TMP/sb/tools/lib/" &&
    cp tools/git-hooks/pre-push "$TMP/sb/tools/git-hooks/" &&
    printf '%s\n' 'format	v1' 'host	full	covering' 'host	empty	uncovering' \
      'gate	full	t/j	go	gofmt	covered	r' 'gate	empty	t/j	go	gofmt	excluded	r' >"$TMP/sb/$LIST" &&
    cat >"$TMP/sb/tools/preflight.sh" <<'STUB' &&
#!/usr/bin/env bash
echo "preflight $* | marker=${PUSH_ATTESTED:-none}" >>"$CALLS"
STUB
    chmod +x "$TMP/sb/tools/preflight.sh" &&
    git -c init.defaultBranch=main init -q --bare "$REMOTE" &&
    git -c init.defaultBranch=main init -q "$TMP/sb" &&
    cp tools/git-hooks/shim "$TMP/sb/.git/hooks/pre-push" &&
    chmod +x "$TMP/sb/.git/hooks/pre-push" &&
    git -C "$TMP/sb" config core.hooksPath .git/hooks &&
    git -C "$TMP/sb" config user.email t@example.invalid &&
    git -C "$TMP/sb" config user.name t &&
    git -C "$TMP/sb" remote add origin "$REMOTE" &&
    git -C "$TMP/sb" add -A && git -C "$TMP/sb" commit -q -m one &&
    git -C "$TMP/sb" push -q --no-verify origin main &&
    git -C "$TMP/sb" checkout -q -b feat/x &&
    git -C "$TMP/sb" commit -q --allow-empty -m two ||
    { echo "FAIL: could not build the sandbox" >&2; exit 1; }
}
run() { got=0; (cd "$TMP/sb" && "$@") >"$TMP/out" 2>&1 || got=$?; }
# want <name> <ref> <pushed yes|no> <gates ran yes|no> [<text in the output>]
want() {
  local pushed=no ran=no
  [[ "$(git --git-dir="$REMOTE" rev-parse -q --verify "$2")" == "$(git -C "$TMP/sb" rev-parse HEAD)" ]] && pushed=yes
  grep -q '^preflight --changed' "$CALLS" && ran=yes
  if [[ "$pushed" == "$3" && "$ran" == "$4" ]] && { [[ "$3" == yes ]] && [[ $got == 0 ]] || [[ "$3" == no && $got != 0 ]]; } &&
    grep -qF -- "${5:-}" "$TMP/out"; then
    pass "$1"
  else
    fail "$1: rc=$got pushed=$pushed ran=$ran, want pushed=$3 ran=$4 and '${5:-}'"
  fi
}
X=refs/heads/feat/x

echo "== a host that attests =="
setup; run git push origin feat/x
want "a plain push is refused before any gate runs" "$X" no no "Run instead:  tools/push-attested.sh"
setup; run tools/push-attested.sh
want "push-attested.sh gets through" "$X" yes yes "is pushed and attested"
if grep -q '^preflight --changed .*marker=none$' "$CALLS"; then
  pass "the gates do not inherit the marker"
else
  fail "the marker leaked into the gates"
fi
setup; run env PUSH_ATTESTED="$(git -C "$TMP/sb" rev-parse HEAD^)" git push origin feat/x
want "a pass on another commit does not count" "$X" no no "REFUSED"
setup; run git push origin HEAD:refs/heads/other
want "a push under another branch name is refused" refs/heads/other no no "attested other at"
setup; run env PUSH_ATTESTED="$(git -C "$TMP/sb" rev-parse HEAD)" git push origin feat/x main~0:refs/heads/second
want "one attested branch does not carry a second" "$X" no no "attested second at"
setup; run env PREPUSH_UNATTESTED=1 git push origin feat/x
want "PREPUSH_UNATTESTED=1 skips only this check" "$X" yes yes "without a status"

echo "== pushes that carry no PR commit =="
setup; git -C "$TMP/sb" tag v1; run git push origin v1
want "a tag is not asked about" refs/tags/v1 yes yes
setup; git -C "$TMP/sb" checkout -q main; git -C "$TMP/sb" commit -q --allow-empty -m three; run git push origin main
want "main is not asked about" refs/heads/main yes yes
setup; git -C "$TMP/sb" push -q --no-verify origin feat/x; run git push origin --delete feat/x
if [[ $got == 0 ]] && ! git --git-dir="$REMOTE" rev-parse -q --verify "$X" >/dev/null; then
  pass "a deletion is not asked about"
else
  fail "a deletion was refused: rc=$got"
fi

echo "== a host that cannot attest is let through, and told why =="
setup; STUB_LOGIN=uncovering run git push origin feat/x
want "a host that covers no gate" "$X" yes yes "covers no gate"
setup; STUB_LOGIN=stranger run git push origin feat/x
want "a login that maps to no host" "$X" yes yes "attests for no host"
setup; STUB_LOGIN="" run git push origin feat/x
want "a gh that does not answer" "$X" yes yes "did not answer"

echo "== a list it cannot read refuses =="
setup; printf 'not a list\n' >"$TMP/sb/$LIST"; run git push origin feat/x
want "a malformed list" "$X" no no "cannot read which gates"

if [[ $rc -eq 0 ]]; then echo "pre-push-attested: ALL PASS"; fi
exit $rc
