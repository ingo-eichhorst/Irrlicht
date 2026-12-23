#!/usr/bin/env bash
# session-versions.sh <transcript> — the codex versions that wrote the sessions
# of a rollout (or of several concatenated ones), one per line, each once.
#
# nightly.sh runs it to prove a run's version (#2233): the `codex` on PATH can be
# 0.179.0 while the background server that writes the rollout is 0.180.0
# (app-server.sh). A session_meta without a cli_version prints `unknown`; a
# transcript with no session_meta prints nothing and exits 1.
set -uo pipefail
[[ $# -eq 1 && -f "$1" ]] || { echo "usage: session-versions.sh <transcript>" >&2; exit 2; }
out="$(jq -r 'select(.type == "session_meta") | .payload.cli_version // "" | if . == "" then "unknown" else . end' "$1")" || exit 1
[[ -n "$out" ]] || { echo "session-versions: no session_meta in $1" >&2; exit 1; }
sort -u <<<"$out"
