#!/usr/bin/env bash
# vscode-publish.sh — publish a release's VS Code extension to the VS Code
# Marketplace and to Open VSX, then read each listing back (#2174).
#
# Usage:
#   tools/vscode-publish.sh <version> <path/to/irrlicht-vscode-<version>.vsix>
#
# /ir:release Step 8.6 runs it after Step 8 has created GitHub release
# v<version>. It publishes only the .vsix that release carries:
#   1. The .vsix's own extension/package.json must carry <version>. Its
#      publisher and name give the extension ID (irrlicht.irrlicht-vscode).
#   2. GitHub release v<version> must exist, and the sha256 of the .vsix must
#      equal its entry in that release's checksums.sha256.
# If either check fails, nothing is read and nothing is published.
#
# Each registry is then handled on its own; one failing never stops the other.
#   - Read its listing for exactly <version>. There are three outcomes:
#       published  -> prints "<id> <version> is already published" and is done
#       absent     -> publish (below)
#       unreadable -> fails with a line naming what could not be read, and
#                     publishes nothing. It never reads as "already published".
#     Marketplace: `vsce show <id> --json`. vsce 4.1.1 prints `undefined` and
#     exits 0 for an extension that does not exist, so only that exact output
#     means absent; exit 0 with anything other than JSON carrying a .versions
#     array is a read failure.
#     Open VSX: GET https://open-vsx.org/api/<ns>/<name>/<version>. A 200
#     whose body names that version means published. A 404 whose .error reads
#     "Extension not found: <ns>.<name>" means absent. Anything else is a
#     read failure. tools/lib/testdata/vscode-publish/ holds the probed shapes.
#   - Publish, with credentials read from the release keychain:
#     Marketplace: `vsce publish --azure-credential --packagePath <vsix>`,
#       as an Entra service principal. The child gets AZURE_TENANT_ID,
#       AZURE_CLIENT_ID and AZURE_CLIENT_SECRET, which @azure/identity's
#       EnvironmentCredential reads, and VSCE_PAT is unset for it: vsce
#       takes a PAT before --azure-credential (vsce 4.1.1 out/publish.js:278).
#     Open VSX: `ovsx publish <vsix>`, with OVSX_PAT in the child's
#       environment. OVSX_REGISTRY_URL is unset for it, so the token cannot go
#       to a registry other than the one read back.
#     Secrets go only into the publishing child's environment, never onto a
#     command line and never to stdout or stderr. Stdin is /dev/null, so a
#     missing token makes the tool fail instead of prompting.
#   - Read the listing back until it reports <version>, polling up to a
#     deadline. On timeout it fails and names the elapsed seconds.
#
# Exit: 0 when every registry reports <version>, either already or after the
# publish. 1 when a registry failed (each one is named) or a check refused.
# 2 on a usage error.
#
# Environment (release.env names the values; ~/.config/irrlicht-release/):
#   VSCE_AZURE_TENANT_ID, VSCE_AZURE_CLIENT_ID
#                       Entra tenant and app (client) ID of the service
#                       principal that is a member of the Marketplace publisher.
#   VSCE_AZURE_SECRET_ITEM
#                       Release-keychain item (service name) that holds that
#                       app's client secret.
#   OVSX_PAT_ITEM       Release-keychain item (service name) that holds the
#                       Open VSX access token.
#   NOTARYTOOL_KEYCHAIN The release keychain. The items above are read from it.
#   RELEASE_KEYCHAIN_PASSWORD_FILE
#                       When set, tools/release-keychain.sh unlocks the keychain
#                       for the read and locks it again straight afterwards, if
#                       this run was the one that unlocked it. When unset, the
#                       keychain must already be unlocked.
#   VSCODE_PUBLISH_TOOLS_DIR
#                       Directory holding vsce and ovsx. Default: the staged copy
#                       tools/build-release.sh installs from the lockfile,
#                       .build/vscode-staging/node_modules/.bin. Nothing falls
#                       back to PATH or npx.
#   VSCODE_PUBLISH_DEADLINE_SECS (default 180), VSCODE_PUBLISH_POLL_SECS
#                       (default 15). The read-back deadline and poll interval,
#                       per registry. Both deadlines together stay inside one
#                       600s foreground command; a listing that lags longer is
#                       picked up by a re-run, which reads it as already
#                       published.
#   VSCODE_PUBLISH_KEYCHAIN_HELPER
#                       Default tools/release-keychain.sh. Tests replace it.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
NAME="vscode-publish"
REPO="ingo-eichhorst/Irrlicht"
OPENVSX_API="https://open-vsx.org/api"
REGISTRIES="marketplace openvsx"

case "${1:-}" in
    -h|--help)
        awk 'NR>1 && /^#/ {print; next} NR>1 {exit}' "$0"
        exit 0 ;;
esac

usage() {
    echo "usage: $0 <version> <path/to/irrlicht-vscode-<version>.vsix>" >&2
    exit 2
}
[[ $# -eq 2 ]] || usage
VERSION="$1"
VSIX="$2"
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || {
    echo "$NAME: version '$VERSION' is not MAJOR.MINOR.PATCH" >&2
    usage
}

TOOLS_DIR="${VSCODE_PUBLISH_TOOLS_DIR:-$ROOT_DIR/.build/vscode-staging/node_modules/.bin}"
KEYCHAIN_HELPER="${VSCODE_PUBLISH_KEYCHAIN_HELPER:-$SCRIPT_DIR/release-keychain.sh}"
DEADLINE_SECS="${VSCODE_PUBLISH_DEADLINE_SECS:-180}"
POLL_SECS="${VSCODE_PUBLISH_POLL_SECS:-15}"
[[ "$DEADLINE_SECS" =~ ^[0-9]+$ && "$POLL_SECS" =~ ^[1-9][0-9]*$ ]] || {
    echo "$NAME: VSCODE_PUBLISH_DEADLINE_SECS and VSCODE_PUBLISH_POLL_SECS must be whole seconds (poll >= 1)" >&2
    exit 2
}

WORK="$(mktemp -d)" || { echo "$NAME: mktemp failed" >&2; exit 1; }
KEYCHAIN_RELOCK=""
cleanup() {
    if [[ -n "$KEYCHAIN_RELOCK" ]]; then
        "$KEYCHAIN_HELPER" lock "$KEYCHAIN_RELOCK" >/dev/null 2>&1 \
            || echo "$NAME: WARNING: could not lock $KEYCHAIN_RELOCK again; run: security lock-keychain \"$KEYCHAIN_RELOCK\"" >&2
    fi
    rm -rf "$WORK"
}
trap cleanup EXIT

say() { printf '%s: %s\n' "$NAME" "$*"; }
refuse() {
    printf '%s: ERROR: %s. Nothing was published.\n' "$NAME" "$*" >&2
    exit 1
}

label() {
    case "$1" in
        marketplace) echo "Marketplace" ;;
        openvsx) echo "Open VSX" ;;
    esac
}

# Per-registry state, kept in plain variables (bash 3.2 has no associative
# arrays): <reg>_STATE is pending | ok | failed.
# shellcheck disable=SC2034  # read and written through set_state/get_state
marketplace_STATE=pending
# shellcheck disable=SC2034  # read and written through set_state/get_state
openvsx_STATE=pending
FAILED=""
set_state() { eval "${1}_STATE=\$2"; }
get_state() { eval "printf '%s' \"\$${1}_STATE\""; }
fail_registry() {
    local reg="$1"
    shift
    printf '%s: ERROR: %s: %s\n' "$NAME" "$(label "$reg")" "$*" >&2
    set_state "$reg" failed
    FAILED="$FAILED $(label "$reg");"
}

# ── 1. Tools ─────────────────────────────────────────────────────────────
for tool in jq unzip shasum gh curl; do
    command -v "$tool" >/dev/null 2>&1 || refuse "'$tool' is not on PATH"
done

# ── 2. The .vsix is the one for <version> ────────────────────────────────
[[ -f "$VSIX" && -s "$VSIX" ]] || refuse "$VSIX does not exist or is empty"
MANIFEST="$(unzip -p "$VSIX" extension/package.json 2>/dev/null)" \
    || refuse "could not read extension/package.json from $VSIX"
IFS=$'\t' read -r PUBLISHER EXT_NAME VSIX_VERSION < <(
    printf '%s' "$MANIFEST" | jq -r '[.publisher // "", .name // "", .version // ""] | @tsv' 2>/dev/null
)
[[ "${PUBLISHER:-}" =~ ^[a-z0-9][a-z0-9-]*$ && "${EXT_NAME:-}" =~ ^[a-z0-9][a-z0-9-]*$ ]] \
    || refuse "$VSIX's package.json has no usable publisher/name (got '${PUBLISHER:-}' / '${EXT_NAME:-}')"
[[ "${VSIX_VERSION:-}" == "$VERSION" ]] \
    || refuse "$VSIX carries version '${VSIX_VERSION:-}', not $VERSION"
EXT_ID="$PUBLISHER.$EXT_NAME"
ASSET="$EXT_NAME-$VERSION.vsix"

# ── 3. It is the .vsix GitHub release v<version> carries ─────────────────
release_tag="$(gh release view "v$VERSION" --repo "$REPO" --json tagName -q .tagName 2>"$WORK/gh.err")"
rc=$?
[[ $rc -eq 0 && "$release_tag" == "v$VERSION" ]] \
    || refuse "GitHub release v$VERSION was not found (gh exit $rc: $(head -n 1 "$WORK/gh.err")); Step 8 must create it first"
mkdir -p "$WORK/release"
gh release download "v$VERSION" --repo "$REPO" --pattern checksums.sha256 --dir "$WORK/release" >/dev/null 2>"$WORK/gh.err" \
    || refuse "could not download checksums.sha256 from release v$VERSION ($(head -n 1 "$WORK/gh.err"))"
[[ -s "$WORK/release/checksums.sha256" ]] || refuse "release v$VERSION's checksums.sha256 is missing or empty"
expected="$(awk -v f="$ASSET" '$2==f {print $1}' "$WORK/release/checksums.sha256")"
[[ "$expected" =~ ^[0-9a-f]{64}$ ]] \
    || refuse "release v$VERSION's checksums.sha256 has no single sha256 entry for $ASSET"
actual="$(shasum -a 256 "$VSIX" 2>/dev/null | awk '{print $1}')"
[[ "$actual" =~ ^[0-9a-f]{64}$ ]] || refuse "could not compute the sha256 of $VSIX"
[[ "$actual" == "$expected" ]] \
    || refuse "$VSIX (sha256 $actual) is not the $ASSET attached to release v$VERSION (sha256 $expected)"
say "$VSIX is the $ASSET of release v$VERSION ($EXT_ID)"

# ── Listing reads: set LISTING to published | absent | unreadable and
#    LISTING_DETAIL to what was seen ──────────────────────────────────────
LISTING=""
LISTING_DETAIL=""

read_marketplace() {
    local out rc verdict
    if [[ ! -x "$TOOLS_DIR/vsce" ]]; then
        LISTING=unreadable
        LISTING_DETAIL="vsce is not in $TOOLS_DIR (VSCODE_PUBLISH_TOOLS_DIR)"
        return
    fi
    out="$("$TOOLS_DIR/vsce" show "$EXT_ID" --json </dev/null 2>"$WORK/vsce-show.err")"
    rc=$?
    if [[ $rc -ne 0 ]]; then
        LISTING=unreadable
        LISTING_DETAIL="vsce show exited $rc: $(head -n 1 "$WORK/vsce-show.err")"
        return
    fi
    if [[ "$out" == "undefined" ]]; then
        LISTING=absent
        LISTING_DETAIL="vsce show reports no such extension"
        return
    fi
    verdict="$(printf '%s' "$out" | jq -r --arg v "$VERSION" '
        if (type == "object") and ((.versions | type) == "array") then
            (if any(.versions[]; .version == $v) then "published" else "absent" end)
        else "unreadable" end' 2>/dev/null)"
    case "$verdict" in
        published) LISTING=published; LISTING_DETAIL="the listing reports $VERSION" ;;
        absent) LISTING=absent; LISTING_DETAIL="the listing does not report $VERSION" ;;
        *) LISTING=unreadable; LISTING_DETAIL="vsce show printed neither 'undefined' nor a listing with versions: $(printf '%s' "$out" | head -c 120)" ;;
    esac
}

read_openvsx() {
    local url="$OPENVSX_API/$PUBLISHER/$EXT_NAME/$VERSION" code rc verdict
    code="$(curl -sS --max-time 30 -o "$WORK/openvsx.body" -w '%{http_code}' "$url" 2>"$WORK/curl.err")"
    rc=$?
    if [[ $rc -ne 0 ]]; then
        LISTING=unreadable
        LISTING_DETAIL="GET $url failed (curl exit $rc: $(head -n 1 "$WORK/curl.err"))"
        return
    fi
    case "$code" in
        200)
            verdict="$(jq -r --arg ns "$PUBLISHER" --arg n "$EXT_NAME" --arg v "$VERSION" '
                if (type == "object") and .namespace == $ns and .name == $n and .version == $v
                then "published" else "unreadable" end' "$WORK/openvsx.body" 2>/dev/null)" ;;
        404)
            verdict="$(jq -r --arg want "Extension not found: $EXT_ID" '
                if (type == "object") and ((.error | type) == "string") and (.error | startswith($want))
                then "absent" else "unreadable" end' "$WORK/openvsx.body" 2>/dev/null)" ;;
        *) verdict="" ;;
    esac
    case "$verdict" in
        published) LISTING=published; LISTING_DETAIL="the listing reports $VERSION" ;;
        absent) LISTING=absent; LISTING_DETAIL="the listing does not report $VERSION" ;;
        *) LISTING=unreadable; LISTING_DETAIL="GET $url returned HTTP $code: $(head -c 120 "$WORK/openvsx.body" 2>/dev/null)" ;;
    esac
}

read_listing() { "read_$1"; }

# ── 4. Read every listing before anything is published ───────────────────
for reg in $REGISTRIES; do
    read_listing "$reg"
    case "$LISTING" in
        published)
            say "$(label "$reg"): $EXT_ID $VERSION is already published"
            set_state "$reg" ok ;;
        absent)
            say "$(label "$reg"): $EXT_ID $VERSION is not published yet ($LISTING_DETAIL)" ;;
        *)
            fail_registry "$reg" "could not read the listing, so nothing was published there: $LISTING_DETAIL" ;;
    esac
done

# ── 5. Credentials, only for the registries that still need a publish ────
MKT_SECRET=""
OVSX_SECRET=""

read_item() { # <item> -> secret on stdout (captured by the caller, never printed)
    security find-generic-password -w -s "$1" "$NOTARYTOOL_KEYCHAIN" 2>/dev/null
}

load_credentials() {
    local need="" reg state
    for reg in $REGISTRIES; do
        [[ "$(get_state "$reg")" == pending ]] && need="$need $reg"
    done
    [[ -n "$need" ]] || return 0

    # Configuration first: a registry whose names are missing never touches
    # the keychain.
    if [[ "$need" == *marketplace* ]]; then
        local missing="" v
        for v in VSCE_AZURE_TENANT_ID VSCE_AZURE_CLIENT_ID VSCE_AZURE_SECRET_ITEM; do
            [[ -n "${!v:-}" ]] || missing="$missing $v"
        done
        [[ -z "$missing" ]] || fail_registry marketplace "not configured:$missing unset (release.env)"
    fi
    if [[ "$need" == *openvsx* && -z "${OVSX_PAT_ITEM:-}" ]]; then
        fail_registry openvsx "not configured: OVSX_PAT_ITEM unset (release.env)"
    fi
    need=""
    for reg in $REGISTRIES; do
        [[ "$(get_state "$reg")" == pending ]] && need="$need $reg"
    done
    [[ -n "$need" ]] || return 0

    local why=""
    if [[ -z "${NOTARYTOOL_KEYCHAIN:-}" ]]; then
        why="NOTARYTOOL_KEYCHAIN (the release keychain) is unset (release.env)"
    elif ! command -v security >/dev/null 2>&1; then
        why="'security' is not on PATH"
    elif [[ -n "${RELEASE_KEYCHAIN_PASSWORD_FILE:-}" ]]; then
        state="$("$KEYCHAIN_HELPER" unlock "$NOTARYTOOL_KEYCHAIN" "$RELEASE_KEYCHAIN_PASSWORD_FILE" 2>"$WORK/keychain.err")"
        case "$state" in
            unlocked)
                KEYCHAIN_RELOCK="$NOTARYTOOL_KEYCHAIN"
                say "release keychain: unlocked ($NOTARYTOOL_KEYCHAIN)" ;;
            already-unlocked)
                say "release keychain: already unlocked ($NOTARYTOOL_KEYCHAIN)" ;;
            *)
                why="could not unlock $NOTARYTOOL_KEYCHAIN: $(head -n 1 "$WORK/keychain.err")" ;;
        esac
    else
        state="$("$KEYCHAIN_HELPER" status "$NOTARYTOOL_KEYCHAIN" 2>"$WORK/keychain.err")"
        [[ "$state" == unlocked ]] \
            || why="$NOTARYTOOL_KEYCHAIN is not unlocked (status '${state}') and RELEASE_KEYCHAIN_PASSWORD_FILE is unset"
    fi
    if [[ -n "$why" ]]; then
        for reg in $need; do fail_registry "$reg" "no credential: $why"; done
        return 0
    fi

    if [[ "$need" == *marketplace* ]]; then
        MKT_SECRET="$(read_item "$VSCE_AZURE_SECRET_ITEM")"
        [[ -n "$MKT_SECRET" ]] \
            || fail_registry marketplace "no credential: keychain item '$VSCE_AZURE_SECRET_ITEM' (VSCE_AZURE_SECRET_ITEM) is missing or empty in $NOTARYTOOL_KEYCHAIN"
    fi
    if [[ "$need" == *openvsx* ]]; then
        OVSX_SECRET="$(read_item "$OVSX_PAT_ITEM")"
        [[ -n "$OVSX_SECRET" ]] \
            || fail_registry openvsx "no credential: keychain item '$OVSX_PAT_ITEM' (OVSX_PAT_ITEM) is missing or empty in $NOTARYTOOL_KEYCHAIN"
    fi

    # Lock again straight after the read, when this run was the one that
    # unlocked it; the EXIT trap covers a run that dies before this line.
    if [[ -n "$KEYCHAIN_RELOCK" ]]; then
        if "$KEYCHAIN_HELPER" lock "$KEYCHAIN_RELOCK" >/dev/null 2>"$WORK/keychain.err"; then
            say "release keychain: locked again"
            KEYCHAIN_RELOCK=""
        else
            echo "$NAME: WARNING: could not lock $KEYCHAIN_RELOCK again ($(head -n 1 "$WORK/keychain.err")); retrying on exit" >&2
        fi
    fi
}
load_credentials

# ── 6. Publish, then read back until the listing reports <version> ───────
publish_marketplace() {
    (
        unset VSCE_PAT
        export AZURE_TENANT_ID="$VSCE_AZURE_TENANT_ID"
        export AZURE_CLIENT_ID="$VSCE_AZURE_CLIENT_ID"
        export AZURE_CLIENT_SECRET="$MKT_SECRET"
        exec "$TOOLS_DIR/vsce" publish --azure-credential --packagePath "$VSIX"
    ) </dev/null
}

publish_openvsx() {
    (
        unset OVSX_REGISTRY_URL
        export OVSX_PAT="$OVSX_SECRET"
        exec "$TOOLS_DIR/ovsx" publish "$VSIX"
    ) </dev/null
}

tool_for() {
    case "$1" in
        marketplace) echo vsce ;;
        openvsx) echo ovsx ;;
    esac
}

await_listing() { # <reg>: poll until the listing reports <version> or the deadline passes
    local reg="$1" start=$SECONDS left nap
    while :; do
        read_listing "$reg"
        if [[ "$LISTING" == published ]]; then
            say "$(label "$reg"): published $EXT_ID $VERSION; the listing confirmed it after $((SECONDS - start))s"
            set_state "$reg" ok
            return 0
        fi
        left=$((start + DEADLINE_SECS - SECONDS))
        if [[ $left -le 0 ]]; then
            fail_registry "$reg" "published, but the listing still does not report $VERSION after $((SECONDS - start))s (last read: $LISTING_DETAIL)"
            return 1
        fi
        nap=$POLL_SECS
        [[ $nap -le $left ]] || nap=$left
        sleep "$nap"
    done
}

for reg in $REGISTRIES; do
    [[ "$(get_state "$reg")" == pending ]] || continue
    tool="$(tool_for "$reg")"
    if [[ ! -x "$TOOLS_DIR/$tool" ]]; then
        fail_registry "$reg" "$tool is not in $TOOLS_DIR (VSCODE_PUBLISH_TOOLS_DIR); tools/build-release.sh stages it, or run 'npm ci --ignore-scripts' in platforms/vscode and point VSCODE_PUBLISH_TOOLS_DIR at its node_modules/.bin"
        continue
    fi
    say "$(label "$reg"): publishing $EXT_ID $VERSION with $tool"
    "publish_$reg"
    rc=$?
    if [[ $rc -ne 0 ]]; then
        fail_registry "$reg" "$tool publish exited $rc"
        continue
    fi
    await_listing "$reg"
done
MKT_SECRET=""
OVSX_SECRET=""

if [[ -n "$FAILED" ]]; then
    printf '%s: FAILED:%s. Re-run: tools/vscode-publish.sh %s %s\n' "$NAME" "${FAILED%;}" "$VERSION" "$VSIX" >&2
    exit 1
fi
say "done: $EXT_ID $VERSION is on the Marketplace and on Open VSX"
exit 0
