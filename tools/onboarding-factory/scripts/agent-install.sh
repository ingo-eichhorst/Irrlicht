#!/usr/bin/env bash
# agent-install.sh — install one version of an agent CLI into its own prefix and
# print the prefix's bin dir (#2230). Put that dir FIRST on PATH; nothing global
# is touched. lib/agent-install.sh carries the recipes, layout and exit codes.
#
#   agent-install.sh <agent> <version> [--root DIR]      install (or reuse); print the bin dir
#   agent-install.sh --env <agent> <version> [--root DIR] print the KEY=VALUE lines a run exports
#                                                        (UV_TOOL_DIR, self-update switches); installs nothing
#
# Exit: 0 ok · 1 usage · 2 install failed / version mismatch / prefix holds another version
#       3 no install recipe (installed-only agent: report NOT RUN by name)
set -uo pipefail
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=lib/agent-install.sh
source "$SCRIPT_DIR/lib/agent-install.sh"

usage() { sed -n '2,11p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 1; }

mode=install
[[ "${1:-}" == "--env" ]] && { mode="env"; shift; }
[[ $# -ge 2 ]] || usage
agent="$1" version="$2"; shift 2
root=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --root) [[ $# -ge 2 ]] || usage; root="$2"; shift 2 ;;
    *) usage ;;
  esac
done
[[ -n "$root" ]] || root="$(agent_prefix_root)"

if [[ "$mode" == env ]]; then
  agent_runtime_env "$agent" "$version" "$root"; exit $?
fi
agent_install "$agent" "$version" "$root"
