#!/usr/bin/env bash
# agent-night-home.sh — a home of its own for one agent and one night (#2231,
# phase N3), for an agent whose login lives in its home.
#
# WHY. Without one the cells run in the operator's real home: their live sessions
# land in the recording daemon's view, and codex's background server there, which
# updates itself, writes the sessions (docs/onboarding-nightly.md, "Known
# limits"). agent-home.sh has the variables; its `optin` rows need a home that
# was seeded first, and this file is that seeding for codex and pi.
#
# THE LOGIN IS A LINK, NEVER A COPY. Both agents refresh an expired token and
# write the new one back, and a refresh token used from a copy invalidates the
# other one. Both keep the link and write the real file, read in their code: pi
# 0.83.0 and 1.11.0 write through it (writeFileSync, dist/core/auth-storage.js),
# and so does codex 0.147.0 (truncate and write, login/src/auth/storage.rs);
# codex 0.180.0 follows the link and replaces the file behind it (storage_file.rs).
# Seen live for pi 1.11.0 alone: on 2026-12-25 the real login was written while a
# cell ran, in the same file, and the link stayed. Not for codex: after #2233's
# night its link was still a link, but its login had not been written.
# A version that replaced the link instead would leave the only valid token in the
# night home, so night_home_problem looks for that and night_home_remove then
# keeps the home.
#
# pi's lock on the login holds through the link, codex's does not
# (docs/onboarding-nightly.md, "Known limits").
#
# No model is named: the agent's own default is what a user gets.
#
# Needs agent-home.sh sourced first. Sourced, not executed; bash 3.2.

# codex_server_pids: codex runs its sessions in a background server of the home,
# which outlives the TUI and the tmux session it ran in.
# shellcheck source=/dev/null
source "$(dirname "${BASH_SOURCE[0]}")/../../../../replaydata/agents/codex/app-server.sh"

# night_home_login <agent>: prints the real login file; 1 for an agent this file
# cannot seed a home for.
night_home_login() {
  case "$1" in
    codex) printf '%s\n' "$HOME/.codex/auth.json" ;;
    pi)    printf '%s\n' "$HOME/.pi/agent/auth.json" ;;
    *)     return 1 ;;
  esac
}

# night_home_var <agent>: prints the variable that moves the agent's home when a
# night home is to be made for it; 1 when not: it has no opt-in row, no seeding
# here, or the caller chose a home already.
night_home_var() {
  local var
  [[ "$(agent_home_policy "$1")" == optin ]] && night_home_login "$1" >/dev/null || return 1
  var="$(agent_home_var "$1")"
  [[ -n "$var" && -z "${!var:-}" ]] || return 1
  printf '%s\n' "$var"
}

# night_home_create <agent> <dir>: makes the home. 1 with the reason on stdout
# when the agent could not run in it.
night_home_create() {
  local login
  login="$(night_home_login "$1")" || { echo "no seeding is known for $1"; return 1; }
  if [[ "$1" == pi && -e "$login" ]] && ! jq -e 'has("openai-codex")' "$login" >/dev/null 2>&1; then
    echo "pi's login has no openai-codex entry, the provider its recordings use"
    return 1
  fi
  (umask 077 && mkdir -p "$2") && ln -s "$login" "$2/${login##*/}" || { echo "could not make a home for $1"; return 1; }
  case "$1" in
    codex) echo 'check_for_update_on_startup = false' > "$2/config.toml" ;;
    pi)    echo '{"defaultProvider": "openai-codex"}' > "$2/settings.json" ;;
    *) false ;; # night_home_login above answers for no other agent
  esac || { echo "could not write the settings of $1's home"; return 1; }
}

# night_home_problem <agent> <dir>: prints what is wrong with the login after the
# night, or nothing. It reads the login only to see that it parses.
night_home_problem() {
  local login link
  login="$(night_home_login "$1")" || return 0
  link="$2/${login##*/}"
  if [[ ! -L "$link" ]]; then
    echo "its login file is no longer a link to the real one, so a refreshed token may exist only in the night's home"
  elif [[ "$(readlink "$link")" != "$login" ]]; then
    echo "its login link no longer points to the real login"
  elif ! jq -e 'type == "object" and length > 0' "$login" >/dev/null 2>&1; then
    echo "the real login file no longer parses"
  fi
}

# night_home_remove <agent> <dir>: removes the home and the link in it, never what
# the link points to. The home is kept, with 1 and the reason on stderr, when its
# login is a file of its own, and when a codex server still runs in it: that one
# may refresh the token, and needs the link to write it back.
night_home_remove() {
  local login pids
  login="$(night_home_login "$1")" || return 0
  if [[ "$1" == codex ]] && { ! pids="$(codex_server_pids "$2")" || [[ -n "$pids" ]]; }; then
    echo "nightly: $2 is kept: codex's background server may still run in it (PIDs: ${pids:-could not look})" >&2
    return 1
  fi
  if [[ -e "$2/${login##*/}" && ! -L "$2/${login##*/}" ]]; then
    echo "nightly: $2 is kept: its ${login##*/} is no link any more and may hold $1's only valid token" >&2
    return 1
  fi
  rm -rf "${2:?}"
}
