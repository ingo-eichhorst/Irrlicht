#!/usr/bin/env bash
# agent-install.sh (lib) — install ONE named version of an agent CLI into its own
# prefix, without touching any global install (#2230, child of #2220).
#
#   source "$SCRIPT_DIR/lib/agent-install.sh"
#   bindir="$(agent_install <agent> <version> [<root>])" || <exit 2 or 3>
#   PATH="$bindir:$PATH"          # the only seam: drivers launch by bare name
#
# Prefix:  <root>/<agent>/<version>/   (root: $IRRLICHT_AGENT_PREFIX_ROOT, else
#          $HOME/.local/share/irrlicht-onboard/agents). A prefix is a removable
#          directory. No global install is touched; the package caches (~/.npm, uv's
#          cache) are shared and are written outside it.
# Exit:    0 installed or reused (the bin dir is the only stdout line)
#          1 usage / unknown agent
#          2 the install failed, or what it installed is not the requested
#            version, or a prefix for that version already holds another one
#          3 no install recipe for the agent (the caller reports NOT RUN by name)
#
# Installer kinds (one `case` arm per agent in agent_install_recipe):
#   npm  npm install --prefix <p> --no-audit --no-fund <pkg>@<version>  (never -g;
#        bins land in <p>/node_modules/.bin, so an npm prefix relocates with mv)
#   uv   UV_TOOL_DIR=<p>/uv UV_TOOL_BIN_DIR=<p>/bin uv tool install <pkg>==<version>
#        (a uv tool venv holds absolute paths, so it cannot be moved: it installs
#        in place and the `.complete` marker is written only after verification)
#   none vendor installers with no per-version channel.
#
# A prefix is complete exactly when it holds `.complete`. A directory without it
# is debris from an interrupted uv install and is removed before reinstalling.
#
# Self-update switches: agent_selfupdate_env prints KEY=VALUE lines to export for
# a run, or one `none known: ...` line. It never prints nothing.

# shellcheck source=cli-version.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/cli-version.sh"


# agent_install_recipe <agent> sets AI_KIND (npm|uv|none), AI_PKG, AI_BIN and
# AI_FIELD (the --version field, the same arm precheck.sh's table carries;
# agent-install_test.sh keeps them equal) for the agent. Returns 1 for an agent
# with no arm. Package ids were each confirmed with `npm view <id> version` /
# the PyPI JSON API on 2026-12-21 (hermes-agent: PyPI 0.19.0 while brew ships
# 0.20.5, so only versions PyPI holds can be installed for it).
agent_install_recipe() {
  AI_KIND="" AI_PKG="" AI_BIN="" AI_FIELD=""
  case "$1" in
    codex)            AI_KIND=npm; AI_PKG="@openai/codex";                   AI_BIN=codex;    AI_FIELD=2 ;;
    pi)               AI_KIND=npm; AI_PKG="@earendil-works/pi-coding-agent"; AI_BIN=pi;       AI_FIELD=1 ;;
    copilot)          AI_KIND=npm; AI_PKG="@github/copilot";                 AI_BIN=copilot;  AI_FIELD=4 ;;
    deepseek-harness) AI_KIND=npm; AI_PKG="@deepseek-ai/dsh";                AI_BIN=dsh;      AI_FIELD=1 ;;
    opencode)         AI_KIND=npm; AI_PKG="opencode-ai";                     AI_BIN=opencode; AI_FIELD=1 ;;
    # opencode-v2: the 2.x binary is never executed here. Run without the
    # sandbox environment it migrates the operator's real opencode.db in place
    # (cli-version.sh's header), so the installed version is read from the
    # package's own package.json instead ("@pkg"). precheck's arm is "@store".
    # NOTE: @opencode/cli's bins are opencode AND opencode2, so this prefix's bin
    # dir shadows a bare `opencode` too; put it on PATH only for the v2 cell.
    opencode-v2)      AI_KIND=npm; AI_PKG="@opencode/cli";                   AI_BIN=opencode2; AI_FIELD="@pkg" ;;
    claudecode)       AI_KIND=npm; AI_PKG="@anthropic-ai/claude-code";       AI_BIN=claude;   AI_FIELD=1 ;;
    gemini-cli)       AI_KIND=npm; AI_PKG="@google/gemini-cli";              AI_BIN=gemini;   AI_FIELD=1 ;;
    aider)            AI_KIND=uv;  AI_PKG="aider-chat";                      AI_BIN=aider;    AI_FIELD=2 ;;
    mistral-vibe|mistral-vibe-v3)
                      AI_KIND=uv;  AI_PKG="mistral-vibe";                    AI_BIN=vibe;     AI_FIELD=2 ;;
    hermes)           AI_KIND=uv;  AI_PKG="hermes-agent";                    AI_BIN=hermes;   AI_FIELD=3 ;;
    kiro-cli|kiro-ide|muse|antigravity|junie)
                      AI_KIND=none ;;
    *) return 1 ;;
  esac
  return 0
}

# agent_selfupdate_env <agent> prints the KEY=VALUE lines a run must export so
# the agent does not replace itself, or exactly one `none known: ...` line. Each
# source is what was read on 2026-12-21, on this host unless it says otherwise.
agent_selfupdate_env() {
  case "$1" in
    claudecode)  echo "DISABLE_AUTOUPDATER=1" ;;          # in the claude 2.1.353 binary (strings)
    opencode|opencode-v2)
                 echo "OPENCODE_DISABLE_AUTOUPDATE=1" ;;  # in opencode 1.19.6 and the 2.x binary (strings)
    pi)          echo "PI_SKIP_VERSION_CHECK=1" ;;        # in pi 1.10.0's dist/bundle/cli.js; `pi update` is explicit only
    mistral-vibe|mistral-vibe-v3)
                 echo "VIBE_ENABLE_UPDATE_CHECKS=0" ;;    # the rig's vibe drivers already set it
    # The five lines below state what was found, not what the rig applies: nothing
    # in the rig sets any of these keys (grep, 2026-12-21).
    codex)       echo "none known: no env var; boot-gates.sh declines the update menu, app-server.sh pins and stops the background server that updates itself, and session-versions.sh proves which version ran (replaydata/agents/codex)" ;;
    gemini-cli)  echo "none known: no env var found in the @google/gemini-cli tarball; it has a settings key enableAutoUpdate that the rig does not set (unverified)" ;;
    aider)       echo "none known: not established (unverified; aider --help printed no update option on this host)" ;;
    copilot)     echo "none known: no update env var found in the @github/copilot 1.0.129 tarball (unverified beyond that)" ;;
    deepseek-harness|hermes)
                 echo "none known: not established (package not inspected for a switch)" ;;
    kiro-cli|kiro-ide|muse|antigravity|junie)
                 echo "none known: installed-only agent, this lib never installs it" ;;
    *) return 1 ;;
  esac
}

agent_prefix_root() {
  printf '%s\n' "${IRRLICHT_AGENT_PREFIX_ROOT:-$HOME/.local/share/irrlicht-onboard/agents}"
}

# agent_bin_dir <kind> <prefix> prints where a prefix's executables live.
agent_bin_dir() {
  case "$1" in
    npm) printf '%s\n' "$2/node_modules/.bin" ;;
    uv)  printf '%s\n' "$2/bin" ;;
    *) ;; # none: an installed-only agent has no prefix
  esac
}

# agent_runtime_env <agent> <version> [<root>] prints the KEY=VALUE lines a run
# needs besides PATH: UV_TOOL_DIR for a uv prefix, then the self-update lines.
agent_runtime_env() {
  local root prefix
  agent_install_validate "$1" "$2" "${3:-$(agent_prefix_root)}" || return 1
  agent_install_recipe "$1" || { echo "agent-install: unknown agent [$1]" >&2; return 1; }
  root="${3:-$(agent_prefix_root)}"
  prefix="$root/$1/$2"
  [[ "$AI_KIND" == uv ]] && echo "UV_TOOL_DIR=$prefix/uv"
  agent_selfupdate_env "$1"
}

# agent_prefix_version <prefix> prints the version the prefix's binary reports
# (needs agent_install_recipe to have run). A missing binary is a failure, never
# a fall-through to a global one: the binary is named by absolute path.
agent_prefix_version() {
  local prefix="$1" bindir
  bindir="$(agent_bin_dir "$AI_KIND" "$prefix")"
  if [[ "$AI_FIELD" == "@pkg" ]]; then
    local pj="$prefix/node_modules/$AI_PKG/package.json"
    [[ -f "$pj" ]] || { echo "agent-install: no $pj" >&2; return 1; }
    sed -n 's/^[[:space:]]*"version":[[:space:]]*"\([^"]*\)".*/\1/p' "$pj" | head -n1
    return 0
  fi
  if [[ ! -x "$bindir/$AI_BIN" ]]; then
    echo "agent-install: $bindir/$AI_BIN is missing or not executable" >&2
    return 1
  fi
  resolve_cli_version "$AI_PKG" "$bindir/$AI_BIN" "$AI_FIELD"
}

# agent_install_run <prefix> <version> runs the installer for AI_KIND into
# <prefix>. Output is kept for the failure message, never printed on success.
agent_install_run() {
  local prefix="$1" version="$2" out rc
  case "$AI_KIND" in
    npm)
      out="$(npm install --prefix "$prefix" --no-audit --no-fund "$AI_PKG@$version" 2>&1)"; rc=$? ;;
    uv)
      out="$(UV_TOOL_DIR="$prefix/uv" UV_TOOL_BIN_DIR="$prefix/bin" uv tool install "$AI_PKG==$version" 2>&1)"; rc=$? ;;
    *) out="agent-install: no installer for the kind [$AI_KIND]"; rc=1 ;;
  esac
  if [[ $rc -ne 0 ]]; then
    printf '%s\n' "$out" | tail -n 8 >&2
  fi
  return $rc
}

# agent_install_validate <agent> <version> <root> refuses anything that could
# build a path outside the root or reach the installer as an option.
agent_install_validate() {
  if [[ ! "$1" =~ ^[a-z0-9][a-z0-9-]*$ ]]; then
    echo "agent-install: [$1] is not an agent name" >&2; return 1
  fi
  if [[ ! "$2" =~ $CLI_VERSION_RE ]]; then
    echo "agent-install: [$2] is not a version" >&2; return 1
  fi
  if [[ "$3" != /* ]]; then
    echo "agent-install: the prefix root must be absolute, got [$3]" >&2; return 1
  fi
}

# agent_install <agent> <version> [<root>] — see the header. Single writer per
# agent and version: two concurrent installs of the same pair race (not locked).
agent_install() {
  local agent="$1" version="$2" root="${3:-$(agent_prefix_root)}"
  local prefix tmp got bindir
  agent_install_validate "$agent" "$version" "$root" || return 1
  if ! agent_install_recipe "$agent"; then
    echo "agent-install: unknown agent [$agent]" >&2; return 1
  fi
  if [[ "$AI_KIND" == none ]]; then
    echo "no install recipe for $agent (installed-only)" >&2; return 3
  fi
  prefix="$root/$agent/$version"
  bindir="$(agent_bin_dir "$AI_KIND" "$prefix")"

  if [[ -e "$prefix" ]]; then
    if [[ -f "$prefix/.complete" ]]; then
      got="$(agent_prefix_version "$prefix")" || got=""
      if [[ "$got" == "$version" ]]; then
        printf '%s\n' "$bindir"; return 0
      fi
      echo "agent-install: $prefix holds $agent [${got:-unreadable}], not $version; refusing to overwrite it (remove the directory to reinstall)" >&2
      return 2
    fi
    rm -rf "$prefix"   # debris of an interrupted install: never marked complete
  fi

  mkdir -p "$root/$agent" || { echo "agent-install: cannot create $root/$agent" >&2; return 2; }
  rm -rf "$prefix".tmp.*   # left by an interrupted earlier install
  tmp="$prefix.tmp.$$"
  # npm installs into the temporary dir and moves; uv cannot be moved (see the
  # header), so it installs in place and is removed on any failure.
  local work="$tmp"
  [[ "$AI_KIND" == uv ]] && work="$prefix"
  mkdir -p "$work" || { echo "agent-install: cannot create $work" >&2; return 2; }
  if ! agent_install_run "$work" "$version"; then
    rm -rf "$tmp" "$prefix"
    echo "agent-install: installing $agent $version failed ($AI_KIND $AI_PKG)" >&2
    return 2
  fi
  # Move first, verify where the prefix is served: a package whose install
  # wrote an absolute path (a postinstall-downloaded binary) works under the
  # temp dir and breaks at the final one.
  if [[ "$work" != "$prefix" ]] && ! mv "$work" "$prefix"; then
    rm -rf "$tmp"
    echo "agent-install: could not move $work to $prefix" >&2
    return 2
  fi
  got="$(agent_prefix_version "$prefix")" || got=""
  if [[ "$got" != "$version" ]]; then
    rm -rf "$tmp" "$prefix"
    echo "agent-install: requested $agent $version but its binary reports [${got:-nothing}]" >&2
    return 2
  fi
  if ! : > "$prefix/.complete"; then
    rm -rf "$prefix"
    echo "agent-install: cannot write $prefix/.complete" >&2
    return 2
  fi
  printf '%s\n' "$bindir"
}
