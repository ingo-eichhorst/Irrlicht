#!/usr/bin/env bash
# precheck.sh — fail-fast correctness bundle for the onboarding factory's
# record path (of record run → run-cell.sh).
#
# Every check prints a specific failing-check name on stderr and exits
# nonzero so the skill can surface the exact reason. These checks are for
# correctness (port-clash, fixture-tree cleanliness, CLI compat) — they
# assume the agent CLI itself is already authenticated/subscribed by the
# user; auth failures surface through the CLI's own stderr.
#
# Usage:
#   precheck.sh <adapter>
#
#   adapter: claudecode | codex | pi (the adapter whose CLI version is checked
#            against min_versions in replaydata/scenarios/_meta.json). A second
#            positional is accepted-but-ignored for back-compat (#511 retired
#            the old <scenarios-json> arg).

set -euo pipefail

if [[ $# -lt 1 ]]; then
  echo "usage: precheck.sh <adapter>" >&2
  exit 2
fi

ADAPTER="$1"
# $2 (a scenarios-json path) is accepted but ignored for back-compat: since
# #511 the pinned min CLI versions live in replaydata/scenarios/_meta.json.

fail() {
  echo "precheck: $*" >&2
  exit 1
}

# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib/cli-version.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib/cli-version.sh"

# 1. Adapter is supported by a driver.
case "$ADAPTER" in
  claudecode|codex|pi|aider|opencode|opencode-v2|kiro-cli|kiro-ide|gemini-cli|antigravity|mistral-vibe|mistral-vibe-v3|copilot|hermes|muse|deepseek-harness) ;;
  *)
    fail "unknown adapter: $ADAPTER"
    ;;
esac

# 2. Daemon expectation flips with $ATTACH:
#    - Default (isolated mode): the isolated daemon we launch binds port
#      7837, and so does the user's production irrlichd — racing them
#      would route hooks to the wrong process. Refuse if one is running.
#    - $ATTACH=1: caller wants run-cell to use the running daemon
#      instead of spawning its own. The dashboard stays connected for the
#      whole recording. Require that one IS running.
if [[ "${ATTACH:-0}" == "1" ]]; then
  if ! pgrep -x irrlichd >/dev/null 2>&1; then
    fail "ATTACH=1 but no irrlichd is running; start one with --record"
  fi
elif [[ -n "${IRRLICHT_ONBOARD_HOME:-}" ]]; then
  # Coexist mode: the recording daemon gets its OWN IRRLICHT_HOME (socket
  # + state) and an alternate bind port, so a running production irrlichd
  # is fine — they don't share a socket or port. We only require that OUR
  # target port is free.
  #
  # Hooks reaching $ONBOARD_BIND rather than production is NOT one
  # adapter-neutral guarantee — it is two different mechanisms, correct for
  # opposite reasons (#1754). URL delivery (claudecode, codex, copilot) bakes
  # the address INTO the installed entry at install time, so it always
  # reaches this daemon (#1178). Beacon delivery — every adapter importing
  # core/pkg/hookbeacon; as of this writing antigravity, gemini-cli, hermes,
  # kiro-cli, opencode, pi and mistral-vibe, but the LIST here is not the
  # source of truth and will drift — `righome.BeaconAdapters` (derived from
  # the import graph) and TestEveryBeaconAdapterDriverPassesTheDaemonAddress
  # (tools/onboarding-factory/internal/righome) are — writes NO address into
  # the entry at all; `irrlichd hook-post` resolves the daemon from its OWN
  # process environment at FIRE time, and that process is a child of the
  # agent CLI run-cell.sh launches under tmux. That only
  # reaches $ONBOARD_BIND because run-cell.sh explicitly exports
  # IRRLICHT_BIND_ADDR and forwards it into the tmux pane
  # (TestEveryBeaconAdapterDriverPassesTheDaemonAddress in
  # tools/onboarding-factory/internal/righome enforces it) — a caller that
  # drives the CLI some other way inherits none of that for free, and a
  # hook-free "healthy" recording is what #1735 measured when it didn't.
  ONBOARD_BIND="${IRRLICHT_ONBOARD_BIND_ADDR:-127.0.0.1:7838}"
  ONBOARD_PORT="${ONBOARD_BIND##*:}"
  if [[ ! "$ONBOARD_PORT" =~ ^[0-9]+$ ]]; then
    fail "IRRLICHT_ONBOARD_BIND_ADDR must be host:port with a numeric port (got '$ONBOARD_BIND')"
  fi
  if [[ "$ONBOARD_PORT" == "7837" ]]; then
    fail "coexist mode (IRRLICHT_ONBOARD_HOME set) needs a non-7837 IRRLICHT_ONBOARD_BIND_ADDR so it doesn't clash with production"
  fi
  if lsof -nP -iTCP:"$ONBOARD_PORT" -sTCP:LISTEN >/dev/null 2>&1; then
    fail "coexist port $ONBOARD_PORT is already in use; pick another IRRLICHT_ONBOARD_BIND_ADDR"
  fi
else
  if pgrep -x irrlichd >/dev/null 2>&1; then
    fail "another irrlichd is running (pgrep -x irrlichd); stop it first, rerun with --attach, or set IRRLICHT_ONBOARD_HOME + IRRLICHT_ONBOARD_BIND_ADDR to record on an isolated port"
  fi
fi

# 3. Clean working tree under replaydata/agents/. A dirty tree means the
#    maintainer already has staged fixture changes; we refuse to layer
#    another round on top.
REPO_ROOT="$(git rev-parse --show-toplevel 2>/dev/null || true)"
if [[ -z "$REPO_ROOT" ]]; then
  fail "not in a git repository"
fi
if [[ -n "$(cd "$REPO_ROOT" && git status --porcelain replaydata/agents/ 2>/dev/null)" ]]; then
  fail "replaydata/agents/ has uncommitted changes; commit or stash first"
fi

# 4. Adapter CLI present + version check against meta.min_versions in scenarios.json.
if ! command -v jq >/dev/null 2>&1; then
  fail "jq is required (brew install jq)"
fi
CATALOG_JSON="$REPO_ROOT/replaydata/agents/scenarios.json"
if [[ ! -f "$CATALOG_JSON" ]]; then
  fail "scenarios.json not found at $CATALOG_JSON"
fi
MIN_VERSION="$(jq -r --arg a "$ADAPTER" '.meta.min_versions[$a] // empty' "$CATALOG_JSON")"

# Version-string layout per adapter: <bin>:<awk-field-of-version-token>.
# claude --version → "X.Y.Z (...)"; codex --version → "codex-cli X.Y.Z";
# pi --version → "X.Y.Z"; aider --version → "aider X.Y.Z";
# kiro-cli --version → "kiro-cli X.Y.Z"; gemini --version → "X.Y.Z";
# agy --version → "X.Y.Z"; vibe --version → "vibe X.Y.Z" (verified against
# vibe 2.19.0 on this machine — the version is the 2nd field; 3.1.5 prints
# "vibe 3.1.5", run 2026-11-30, so the mistral-vibe-v3 column reads the same);
# copilot --version → "GitHub Copilot CLI 1.0.77." (verified against 1.0.77 —
# the version is the 4th field, and it carries a trailing period plus a
# second "Run 'copilot update'..." line, so the caller takes the head line).
# muse --version → "Muse Code 1.2.1 (1.2.1-R2847.1)" (verified against 1.2.1 —
# the version is the 3rd field).
# kiro (Kiro IDE's shell launcher) --version → "1.5.49" on its first line, then
# the commit and the arch (verified against 1.5.49 under a throwaway HOME).
# opencode-v2 → "@store": NO binary is run; the version is the newest
# session_v2.version in the 2.x service's store (lib/cli-version.sh says why
# running one here is a hazard, not just a wrong answer).
case "$ADAPTER" in
  claudecode)  CLI_BIN="claude";   VER_FIELD=1 ;;
  codex)       CLI_BIN="codex";    VER_FIELD=2 ;;
  pi)          CLI_BIN="pi";       VER_FIELD=1 ;;
  aider)       CLI_BIN="aider";    VER_FIELD=2 ;;
  opencode)    CLI_BIN="opencode"; VER_FIELD=1 ;;
  opencode-v2) CLI_BIN="@store"; VER_FIELD=0 ;;
  kiro-cli)    CLI_BIN="kiro-cli"; VER_FIELD=2 ;;
  kiro-ide)    CLI_BIN="kiro";     VER_FIELD=1 ;;
  gemini-cli)  CLI_BIN="gemini";   VER_FIELD=1 ;;
  antigravity) CLI_BIN="agy";      VER_FIELD=1 ;;
  mistral-vibe) CLI_BIN="vibe";    VER_FIELD=2 ;;
  mistral-vibe-v3) CLI_BIN="vibe"; VER_FIELD=2 ;;
  copilot)     CLI_BIN="copilot";  VER_FIELD=4 ;;
  hermes)      CLI_BIN="hermes";  VER_FIELD=3 ;;
  muse)        CLI_BIN="muse";    VER_FIELD=3 ;;
  deepseek-harness) CLI_BIN="dsh"; VER_FIELD=1 ;;
  *) fail "unknown adapter: $ADAPTER" ;;
esac

if [[ "${EXECUTION_PROFILE:-cli-local}" == "desktop-local" ]]; then
  # The Desktop helper validates the bundled Claude Code version before any
  # session action. Do not make a Desktop recording depend on, or invoke, the
  # separate command-line installation.
  CLI_BIN="Claude.app"
  # Deliberately EMPTY, not a placeholder string. Nothing here measures the
  # bundled Claude Code version — the Desktop helper does, and its answer lands
  # in $STAGING/desktop.versions.json. A sentinel written into precheck.json's
  # cli_version would be picked up by promote-recording.sh's version chain
  # whenever desktop.versions.json is missing, and stamped into the committed
  # manifest as a verified agent_cli_version. Empty falls through that chain to
  # "unknown", which is what "could not look" must read as.
  CLI_VER=""
  # And no version arm: precheck.json pairs cli_bin with ver_field, and
  # lib/run-bundle.sh re-reads the version at exit from that pair (#2223).
  VER_FIELD=""
else
  # lib/cli-version.sh resolves the arm, shared with promote-recording.sh: it
  # merges stderr (`pi --version` writes there), strips a trailing period
  # (`copilot --version` prints "GitHub Copilot CLI 1.0.77." — a full stop that
  # would otherwise ride into the sort -V comparison below) and a leading "v"
  # (hermes prints "Hermes Agent v0.19.0 ..."; without the strip the floor check
  # passes ANY version, because `sort -V` orders a bare "0.19.0" ahead of a
  # "v"-prefixed string whatever the numbers say). An "@store" arm runs nothing.
  CLI_VER="$(resolve_cli_version "$ADAPTER" "$CLI_BIN" "$VER_FIELD")" ||
    fail "could not read the $ADAPTER version (see above)"

  if [[ -n "$MIN_VERSION" ]]; then
    LOWEST="$(printf '%s\n%s\n' "$MIN_VERSION" "$CLI_VER" | sort -V | head -n1)"
    [[ "$LOWEST" == "$MIN_VERSION" ]] || fail "$ADAPTER $CLI_VER is below pinned minimum $MIN_VERSION"
  fi
fi

# 5. Build irrlichd + replay from the current worktree so recordings
#    reflect code under review, and so run-cell.sh can invoke replay
#    directly without paying a `go run` recompile per cell. The
#    -ldflags injection mirrors tools/build-dev.sh so the resulting
#    binary's --version output (and the daemon_version captured into
#    manifest.json by promote-recording.sh) carries the git sha +
#    .dirty flag instead of the bare "dev" string.
BIN_DIR="$REPO_ROOT/.build/refresh/bin"
mkdir -p "$BIN_DIR"
VERSION_STR="$("$REPO_ROOT/tools/version.sh" 2>/dev/null || echo dev)"
bins=(irrlichd replay)
if [[ "${EXECUTION_PROFILE:-cli-local}" == "desktop-local" ]]; then
  bins+=(desktop-driver)
fi
for bin in "${bins[@]}"; do
  # irrlichd lives in core; replay moved into the factory module (#523). go.work
  # resolves both from the repo root.
  case "$bin" in
    irrlichd) src="./core/cmd/irrlichd" ;;
    replay)   src="./tools/onboarding-factory/cmd/replay" ;;
    desktop-driver) src="./tools/onboarding-factory/cmd/desktop-driver" ;;
    *) fail "unknown build target: $bin" ;;
  esac
  if ! (cd "$REPO_ROOT" && go build -ldflags "-X main.Version=$VERSION_STR" -o "$BIN_DIR/$bin" "$src") >/dev/null 2>&1; then
    fail "failed to build $bin from $src"
  fi
done

echo "precheck: OK (adapter=$ADAPTER, $ADAPTER=${CLI_VER:-n/a}, bin=$BIN_DIR)"

# Machine-readable copy for callers (#1333 / B3). The version above was already
# parsed correctly for all ten adapters, but it lived only in that human-readable
# line — which run-cell.sh does not capture — so promote-recording.sh re-derived
# it from a shorter table and stamped every copilot / gemini-cli / antigravity /
# mistral-vibe manifest `agent_cli_version: "unknown"`. That is the field a
# release sweep keys on, and the copilot run alone spanned two CLI builds
# (1.0.77 -> 1.0.78 mid-sweep), which is exactly when it matters.
if [[ -n "${PRECHECK_JSON_OUT:-}" ]]; then
  jq -nc \
    --arg adapter "$ADAPTER" \
    --arg cli_bin "$CLI_BIN" \
    --arg cli_version "${CLI_VER:-}" \
    --arg ver_field "${VER_FIELD:-}" \
    --arg min_version "${MIN_VERSION:-}" \
    --arg daemon_version "$VERSION_STR" \
    '{adapter: $adapter, cli_bin: $cli_bin, cli_version: $cli_version, ver_field: $ver_field,
      min_version: $min_version, daemon_version: $daemon_version}' \
    > "$PRECHECK_JSON_OUT" 2>/dev/null || true
fi
