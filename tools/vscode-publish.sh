#!/usr/bin/env bash
# vscode-publish.sh — publish a release's VS Code extension to the VS Code
# Marketplace and to Open VSX, then read each listing back (#2174).
#
# Usage:
#   tools/vscode-publish.sh [--check] <version> <path/to/irrlicht-vscode-<version>.vsix>
#
#   --check  Read-only: run checks 1 and 2 below and read both listings, then
#            report. Reads no credential and publishes nothing. Exits 0 only
#            when both listings report <version>. /ir:release Step 9 uses it.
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
#       as an Entra service principal. Every exported VSCE_* and AZURE_*
#       variable is removed from the child, which then gets only
#       AZURE_TENANT_ID, AZURE_CLIENT_ID and AZURE_CLIENT_SECRET, the three
#       @azure/identity's EnvironmentCredential reads. vsce takes a VSCE_PAT
#       before --azure-credential (vsce 4.1.1 out/publish.js:278), and
#       AZURE_AUTHORITY_HOST would send the secret to another authority.
#     Open VSX: `ovsx publish <vsix>`. Every exported OVSX_* variable is
#       removed from the child, which then gets only OVSX_PAT, so the token
#       cannot go to another registry (OVSX_REGISTRY_URL, ovsx 1.4.0
#       lib/util.js:35).
#     Secrets go only into the publishing child's environment, never onto a
#     command line and never to stdout or stderr. Stdin is /dev/null so that
#     neither tool can read from a terminal; a publish without a credential
#     is prevented by load_credentials, which never lets a registry with an
#     empty secret reach its publish.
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
    *) ;; # --check or the version, read below
esac

usage() {
    echo "usage: $0 [--check] <version> <path/to/irrlicht-vscode-<version>.vsix>" >&2
    exit 2
}
CHECK_ONLY=""
if [[ "${1:-}" == --check ]]; then
    CHECK_ONLY=1
    shift
fi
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

# no_registry <name>: a name outside REGISTRIES, which nothing here passes.
no_registry() {
    echo "$NAME: no registry '$1'" >&2
    return 1
}

label() {
    case "$1" in
        marketplace) echo "Marketplace" ;;
        openvsx) echo "Open VSX" ;;
        *) no_registry "$1" ;;
    esac
}

# The registries still to be handled. A registry leaves the list once its
# listing reports <version> (done) or once it fails (named in FAILED).
PENDING="$REGISTRIES"
FAILED=""
done_with() { # <reg>: drop it from PENDING
    PENDING=" $PENDING "
    PENDING="${PENDING/ $1 / }"
    PENDING="${PENDING# }"
    PENDING="${PENDING% }"
}
fail_registry() {
    local reg="$1"
    shift
    printf '%s: ERROR: %s: %s\n' "$NAME" "$(label "$reg")" "$*" >&2
    done_with "$reg"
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
            done_with "$reg" ;;
        absent)
            say "$(label "$reg"): $EXT_ID $VERSION is not published yet ($LISTING_DETAIL)" ;;
        *)
            fail_registry "$reg" "could not read the listing, so nothing was published there: $LISTING_DETAIL" ;;
    esac
done

RERUN="source ~/.config/irrlicht-release/release.env && tools/vscode-publish.sh $VERSION $VSIX"

# --check stops here: a listing that does not report <version> is a failure,
# and nothing below (credentials, publish) runs.
if [[ -n "$CHECK_ONLY" ]]; then
    for reg in $PENDING; do
        fail_registry "$reg" "the listing does not report $VERSION"
    done
    if [[ -n "$FAILED" ]]; then
        printf '%s: CHECK FAILED:%s. To publish: %s\n' "$NAME" "${FAILED%;}" "$RERUN" >&2
        exit 1
    fi
    say "check: $EXT_ID $VERSION is on the Marketplace and on Open VSX"
    exit 0
fi

# ── 5. Credentials, only for the registries that still need a publish ────
MKT_SECRET=""
OVSX_SECRET=""

SECRET=""
# load_secret <registry> <name of the variable holding the item name>: sets
# SECRET, or fails the registry. Only security's exit 44 means the item is
# not there (`could not be found in the keychain`, measured on a throwaway
# keychain); any other failure says the item could not be read. The secret is
# on stdout and goes straight into SECRET; stderr carries no secret.
load_secret() {
    local reg="$1" var="$2" item rc
    item="${!2}"
    SECRET="$(security find-generic-password -w -s "$item" "$NOTARYTOOL_KEYCHAIN" 2>"$WORK/security.err")"
    rc=$?
    if [[ $rc -eq 44 ]]; then
        fail_registry "$reg" "no credential: keychain item '$item' ($var) is not in $NOTARYTOOL_KEYCHAIN"
    elif [[ $rc -ne 0 ]]; then
        fail_registry "$reg" "no credential: could not read keychain item '$item' ($var) from $NOTARYTOOL_KEYCHAIN (security exit $rc: $(head -n 1 "$WORK/security.err"))"
    elif [[ -z "$SECRET" ]]; then
        fail_registry "$reg" "no credential: keychain item '$item' ($var) in $NOTARYTOOL_KEYCHAIN is empty"
    fi
}

config_vars() { # <reg>: the release.env names it needs
    case "$1" in
        marketplace) echo "VSCE_AZURE_TENANT_ID VSCE_AZURE_CLIENT_ID VSCE_AZURE_SECRET_ITEM" ;;
        openvsx) echo "OVSX_PAT_ITEM" ;;
        *) no_registry "$1" ;;
    esac
}

load_credentials() {
    local need reg state missing v
    # Configuration first: a registry whose names are missing never touches
    # the keychain.
    for reg in $PENDING; do
        missing=""
        for v in $(config_vars "$reg"); do
            [[ -n "${!v:-}" ]] || missing="$missing $v"
        done
        [[ -z "$missing" ]] || fail_registry "$reg" "not configured:$missing unset (release.env)"
    done
    need="$PENDING"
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
        case "$state" in
            unlocked) ;;
            locked) why="$NOTARYTOOL_KEYCHAIN is not unlocked (status 'locked') and RELEASE_KEYCHAIN_PASSWORD_FILE is unset" ;;
            *) why="could not read the status of $NOTARYTOOL_KEYCHAIN (status '${state}': $(head -n 1 "$WORK/keychain.err"))" ;;
        esac
    fi
    if [[ -n "$why" ]]; then
        for reg in $need; do fail_registry "$reg" "no credential: $why"; done
        return 0
    fi

    if [[ "$need" == *marketplace* ]]; then
        load_secret marketplace VSCE_AZURE_SECRET_ITEM
        MKT_SECRET="$SECRET"
    fi
    if [[ "$need" == *openvsx* ]]; then
        load_secret openvsx OVSX_PAT_ITEM
        OVSX_SECRET="$SECRET"
    fi
    SECRET=""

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
unexport_prefixed() { # <prefix>...: unset every exported variable whose name starts with one
    local name prefix
    for name in $(compgen -e); do
        for prefix in "$@"; do
            case "$name" in "$prefix"*) unset "$name" ;; *) ;; esac  # another variable stays
        done
    done
}

# Each publish runs in a subshell, so the unset and the exports reach only
# the tool it execs.
publish_marketplace() {
    (
        tenant="$VSCE_AZURE_TENANT_ID"
        client="$VSCE_AZURE_CLIENT_ID"
        unexport_prefixed VSCE_ AZURE_
        export AZURE_TENANT_ID="$tenant"
        export AZURE_CLIENT_ID="$client"
        export AZURE_CLIENT_SECRET="$MKT_SECRET"
        exec "$TOOLS_DIR/vsce" publish --azure-credential --packagePath "$VSIX"
    ) </dev/null
}

publish_openvsx() {
    (
        unexport_prefixed OVSX_
        export OVSX_PAT="$OVSX_SECRET"
        exec "$TOOLS_DIR/ovsx" publish "$VSIX"
    ) </dev/null
}

tool_for() {
    case "$1" in
        marketplace) echo vsce ;;
        openvsx) echo ovsx ;;
        *) no_registry "$1" ;;
    esac
}

await_listing() { # <reg>: poll until the listing reports <version> or the deadline passes
    local reg="$1" start=$SECONDS left nap
    while :; do
        read_listing "$reg"
        if [[ "$LISTING" == published ]]; then
            say "$(label "$reg"): published $EXT_ID $VERSION; the listing confirmed it after $((SECONDS - start))s"
            done_with "$reg"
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

for reg in $PENDING; do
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

if [[ -n "$FAILED" ]]; then
    printf '%s: FAILED:%s. Re-run: %s\n' "$NAME" "${FAILED%;}" "$RERUN" >&2
    exit 1
fi
say "done: $EXT_ID $VERSION is on the Marketplace and on Open VSX"
exit 0
