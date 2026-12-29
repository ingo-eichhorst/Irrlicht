#!/usr/bin/env bash
# vscode-publish_test.sh — drives tools/vscode-publish.sh (#2174) against stub
# vsce, ovsx, curl, gh, security and release-keychain.sh. Every stub logs its
# argv (and the publishing stubs their credential environment) and exits 64 on
# any call it does not model, so a case that reaches a real registry, the real
# keychain or GitHub fails instead of passing quietly.
#
# Each case runs the script under `env -i` with a pinned PATH and a temporary
# HOME: this suite also runs on the release host, which has a real release
# keychain and a real password file, and none of them must be reachable from
# here. Every case also sets a stray VSCE_PAT, AZURE_AUTHORITY_HOST and
# OVSX_REGISTRY_URL, which the script must keep away from its publishing
# children.
#
# The registry responses the stubs serve are the shapes probed on 2026-12-12,
# committed under tools/lib/testdata/vscode-publish/ (see its README.md).
#
# Cases, as the #2174 triage names them:
#   a  the listing already reports the version: no publish, exit 0
#   b  a missing keychain item / missing configuration: named, no publish,
#      never the "already published" line
#   c  the listing still lacks the version after publishing: fails at the
#      deadline and names the elapsed seconds
#   d  one registry's publish fails: the other still publishes
#   e  a listing that cannot be read: "could not read", no publish
#   f  a first publish on both registries
#   g  each publishing child gets its credential and no other variable of
#      its tool's prefix; every case also checks that no secret is on any
#      argv, stdout or stderr
#   h  release missing, checksum mismatch, version mismatch: nothing published
#   i  the keychain is locked again right after the read when this run
#      unlocked it, and left alone when it was already unlocked
#   check  --check reads both listings, reads no credential and publishes
#      nothing; it exits 0 only when both report the version
#
# VSCODE_PUBLISH_TEST_ONLY=<case title> runs that one case's script runs and
# assertions. Every other case still sets up its world, which is cheap, but
# skips the run. The mutation fixtures (vscode-publish-mutations_test.sh) use
# it so each mutation pays for its own case only. A title no case has fails
# the run without a FAIL: line, so a typo cannot read as a pass.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
NAME="vscode-publish_test"
SCRIPT="$REPO_ROOT/tools/vscode-publish.sh"
FIXTURES="$DIR/testdata/vscode-publish"
V=0.6.11
EXT_ID=irrlicht.irrlicht-vscode
OVSX_URL="https://open-vsx.org/api/irrlicht/irrlicht-vscode/$V"
MKT_ITEM=irrlicht-vsce-client-secret
OVSX_ITEM=irrlicht-ovsx-pat
MKT_SECRET_VALUE='mkt-client-secret-7f3a9c1d'
OVSX_SECRET_VALUE='ovsx-token-2b8e41aa'

fails=0
ONLY="${VSCODE_PUBLISH_TEST_ONLY:-}"
SKIPPING=0
CASES_RUN=0
pass() {
    [[ $SKIPPING -eq 1 ]] && return 0
    printf 'PASS: %s\n' "$1"
}
fail() {
    [[ $SKIPPING -eq 1 ]] && return 0
    printf 'FAIL: %s\n' "$1"
    [[ $# -gt 1 ]] && printf '      %s\n' "$2"
    fails=$((fails + 1))
    return 0
}
assert_eq() {
    if [[ "$1" == "$2" ]]; then pass "$3"; else fail "$3" "expected [$2] got [$1]"; fi
}
assert_contains() {
    case "$1" in
        *"$2"*) pass "$3" ;;
        *) fail "$3" "expected to find [$2] in: $(printf '%s' "$1" | head -c 600)" ;;
    esac
}
assert_not_contains() {
    case "$1" in
        *"$2"*) fail "$3" "did not expect [$2] in: $(printf '%s' "$1" | head -c 600)" ;;
        *) pass "$3" ;;
    esac
}

for tool in jq zip unzip shasum; do
    command -v "$tool" >/dev/null 2>&1 || { echo "FAIL: $NAME needs '$tool' on PATH"; exit 1; }
done
[[ -f "$SCRIPT" ]] || { echo "FAIL: $SCRIPT is missing"; exit 1; }
for f in marketplace-show-missing.txt marketplace-show-found.json openvsx-404.json openvsx-200.json; do
    [[ -s "$FIXTURES/$f" ]] || { echo "FAIL: fixture $FIXTURES/$f is missing"; exit 1; }
done

WORK="$(mktemp -d)" || { echo "FAIL: mktemp failed"; exit 1; }
trap 'rm -rf "$WORK"' EXIT
BIN="$WORK/bin"
mkdir -p "$BIN"

# Real tools the script needs, linked in so PATH can stay pinned to $BIN plus
# the system directories.
for tool in jq unzip shasum; do
    ln -s "$(command -v "$tool")" "$BIN/$tool"
done

# ── Stubs ────────────────────────────────────────────────────────────────
# stub <name>: writes $BIN/<name> from stdin behind a common prologue, which
# logs the argv and defines unmodeled (log the call, exit 64) and state (read
# one of this case's world files).
cat >"$WORK/stub-prologue" <<'EOF'
#!/bin/sh
me="${0##*/}"
printf 'argv: %s %s\n' "$me" "$*" >>"$STUB_LOG"
unmodeled() { printf 'UNMODELED: %s %s\n' "$me" "$*" >>"$STUB_LOG"; exit 64; }
state() { cat "$STUB_STATE/$1" 2>/dev/null; }
EOF
stub() {
    cat "$WORK/stub-prologue" - >"$BIN/$1" && chmod +x "$BIN/$1"
}

stub vsce <<'EOF'
case "${1:-}" in
show)
    [ "$#" -eq 3 ] && [ "$2" = "$STUB_NS.$STUB_NAME" ] && [ "$3" = --json ] || unmodeled "$@"
    case "$(state mkt_listing)" in
        missing) cat "$STUB_FIXTURES/marketplace-show-missing.txt" ;;
        older) cat "$STUB_FIXTURES/marketplace-show-found.json" ;;
        current) jq --arg v "$STUB_VERSION" '.versions = ([{version: $v, flags: 1}] + .versions)' \
                     "$STUB_FIXTURES/marketplace-show-found.json" ;;
        fail) echo ' ERROR  getaddrinfo ENOTFOUND marketplace.visualstudio.com' >&2; exit 1 ;;
        empty) : ;;
        garbage) echo '<html>Service Unavailable</html>' ;;
        noversions) echo '{}' ;;
        *) unmodeled "$@" ;;
    esac ;;
publish)
    printf 'env: vsce %s\n' "$(env | grep -E '^(VSCE|AZURE)_' | sort | paste -s -d ' ' -)" >>"$STUB_LOG"
    [ "$#" -eq 4 ] && [ "$2" = --azure-credential ] && [ "$3" = --packagePath ] && [ -f "$4" ] || unmodeled "$@"
    if [ "$(state mkt_publish)" = fail ]; then echo ' ERROR  Access Denied' >&2; exit 1; fi
    if [ "$(state mkt_after_publish)" = update ]; then echo current >"$STUB_STATE/mkt_listing"; fi
    echo ' DONE  Published irrlicht.irrlicht-vscode' ;;
*) unmodeled "$@" ;;
esac
EOF

stub ovsx <<'EOF'
[ "${1:-}" = publish ] || unmodeled "$@"
printf 'env: ovsx %s\n' "$(env | grep -E '^OVSX_' | sort | paste -s -d ' ' -)" >>"$STUB_LOG"
[ "$#" -eq 2 ] && [ -f "$2" ] || unmodeled "$@"
if [ "$(state ovsx_publish)" = fail ]; then echo 'Error: Insufficient access rights' >&2; exit 1; fi
if [ "$(state ovsx_after_publish)" = update ]; then echo current >"$STUB_STATE/ovsx_listing"; fi
echo 'Published irrlicht.irrlicht-vscode'
EOF

stub curl <<'EOF'
all="$*"; out=""; url=""; wfmt=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        -o) out="$2"; shift 2 ;;
        -w) wfmt="$2"; shift 2 ;;
        --max-time) shift 2 ;;
        -sS) shift ;;
        https://*) url="$1"; shift ;;
        *) unmodeled "$all" ;;
    esac
done
[ "$url" = "https://open-vsx.org/api/$STUB_NS/$STUB_NAME/$STUB_VERSION" ] && [ -n "$out" ] \
    && [ "$wfmt" = '%{http_code}' ] || unmodeled "$all"
case "$(state ovsx_listing)" in
    missing) cp "$STUB_FIXTURES/openvsx-404.json" "$out"; printf 404 ;;
    current) jq --arg ns "$STUB_NS" --arg n "$STUB_NAME" --arg v "$STUB_VERSION" \
                 '.namespace = $ns | .name = $n | .version = $v' "$STUB_FIXTURES/openvsx-200.json" >"$out"
             printf 200 ;;
    otherversion) jq --arg ns "$STUB_NS" --arg n "$STUB_NAME" '.namespace = $ns | .name = $n' \
                      "$STUB_FIXTURES/openvsx-200.json" >"$out"
                  printf 200 ;;
    other404) printf '<html>404 Not Found</html>' >"$out"; printf 404 ;;
    other404json) printf '{"error":"Not Found","status":404}' >"$out"; printf 404 ;;
    5xx) printf '<html>502 Bad Gateway</html>' >"$out"; printf 502 ;;
    garbage) printf 'not json' >"$out"; printf 200 ;;
    curlfail) echo 'curl: (6) Could not resolve host: open-vsx.org' >&2; exit 6 ;;
    *) unmodeled "$all" ;;
esac
EOF

stub gh <<'EOF'
case "${1:-} ${2:-}" in
"release view")
    [ "$#" -eq 9 ] && [ "$4" = --repo ] && [ "$5" = ingo-eichhorst/Irrlicht ] && [ "$6" = --json ] \
        && [ "$7" = tagName ] && [ "$8" = -q ] && [ "$9" = .tagName ] || unmodeled "$@"
    if [ "$(state gh_release)" != present ] || [ "$3" != "v$STUB_VERSION" ]; then
        echo 'release not found' >&2; exit 1
    fi
    echo "$3" ;;
"release download")
    [ "$#" -eq 9 ] && [ "$3" = "v$STUB_VERSION" ] && [ "$4" = --repo ] && [ "$5" = ingo-eichhorst/Irrlicht ] \
        && [ "$6" = --pattern ] && [ "$7" = checksums.sha256 ] && [ "$8" = --dir ] && [ -d "$9" ] || unmodeled "$@"
    [ "$(state gh_release)" = present ] || { echo 'release not found' >&2; exit 1; }
    [ -f "$STUB_STATE/checksums.sha256" ] || { echo 'no assets match the file pattern' >&2; exit 1; }
    cp "$STUB_STATE/checksums.sha256" "$9/" ;;
*) unmodeled "$@" ;;
esac
EOF

stub security <<'EOF'
[ "$#" -eq 5 ] && [ "$1" = find-generic-password ] && [ "$2" = -w ] && [ "$3" = -s ] && [ "$5" = "$STUB_KEYCHAIN" ] \
    || unmodeled "$@"
if [ -f "$STUB_STATE/items/$4.denied" ]; then
    echo 'security: SecKeychainItemCopyContent: User interaction is not allowed.' >&2
    exit 36
fi
if [ ! -f "$STUB_STATE/items/$4" ]; then
    echo 'security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.' >&2
    exit 44
fi
cat "$STUB_STATE/items/$4"
EOF

stub release-keychain.sh <<'EOF'
[ "${2:-}" = "$STUB_KEYCHAIN" ] || unmodeled "$@"
case "${1:-}" in
    unlock)
        [ "$#" -eq 3 ] || unmodeled "$@"
        s="$(state keychain_unlock)"
        if [ "$s" = fail ]; then echo 'ERROR: the password file is readable by group or others' >&2; exit 1; fi
        echo "$s" ;;
    lock) [ "$#" -eq 2 ] || unmodeled "$@" ;;
    status)
        [ "$#" -eq 2 ] || unmodeled "$@"
        s="$(state keychain_status)"
        if [ "$s" = fail ]; then echo "ERROR: keychain $2 does not exist" >&2; exit 1; fi
        echo "$s" ;;
    *) unmodeled "$@" ;;
esac
EOF

# ── The .vsix and the release's checksums.sha256 ─────────────────────────
mkdir -p "$WORK/pkg/extension"
printf '{"publisher":"irrlicht","name":"irrlicht-vscode","version":"%s"}\n' "$V" >"$WORK/pkg/extension/package.json"
VSIX="$WORK/irrlicht-vscode-$V.vsix"
(cd "$WORK/pkg" && zip -q -X -r "$VSIX" extension) || { echo "FAIL: could not build the test .vsix"; exit 1; }
VSIX_SUM="$(shasum -a 256 "$VSIX" | awk '{print $1}')"
ZEROS="$(printf '%064d' 0)"
printf '%s  %s\n%s  %s\n' "$ZEROS" "Irrlicht-$V.dmg" "$VSIX_SUM" "irrlicht-vscode-$V.vsix" >"$WORK/checksums.sha256"

# ── Case plumbing ────────────────────────────────────────────────────────
CASE_N=0
C=""
T=""
ARG_VERSION=""
RC=""
OUT=""
ERR=""
LOG=""

world() { printf '%s\n' "$2" >"$C/state/$1"; }

# new_case <title>: a world in which both registries still need a first
# publish and everything they need is present.
new_case() {
    CASE_N=$((CASE_N + 1))
    T="$1"
    if [[ -n "$ONLY" && "$T" != "$ONLY" ]]; then
        SKIPPING=1
    else
        SKIPPING=0
        CASES_RUN=$((CASES_RUN + 1))
    fi
    C="$WORK/case-$CASE_N"
    mkdir -p "$C/state/items" "$C/home"
    : >"$C/log"
    : >"$C/password-file"
    ARG_VERSION="$V"
    world mkt_listing missing
    world mkt_publish ok
    world mkt_after_publish update
    world ovsx_listing missing
    world ovsx_publish ok
    world ovsx_after_publish update
    world gh_release present
    world keychain_unlock unlocked
    world keychain_status unlocked
    cp "$WORK/checksums.sha256" "$C/state/checksums.sha256"
    printf '%s' "$MKT_SECRET_VALUE" >"$C/state/items/$MKT_ITEM"
    printf '%s' "$OVSX_SECRET_VALUE" >"$C/state/items/$OVSX_ITEM"
}

# invoke [VAR=value ...] bash "$SCRIPT" <args>: runs the script in the pinned
# environment. Assignments after the defaults override them; an empty value
# stands for "unset". Returns 1 without running anything in a skipped case.
invoke() {
    [[ $SKIPPING -eq 1 ]] && return 1
    env -i PATH="$BIN:/usr/bin:/bin:/usr/sbin:/sbin" HOME="$C/home" TMPDIR="$C" \
        STUB_LOG="$C/log" STUB_STATE="$C/state" STUB_FIXTURES="$FIXTURES" STUB_VERSION="$V" \
        STUB_NS=irrlicht STUB_NAME=irrlicht-vscode STUB_KEYCHAIN="$C/release.keychain-db" \
        NOTARYTOOL_KEYCHAIN="$C/release.keychain-db" RELEASE_KEYCHAIN_PASSWORD_FILE="$C/password-file" \
        VSCE_AZURE_TENANT_ID=tenant-0001 VSCE_AZURE_CLIENT_ID=client-0002 \
        VSCE_AZURE_SECRET_ITEM="$MKT_ITEM" OVSX_PAT_ITEM="$OVSX_ITEM" \
        VSCODE_PUBLISH_TOOLS_DIR="$BIN" VSCODE_PUBLISH_KEYCHAIN_HELPER="$BIN/release-keychain.sh" \
        VSCE_PAT=stray-vsce-pat AZURE_AUTHORITY_HOST=https://login.invalid \
        OVSX_REGISTRY_URL=https://registry.invalid \
        "$@" >"$C/out" 2>"$C/err"
    RC=$?
    OUT="$(cat "$C/out")"
    ERR="$(cat "$C/err")"
    LOG="$(cat "$C/log")"
    assert_not_contains "$LOG" "UNMODELED" "$T: every stub call is one the stubs model"
}

# run_publish [VAR=value ...]: a publish run. Every one also checks that no
# secret is on any argv or in the script's own output.
run_publish() {
    invoke VSCODE_PUBLISH_DEADLINE_SECS=1 VSCODE_PUBLISH_POLL_SECS=1 "$@" \
        bash "$SCRIPT" "$ARG_VERSION" "$VSIX" || return 0
    local argv
    argv="$(grep '^argv:' "$C/log")"
    assert_not_contains "$argv" "$MKT_SECRET_VALUE" "$T: the Marketplace secret is on no command line"
    assert_not_contains "$argv" "$OVSX_SECRET_VALUE" "$T: the Open VSX token is on no command line"
    assert_not_contains "$OUT$ERR" "$MKT_SECRET_VALUE" "$T: the Marketplace secret is not printed"
    assert_not_contains "$OUT$ERR" "$OVSX_SECRET_VALUE" "$T: the Open VSX token is not printed"
}

already() { printf '%s: %s %s is already published' "$1" "$EXT_ID" "$V"; }
confirmed() { printf '%s: published %s %s; the listing confirmed it' "$1" "$EXT_ID" "$V"; }
line_of() { # <fixed string> <first|last>: line number in this case's log, or 0
    local n
    n="$(grep -n -F -- "$1" "$C/log" | cut -d: -f1 | if [[ "$2" == first ]]; then head -n 1; else tail -n 1; fi)"
    printf '%s' "${n:-0}"
}

# ── usage ────────────────────────────────────────────────────────────────
new_case "usage"
env -i PATH="/usr/bin:/bin" bash "$SCRIPT" >/dev/null 2>&1
assert_eq "$?" 2 "usage: no arguments exits 2"
env -i PATH="/usr/bin:/bin" bash "$SCRIPT" --check "$V" >/dev/null 2>&1
assert_eq "$?" 2 "usage: --check with one argument exits 2"

# ── a ────────────────────────────────────────────────────────────────────
new_case "a: both listings already report the version"
world mkt_listing current
world ovsx_listing current
run_publish
assert_eq "$RC" 0 "$T: exits 0"
assert_contains "$OUT" "$(already Marketplace)" "$T: Marketplace says already published"
assert_contains "$OUT" "$(already "Open VSX")" "$T: Open VSX says already published"
assert_contains "$LOG" "argv: vsce show $EXT_ID --json" "$T: the Marketplace listing was read"
assert_contains "$LOG" "argv: curl" "$T: the Open VSX listing was read"
assert_not_contains "$LOG" "argv: vsce publish" "$T: nothing is published to the Marketplace"
assert_not_contains "$LOG" "argv: ovsx publish" "$T: nothing is published to Open VSX"
assert_not_contains "$LOG" "argv: security" "$T: no keychain item is read"
assert_not_contains "$LOG" "argv: release-keychain.sh" "$T: the keychain is not unlocked"

# ── b ────────────────────────────────────────────────────────────────────
new_case "b: the Open VSX keychain item is missing"
rm -f "$C/state/items/$OVSX_ITEM"
run_publish
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Open VSX: no credential: keychain item '$OVSX_ITEM' (OVSX_PAT_ITEM) is not in $C/release.keychain-db" "$T: names the registry and the item"
assert_not_contains "$LOG" "argv: ovsx publish" "$T: nothing is published to Open VSX"
assert_not_contains "$OUT$ERR" "is already published" "$T: never prints the already-published line"
assert_contains "$OUT" "$(confirmed Marketplace)" "$T: the Marketplace still publishes"
assert_contains "$ERR" "FAILED: Open VSX." "$T: the summary names Open VSX alone"

new_case "b: the Marketplace is not fully configured"
run_publish VSCE_AZURE_CLIENT_ID=
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Marketplace: not configured: VSCE_AZURE_CLIENT_ID unset" "$T: names the missing variable"
assert_not_contains "$LOG" "argv: vsce publish" "$T: nothing is published to the Marketplace"
assert_not_contains "$LOG" "-s $MKT_ITEM" "$T: the Marketplace secret is not read"
assert_not_contains "$OUT$ERR" "is already published" "$T: never prints the already-published line"
assert_contains "$OUT" "$(confirmed "Open VSX")" "$T: Open VSX still publishes"

new_case "b: the keychain is locked and there is no password file"
world keychain_status locked
run_publish RELEASE_KEYCHAIN_PASSWORD_FILE=
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Marketplace: no credential: $C/release.keychain-db is not unlocked" "$T: Marketplace names the locked keychain"
assert_contains "$ERR" "Open VSX: no credential: $C/release.keychain-db is not unlocked" "$T: Open VSX names the locked keychain"
assert_contains "$LOG" "argv: release-keychain.sh status" "$T: the keychain status was checked"
assert_not_contains "$LOG" "argv: security" "$T: no item read is attempted on a locked keychain"
assert_not_contains "$LOG" " publish " "$T: nothing is published"

new_case "b: the Open VSX keychain item cannot be read"
: >"$C/state/items/$OVSX_ITEM.denied"
run_publish
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Open VSX: no credential: could not read keychain item '$OVSX_ITEM' (OVSX_PAT_ITEM) from $C/release.keychain-db (security exit 36: security: SecKeychainItemCopyContent: User interaction is not allowed.)" \
    "$T: says it could not read the item"
assert_not_contains "$ERR" "is not in" "$T: never says the item is missing"
assert_not_contains "$LOG" "argv: ovsx publish" "$T: nothing is published to Open VSX"
assert_contains "$OUT" "$(confirmed Marketplace)" "$T: the Marketplace still publishes"

new_case "b: the Marketplace keychain item is empty"
: >"$C/state/items/$MKT_ITEM"
run_publish
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Marketplace: no credential: keychain item '$MKT_ITEM' (VSCE_AZURE_SECRET_ITEM) in $C/release.keychain-db is empty" "$T: says the item is empty"
assert_not_contains "$LOG" "argv: vsce publish" "$T: nothing is published to the Marketplace"

new_case "b: the keychain status cannot be read"
world keychain_status fail
run_publish RELEASE_KEYCHAIN_PASSWORD_FILE=
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Marketplace: no credential: could not read the status of $C/release.keychain-db (status '': ERROR: keychain $C/release.keychain-db does not exist)" \
    "$T: names the helper's reason"
assert_not_contains "$ERR" "is not unlocked" "$T: never reads as a locked keychain"
assert_not_contains "$LOG" "argv: security" "$T: no item read is attempted"

# ── c ────────────────────────────────────────────────────────────────────
for reg in Marketplace "Open VSX"; do
    new_case "c: the $reg listing still lacks the version after publishing"
    if [[ "$reg" == Marketplace ]]; then world mkt_after_publish stale; else world ovsx_after_publish stale; fi
    run_publish
    assert_eq "$RC" 1 "$T: exits 1"
    msg="$reg: published, but the listing still does not report $V after "
    assert_contains "$ERR" "$msg" "$T: fails at the deadline"
    secs="$(printf '%s\n' "$ERR" | grep -F -- "$msg" | sed -n 's/.* after \([0-9][0-9]*\)s .*/\1/p' | head -n 1)"
    if [[ "$secs" =~ ^[0-9]+$ && "$secs" -ge 1 ]]; then
        pass "$T: names the elapsed seconds (${secs}s, deadline 1s)"
    else
        fail "$T: names the elapsed seconds" "expected a number >= 1 in: $ERR"
    fi
    assert_not_contains "$OUT" "$(confirmed "$reg")" "$T: never reads as confirmed"
done

# ── d ────────────────────────────────────────────────────────────────────
new_case "d: the Marketplace publish fails"
world mkt_publish fail
run_publish
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Marketplace: vsce publish exited 1" "$T: names the Marketplace"
assert_contains "$LOG" "argv: ovsx publish" "$T: Open VSX still publishes"
assert_contains "$OUT" "$(confirmed "Open VSX")" "$T: Open VSX is confirmed"
assert_contains "$ERR" "FAILED: Marketplace." "$T: the summary names the Marketplace alone"
assert_contains "$ERR" "Re-run: source ~/.config/irrlicht-release/release.env && tools/vscode-publish.sh $V $VSIX" "$T: the re-run hint sources release.env"

new_case "d: the Open VSX publish fails"
world ovsx_publish fail
run_publish
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Open VSX: ovsx publish exited 1" "$T: names Open VSX"
assert_contains "$OUT" "$(confirmed Marketplace)" "$T: the Marketplace is confirmed"
assert_contains "$ERR" "FAILED: Open VSX." "$T: the summary names Open VSX alone"

# ── e ────────────────────────────────────────────────────────────────────
# <world key> <value> <registry label> <expected detail> <publish argv>
while IFS='|' read -r key value reg detail publish; do
    new_case "e: $reg listing read fails ($key=$value)"
    world "$key" "$value"
    run_publish
    assert_eq "$RC" 1 "$T: exits 1"
    assert_contains "$ERR" "$reg: could not read the listing, so nothing was published there: $detail" "$T: says it could not read"
    assert_not_contains "$LOG" "$publish" "$T: nothing is published there"
    assert_not_contains "$OUT$ERR" "$(already "$reg")" "$T: never reads as already published"
done <<EOF
mkt_listing|fail|Marketplace|vsce show exited 1|argv: vsce publish
mkt_listing|empty|Marketplace|vsce show printed neither 'undefined' nor a listing|argv: vsce publish
mkt_listing|garbage|Marketplace|vsce show printed neither 'undefined' nor a listing|argv: vsce publish
ovsx_listing|5xx|Open VSX|GET $OVSX_URL returned HTTP 502|argv: ovsx publish
ovsx_listing|garbage|Open VSX|GET $OVSX_URL returned HTTP 200|argv: ovsx publish
ovsx_listing|curlfail|Open VSX|GET $OVSX_URL failed (curl exit 6|argv: ovsx publish
mkt_listing|noversions|Marketplace|vsce show printed neither 'undefined' nor a listing with versions: {}|argv: vsce publish
ovsx_listing|otherversion|Open VSX|GET $OVSX_URL returned HTTP 200|argv: ovsx publish
ovsx_listing|other404|Open VSX|GET $OVSX_URL returned HTTP 404: <html>404 Not Found</html>|argv: ovsx publish
ovsx_listing|other404json|Open VSX|GET $OVSX_URL returned HTTP 404: {"error":"Not Found","status":404}|argv: ovsx publish
EOF

new_case "e: an older Marketplace listing reads as not yet published"
world mkt_listing older
run_publish
assert_eq "$RC" 0 "$T: exits 0"
assert_contains "$OUT" "Marketplace: $EXT_ID $V is not published yet (the listing does not report $V)" "$T: reads the older listing as absent"
assert_contains "$OUT" "$(confirmed Marketplace)" "$T: publishes and confirms"

# ── f, g ─────────────────────────────────────────────────────────────────
new_case "f: a first publish on both registries"
run_publish
assert_eq "$RC" 0 "$T: exits 0"
assert_contains "$OUT" "Marketplace: $EXT_ID $V is not published yet (vsce show reports no such extension)" "$T: vsce's 'undefined' reads as not yet published"
assert_contains "$OUT" "Open VSX: $EXT_ID $V is not published yet (the listing does not report $V)" "$T: Open VSX's 404 reads as not yet published"
assert_contains "$LOG" "argv: vsce publish --azure-credential --packagePath $VSIX" "$T: vsce publishes the release .vsix with --azure-credential"
assert_contains "$LOG" "argv: ovsx publish $VSIX" "$T: ovsx publishes the release .vsix"
assert_contains "$OUT" "$(confirmed Marketplace)" "$T: the Marketplace is confirmed"
assert_contains "$OUT" "$(confirmed "Open VSX")" "$T: Open VSX is confirmed"
assert_contains "$OUT" "done: $EXT_ID $V is on the Marketplace and on Open VSX" "$T: reports done"

# The stubs log every VSCE_/AZURE_ (vsce) and OVSX_ (ovsx) variable they see.
new_case "g: the publishing children get only their credentials"
run_publish
assert_eq "$RC" 0 "$T: exits 0"
assert_eq "$(grep '^env: vsce' "$C/log")" \
    "env: vsce AZURE_CLIENT_ID=client-0002 AZURE_CLIENT_SECRET=$MKT_SECRET_VALUE AZURE_TENANT_ID=tenant-0001" \
    "$T: vsce gets the Entra credential and no other VSCE_ or AZURE_ variable"
assert_eq "$(grep '^env: ovsx' "$C/log")" "env: ovsx OVSX_PAT=$OVSX_SECRET_VALUE" \
    "$T: ovsx gets the token and no other OVSX_ variable"
assert_not_contains "$LOG" "VSCE_PAT=stray-vsce-pat" "$T: a stray VSCE_PAT never reaches vsce publish"
assert_not_contains "$LOG" "AZURE_AUTHORITY_HOST=" "$T: a stray AZURE_AUTHORITY_HOST never reaches vsce publish"
assert_not_contains "$LOG" "OVSX_REGISTRY_URL=" "$T: a stray OVSX_REGISTRY_URL never reaches ovsx publish"

# ── h ────────────────────────────────────────────────────────────────────
# <title>|<setup>|<expected refusal>
while IFS='|' read -r title setup want; do
    new_case "h: $title"
    case "$setup" in
        no-release) world gh_release missing ;;
        mismatch) printf '%s  %s\n' "$ZEROS" "irrlicht-vscode-$V.vsix" >"$C/state/checksums.sha256" ;;
        no-entry) printf '%s  %s\n' "$ZEROS" "Irrlicht-$V.dmg" >"$C/state/checksums.sha256" ;;
        no-checksums) rm -f "$C/state/checksums.sha256" ;;
        other-version) ARG_VERSION=0.6.12 ;;
        *) fail "$T: the table names no known setup" "'$setup'" ;;
    esac
    run_publish
    assert_eq "$RC" 1 "$T: exits 1"
    assert_contains "$ERR" "$want" "$T: says why"
    assert_contains "$ERR" "Nothing was published." "$T: says nothing was published"
    assert_not_contains "$LOG" "argv: vsce" "$T: vsce is never run"
    assert_not_contains "$LOG" "argv: ovsx" "$T: ovsx is never run"
    assert_not_contains "$LOG" "argv: curl" "$T: no listing is read"
done <<EOF
the GitHub release is missing|no-release|GitHub release v$V was not found
the .vsix differs from the release's|mismatch|is not the irrlicht-vscode-$V.vsix attached to release v$V
checksums.sha256 has no entry for the .vsix|no-entry|has no single sha256 entry for irrlicht-vscode-$V.vsix
the release has no checksums.sha256|no-checksums|could not download checksums.sha256
the .vsix is for another version|other-version|carries version '$V', not 0.6.12
EOF

# ── i ────────────────────────────────────────────────────────────────────
new_case "i: this run unlocked the keychain"
run_publish
assert_eq "$RC" 0 "$T: exits 0"
lock_line="$(line_of "argv: release-keychain.sh lock $C/release.keychain-db" first)"
read_line="$(line_of "argv: security find-generic-password" last)"
publish_line="$(line_of "argv: vsce publish" first)"
if [[ "$lock_line" -gt 0 && "$read_line" -gt 0 && "$publish_line" -gt 0 \
      && "$lock_line" -gt "$read_line" && "$lock_line" -lt "$publish_line" ]]; then
    pass "$T: locks it again after the item read and before the first publish"
else
    fail "$T: locks it again after the item read and before the first publish" \
        "lock at line $lock_line, last item read at $read_line, first publish at $publish_line"
fi
assert_contains "$OUT" "release keychain: locked again" "$T: says it locked it again"

new_case "i: the keychain was already unlocked"
world keychain_unlock already-unlocked
run_publish
assert_eq "$RC" 0 "$T: exits 0"
assert_contains "$LOG" "argv: release-keychain.sh unlock" "$T: asked to unlock"
assert_contains "$LOG" "argv: security find-generic-password" "$T: read the items"
assert_not_contains "$LOG" "argv: release-keychain.sh lock" "$T: leaves a keychain it did not unlock alone"

new_case "i: the keychain cannot be unlocked"
world keychain_unlock fail
run_publish
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Marketplace: no credential: could not unlock $C/release.keychain-db" "$T: names the keychain"
assert_not_contains "$LOG" "argv: security" "$T: no item read is attempted"
assert_not_contains "$LOG" " publish " "$T: nothing is published"

# ── check ────────────────────────────────────────────────────────────────
# run_check: a --check run. Every one also checks that no credential is read
# and nothing is published.
run_check() {
    invoke bash "$SCRIPT" --check "$V" "$VSIX" || return 0
    assert_not_contains "$LOG" " publish " "$T: nothing is published"
    assert_not_contains "$LOG" "argv: security" "$T: no keychain item is read"
    assert_not_contains "$LOG" "argv: release-keychain.sh" "$T: the keychain is not touched"
}

new_case "check: both listings report the version"
world mkt_listing current
world ovsx_listing current
run_check
assert_eq "$RC" 0 "$T: exits 0"
assert_contains "$OUT" "check: $EXT_ID $V is on the Marketplace and on Open VSX" "$T: reports both listed"

new_case "check: neither listing reports the version"
run_check
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Marketplace: the listing does not report $V" "$T: the Marketplace is named"
assert_contains "$ERR" "Open VSX: the listing does not report $V" "$T: Open VSX is named"
assert_contains "$ERR" "CHECK FAILED: Marketplace; Open VSX. To publish: source ~/.config/irrlicht-release/release.env && tools/vscode-publish.sh $V $VSIX" \
    "$T: says how to publish"

new_case "check: a listing cannot be read"
world mkt_listing current
world ovsx_listing 5xx
run_check
assert_eq "$RC" 1 "$T: exits 1"
assert_contains "$ERR" "Open VSX: could not read the listing" "$T: says it could not read"
assert_not_contains "$ERR" "Open VSX: the listing does not report" "$T: never reads as absent"

if [[ -n "$ONLY" && $CASES_RUN -eq 0 ]]; then
    printf "%s: no case named '%s'\n" "$NAME" "$ONLY"
    exit 1
fi
if [[ "$fails" -ne 0 ]]; then
    printf '%s: %d FAILED\n' "$NAME" "$fails"
    exit 1
fi
printf '%s: ALL PASS (%d of %d cases)\n' "$NAME" "$CASES_RUN" "$CASE_N"
