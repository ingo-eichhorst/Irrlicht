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
# here. Every case also sets a stray VSCE_PAT and OVSX_REGISTRY_URL, which the
# script must keep away from its publishing children.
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
#   g  no secret on any argv, stdout or stderr; secrets reach the children
#   h  release missing, checksum mismatch, version mismatch: nothing published
#   i  the keychain is locked again right after the read when this run
#      unlocked it, and left alone when it was already unlocked
#
# The mutation fixtures for this suite are in vscode-publish-mutations_test.sh.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
NAME="vscode-publish_test"
SCRIPT="$REPO_ROOT/tools/vscode-publish.sh"
FIXTURES="$DIR/testdata/vscode-publish"
V=0.6.11
EXT_ID=irrlicht.irrlicht-vscode
MKT_ITEM=irrlicht-vsce-client-secret
OVSX_ITEM=irrlicht-ovsx-pat
MKT_SECRET_VALUE='mkt-client-secret-7f3a9c1d'
OVSX_SECRET_VALUE='ovsx-token-2b8e41aa'

fails=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() {
    printf 'FAIL: %s\n' "$1"
    [ $# -gt 1 ] && printf '      %s\n' "$2"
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
cat >"$BIN/vsce" <<'EOF'
#!/bin/sh
printf 'argv: vsce %s\n' "$*" >>"$STUB_LOG"
unmodeled() { printf 'UNMODELED: vsce %s\n' "$*" >>"$STUB_LOG"; exit 64; }
state() { cat "$STUB_STATE/$1" 2>/dev/null; }
case "${1:-}" in
show)
    [ "$#" -eq 3 ] && [ "$2" = "$STUB_EXT_ID" ] && [ "$3" = --json ] || unmodeled "$@"
    case "$(state mkt_listing)" in
        missing) cat "$STUB_FIXTURES/marketplace-show-missing.txt" ;;
        older) cat "$STUB_FIXTURES/marketplace-show-found.json" ;;
        current) jq --arg v "$STUB_VERSION" '.versions = ([{version: $v, flags: 1}] + .versions)' \
                     "$STUB_FIXTURES/marketplace-show-found.json" ;;
        fail) echo ' ERROR  getaddrinfo ENOTFOUND marketplace.visualstudio.com' >&2; exit 1 ;;
        empty) : ;;
        garbage) echo '<html>Service Unavailable</html>' ;;
        *) unmodeled "$@" ;;
    esac ;;
publish)
    printf 'env: vsce AZURE_TENANT_ID=%s AZURE_CLIENT_ID=%s AZURE_CLIENT_SECRET=%s VSCE_PAT=%s\n' \
        "${AZURE_TENANT_ID:-}" "${AZURE_CLIENT_ID:-}" "${AZURE_CLIENT_SECRET:-}" "${VSCE_PAT:-}" >>"$STUB_LOG"
    [ "$#" -eq 4 ] && [ "$2" = --azure-credential ] && [ "$3" = --packagePath ] && [ -f "$4" ] || unmodeled "$@"
    if [ "$(state mkt_publish)" = fail ]; then echo ' ERROR  Access Denied' >&2; exit 1; fi
    if [ "$(state mkt_after_publish)" = update ]; then echo current >"$STUB_STATE/mkt_listing"; fi
    echo ' DONE  Published irrlicht.irrlicht-vscode' ;;
*) unmodeled "$@" ;;
esac
EOF

cat >"$BIN/ovsx" <<'EOF'
#!/bin/sh
printf 'argv: ovsx %s\n' "$*" >>"$STUB_LOG"
unmodeled() { printf 'UNMODELED: ovsx %s\n' "$*" >>"$STUB_LOG"; exit 64; }
state() { cat "$STUB_STATE/$1" 2>/dev/null; }
[ "${1:-}" = publish ] || unmodeled "$@"
printf 'env: ovsx OVSX_PAT=%s OVSX_REGISTRY_URL=%s\n' "${OVSX_PAT:-}" "${OVSX_REGISTRY_URL:-}" >>"$STUB_LOG"
[ "$#" -eq 2 ] && [ -f "$2" ] || unmodeled "$@"
if [ "$(state ovsx_publish)" = fail ]; then echo 'Error: Insufficient access rights' >&2; exit 1; fi
if [ "$(state ovsx_after_publish)" = update ]; then echo current >"$STUB_STATE/ovsx_listing"; fi
echo 'Published irrlicht.irrlicht-vscode'
EOF

cat >"$BIN/curl" <<'EOF'
#!/bin/sh
printf 'argv: curl %s\n' "$*" >>"$STUB_LOG"
unmodeled() { printf 'UNMODELED: curl %s\n' "$*" >>"$STUB_LOG"; exit 64; }
state() { cat "$STUB_STATE/$1" 2>/dev/null; }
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
    5xx) printf '<html>502 Bad Gateway</html>' >"$out"; printf 502 ;;
    garbage) printf 'not json' >"$out"; printf 200 ;;
    curlfail) echo 'curl: (6) Could not resolve host: open-vsx.org' >&2; exit 6 ;;
    *) unmodeled "$all" ;;
esac
EOF

cat >"$BIN/gh" <<'EOF'
#!/bin/sh
printf 'argv: gh %s\n' "$*" >>"$STUB_LOG"
unmodeled() { printf 'UNMODELED: gh %s\n' "$*" >>"$STUB_LOG"; exit 64; }
state() { cat "$STUB_STATE/$1" 2>/dev/null; }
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

cat >"$BIN/security" <<'EOF'
#!/bin/sh
printf 'argv: security %s\n' "$*" >>"$STUB_LOG"
[ "$#" -eq 5 ] && [ "$1" = find-generic-password ] && [ "$2" = -w ] && [ "$3" = -s ] && [ "$5" = "$STUB_KEYCHAIN" ] \
    || { printf 'UNMODELED: security %s\n' "$*" >>"$STUB_LOG"; exit 64; }
if [ ! -f "$STUB_STATE/items/$4" ]; then
    echo 'security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.' >&2
    exit 44
fi
cat "$STUB_STATE/items/$4"
EOF

cat >"$BIN/release-keychain.sh" <<'EOF'
#!/bin/sh
printf 'argv: release-keychain.sh %s\n' "$*" >>"$STUB_LOG"
unmodeled() { printf 'UNMODELED: release-keychain.sh %s\n' "$*" >>"$STUB_LOG"; exit 64; }
state() { cat "$STUB_STATE/$1" 2>/dev/null; }
[ "${2:-}" = "$STUB_KEYCHAIN" ] || unmodeled "$@"
case "${1:-}" in
    unlock)
        [ "$#" -eq 3 ] || unmodeled "$@"
        s="$(state keychain_unlock)"
        if [ "$s" = fail ]; then echo 'ERROR: the password file is readable by group or others' >&2; exit 1; fi
        echo "$s" ;;
    lock) [ "$#" -eq 2 ] || unmodeled "$@" ;;
    status) [ "$#" -eq 2 ] || unmodeled "$@"; state keychain_status ;;
    *) unmodeled "$@" ;;
esac
EOF
chmod +x "$BIN"/vsce "$BIN"/ovsx "$BIN"/curl "$BIN"/gh "$BIN"/security "$BIN"/release-keychain.sh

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

# run_publish [VAR=value ...]: later assignments override the defaults; an
# empty value stands for "unset".
run_publish() {
    env -i PATH="$BIN:/usr/bin:/bin:/usr/sbin:/sbin" HOME="$C/home" TMPDIR="$C" \
        STUB_LOG="$C/log" STUB_STATE="$C/state" STUB_FIXTURES="$FIXTURES" STUB_VERSION="$V" \
        STUB_NS=irrlicht STUB_NAME=irrlicht-vscode STUB_EXT_ID="$EXT_ID" STUB_KEYCHAIN="$C/release.keychain-db" \
        NOTARYTOOL_KEYCHAIN="$C/release.keychain-db" RELEASE_KEYCHAIN_PASSWORD_FILE="$C/password-file" \
        VSCE_AZURE_TENANT_ID=tenant-0001 VSCE_AZURE_CLIENT_ID=client-0002 \
        VSCE_AZURE_SECRET_ITEM="$MKT_ITEM" OVSX_PAT_ITEM="$OVSX_ITEM" \
        VSCODE_PUBLISH_TOOLS_DIR="$BIN" VSCODE_PUBLISH_KEYCHAIN_HELPER="$BIN/release-keychain.sh" \
        VSCODE_PUBLISH_DEADLINE_SECS=2 VSCODE_PUBLISH_POLL_SECS=1 \
        VSCE_PAT=stray-vsce-pat OVSX_REGISTRY_URL=https://registry.invalid \
        "$@" \
        bash "$SCRIPT" "$ARG_VERSION" "$VSIX" >"$C/out" 2>"$C/err"
    RC=$?
    OUT="$(cat "$C/out")"
    ERR="$(cat "$C/err")"
    LOG="$(cat "$C/log")"
    # Every case: no stub saw a call it does not model, and no secret is on
    # any argv or in the script's own output.
    assert_not_contains "$LOG" "UNMODELED" "$T: every stub call is one the stubs model"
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
assert_contains "$ERR" "Open VSX: no credential: keychain item '$OVSX_ITEM'" "$T: names the registry and the item"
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

# ── c ────────────────────────────────────────────────────────────────────
for reg in Marketplace "Open VSX"; do
    new_case "c: the $reg listing still lacks the version after publishing"
    if [[ "$reg" == Marketplace ]]; then world mkt_after_publish stale; else world ovsx_after_publish stale; fi
    run_publish
    assert_eq "$RC" 1 "$T: exits 1"
    msg="$reg: published, but the listing still does not report $V after "
    assert_contains "$ERR" "$msg" "$T: fails at the deadline"
    secs="$(printf '%s\n' "$ERR" | grep -F -- "$msg" | sed -n 's/.* after \([0-9][0-9]*\)s .*/\1/p' | head -n 1)"
    if [[ "$secs" =~ ^[0-9]+$ && "$secs" -ge 2 ]]; then
        pass "$T: names the elapsed seconds (${secs}s, deadline 2s)"
    else
        fail "$T: names the elapsed seconds" "expected a number >= 2 in: $ERR"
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
done <<'EOF'
mkt_listing|fail|Marketplace|vsce show exited 1|argv: vsce publish
mkt_listing|empty|Marketplace|vsce show printed neither 'undefined' nor a listing|argv: vsce publish
mkt_listing|garbage|Marketplace|vsce show printed neither 'undefined' nor a listing|argv: vsce publish
ovsx_listing|5xx|Open VSX|GET https://open-vsx.org/api/irrlicht/irrlicht-vscode/0.6.11 returned HTTP 502|argv: ovsx publish
ovsx_listing|garbage|Open VSX|GET https://open-vsx.org/api/irrlicht/irrlicht-vscode/0.6.11 returned HTTP 200|argv: ovsx publish
ovsx_listing|curlfail|Open VSX|GET https://open-vsx.org/api/irrlicht/irrlicht-vscode/0.6.11 failed (curl exit 6|argv: ovsx publish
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
assert_contains "$LOG" "env: vsce AZURE_TENANT_ID=tenant-0001 AZURE_CLIENT_ID=client-0002 AZURE_CLIENT_SECRET=$MKT_SECRET_VALUE VSCE_PAT=" \
    "g: vsce gets the Entra credential in its environment"
assert_contains "$LOG" "env: ovsx OVSX_PAT=$OVSX_SECRET_VALUE OVSX_REGISTRY_URL=" "g: ovsx gets the token in its environment"
assert_not_contains "$LOG" "VSCE_PAT=stray-vsce-pat" "g: a stray VSCE_PAT never reaches vsce publish"
assert_not_contains "$LOG" "OVSX_REGISTRY_URL=https://registry.invalid" "g: a stray OVSX_REGISTRY_URL never reaches ovsx publish"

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
    esac
    run_publish
    assert_eq "$RC" 1 "$T: exits 1"
    assert_contains "$ERR" "$want" "$T: says why"
    assert_contains "$ERR" "Nothing was published." "$T: says nothing was published"
    assert_not_contains "$LOG" "argv: vsce" "$T: vsce is never run"
    assert_not_contains "$LOG" "argv: ovsx" "$T: ovsx is never run"
    assert_not_contains "$LOG" "argv: curl" "$T: no listing is read"
done <<'EOF'
the GitHub release is missing|no-release|GitHub release v0.6.11 was not found
the .vsix differs from the release's|mismatch|is not the irrlicht-vscode-0.6.11.vsix attached to release v0.6.11
checksums.sha256 has no entry for the .vsix|no-entry|has no single sha256 entry for irrlicht-vscode-0.6.11.vsix
the release has no checksums.sha256|no-checksums|could not download checksums.sha256
the .vsix is for another version|other-version|carries version '0.6.11', not 0.6.12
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

if [[ "$fails" -ne 0 ]]; then
    printf '%s: %d FAILED\n' "$NAME" "$fails"
    exit 1
fi
printf '%s: ALL PASS (%d cases)\n' "$NAME" "$CASE_N"
