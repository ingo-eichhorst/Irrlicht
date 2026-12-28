#!/usr/bin/env bash
# agent-preflight.sh — "can this agent be driven unattended on THIS host?",
# one answer per matrix column (#2234, child of the nightly epic #2220).
#
# Sourced, not executed. bash 3.2-clean (no associative arrays, no `timeout`
# binary, no `${var,,}`), and it changes no shell option of its caller.
#
#   source "$SCRIPT_DIR/lib/agent-preflight.sh"
#   agent_preflight codex    # prints `ok` or `not_run<TAB><reason>`
#
# THE CONTRACT (fixed — #2231's nightly codes against it; do not change):
#
#   agent_preflight <agent>
#     stdout  exactly one line: `ok`, or `not_run<TAB><reason>`
#     return  0 when it decided (either line); 2 when it could not decide
#             (unknown agent, a probe that errored) — the reason goes to
#             stderr and stdout stays EMPTY.
#
# WHAT IT NEVER DOES. It never prompts and never reads a secret's value:
#   - a keychain item is probed by its attributes (`security
#     find-generic-password -s <service>` with no -w/-g, so the secret is never
#     decrypted and the OS has nothing to ask about);
#   - a credential file is parsed for presence and expiry by jq filters that
#     emit a boolean, never the content;
#   - an env var is tested for being non-empty, never echoed;
#   - every probe that can block (security, docker, curl) runs under a bound
#     (_ap_run) — stock macOS has no timeout(1).
# Reasons name a location by its `~/…` or `$VAR/…` spelling, never the
# expanded home path, so a census can be pasted without redaction of the host.
#
# ONE ARM PER COLUMN. AGENT_PREFLIGHT_COLUMNS is the list; every name in it has
# an `_ap_arm_<name>` function (dashes become underscores), and a column with
# no arm is the dispatcher's "no probe arm" → return 2, never a default `ok`.
# agent-preflight_test.sh reads meta.min_versions out of
# replaydata/agents/scenarios.json and fails when the two differ either way.
#
# Overrides (for the tests and for a host whose layout differs):
#   AGENT_PREFLIGHT_TIMEOUT          whole seconds a probe may run (default 10)
#   AGENT_PREFLIGHT_LMSTUDIO_URL     default http://127.0.0.1:1234/v1/models
#   AGENT_PREFLIGHT_LMSTUDIO_MODEL   default qwen/qwen3.5-9b
#   AGENT_PREFLIGHT_OC2_MODEL_URL    default http://127.0.0.1:8087/v1/models
#   AGENT_PREFLIGHT_COPILOT_KEYCHAIN_SERVICE   default copilot-cli   (UNMEASURED)
#   AGENT_PREFLIGHT_VIBE_KEYCHAIN_SERVICE      default vibe          (UNMEASURED)
#
# The two UNMEASURED service names are guesses: no copilot or vibe 3.x is
# installed on the host this was written on, so neither could be observed. A
# wrong name fails closed (NOT RUN naming the service it looked for), which is
# the safe direction; docs/onboarding-unattended-auth.md says how to measure.

# shellcheck disable=SC2034  # the column list is read by agent_preflight and by tests
AGENT_PREFLIGHT_COLUMNS="codex pi claudecode opencode opencode-v2 hermes deepseek-harness aider mistral-vibe mistral-vibe-v3 copilot gemini-cli kiro-cli antigravity muse junie kiro-ide"

# Arm protocol: an arm returns 0 (ok), 1 (NOT RUN; _AP_REASON says why) or 2
# (could not decide; _AP_REASON says why).
_AP_REASON=""

_ap_timeout() {
  local t="${AGENT_PREFLIGHT_TIMEOUT:-10}"
  case "$t" in ''|*[!0-9]*) t=10 ;; *) ;; esac  # a whole number
  t=$((10#$t))   # as decimal: a leading zero would make it octal
  [[ "$t" -ge 1 ]] || t=1
  printf '%s' "$t"
}

# _ap_run <out-file> <cmd> [args…] — run a command bounded by the probe
# timeout, stdout to <out-file>, stderr dropped, stdin closed. Returns the
# command's status, or 124 when it was cut off. Bash 3.2 has no `timeout`, so
# this polls the child at 100 ms and kills it (and its direct children, for a
# wrapper script) at the deadline.
_ap_run() {
  local out="$1" pid ticks i=0
  shift
  ticks=$(( $(_ap_timeout) * 10 ))
  "$@" >"$out" 2>/dev/null </dev/null &
  pid=$!
  while kill -0 "$pid" 2>/dev/null; do
    if [[ "$i" -ge "$ticks" ]]; then
      pkill -P "$pid" 2>/dev/null
      kill "$pid" 2>/dev/null
      wait "$pid" 2>/dev/null
      return 124
    fi
    sleep 0.1
    i=$((i + 1))
  done
  wait "$pid"
}

# _ap_tmp: a scratch file for _ap_run's output, removed by its caller.
_ap_tmp() { mktemp "${TMPDIR:-/tmp}/agent-preflight.XXXXXX"; }

# _ap_have_jq: the credential-file arms need jq; without it they cannot judge,
# which is "could not decide", never "ok" and never a silent skip.
_ap_have_jq() {
  command -v jq >/dev/null 2>&1 && return 0
  _AP_REASON="jq is not on PATH, so a credential file cannot be judged"
  return 1
}

# _ap_json_nonempty <file>: parses as JSON and holds at least one non-null,
# non-empty, non-false scalar, so {} and {"k":null} are not a login (jq prints
# nothing, only the exit status is read).
_ap_json_nonempty() {
  [[ -r "$1" ]] && jq -e '[.. | scalars | select(. != null and . != "" and . != false)] | length > 0' "$1" >/dev/null 2>&1
}

# _ap_keychain_item <service>: 0 present, 1 absent, 2 errored/cut off. By
# attributes only — no -w, no -g — so the secret is never decrypted.
_ap_keychain_item() {
  local svc="$1" tmp rc
  command -v security >/dev/null 2>&1 || { _AP_REASON="security(1) is not on PATH, so the keychain cannot be probed"; return 2; }
  tmp="$(_ap_tmp)" || { _AP_REASON="mktemp failed"; return 2; }
  _ap_run "$tmp" security find-generic-password -s "$svc"
  rc=$?
  rm -f "$tmp"
  case "$rc" in
    0)   return 0 ;;
    44)  return 1 ;;   # errSecItemNotFound
    124) _AP_REASON="the keychain probe for '$svc' did not answer within $(_ap_timeout)s"; return 1 ;;
    *)   _AP_REASON="the keychain probe for '$svc' failed (security exit $rc), not 'item not found'"; return 2 ;;
  esac
}

# _ap_http_get <url> <out-file>: bounded GET. 0 answered 2xx, 1 did not.
_ap_http_get() {
  command -v curl >/dev/null 2>&1 || return 1
  _ap_run "$2" curl -fsS --max-time "$(_ap_timeout)" "$1"
}

# ---- one arm per column -----------------------------------------------------

_ap_arm_codex() {
  local f="${CODEX_HOME:-$HOME/.codex}/auth.json"
  _ap_have_jq || return 2
  if [[ ! -e "$f" ]]; then _AP_REASON="no auth.json under \$CODEX_HOME or ~/.codex (codex login not done)"; return 1; fi
  if ! _ap_json_nonempty "$f"; then _AP_REASON="codex auth.json is unreadable or not a non-empty JSON document"; return 1; fi
  return 0
}

_ap_arm_pi() {
  local f="${PI_CODING_AGENT_DIR:-$HOME/.pi/agent}/auth.json"
  _ap_have_jq || return 2
  if [[ ! -e "$f" ]]; then _AP_REASON="no auth.json under \$PI_CODING_AGENT_DIR or ~/.pi/agent (pi login not done)"; return 1; fi
  if ! _ap_json_nonempty "$f"; then _AP_REASON="pi auth.json is unreadable or not a non-empty JSON document"; return 1; fi
  return 0
}

_ap_arm_claudecode() {
  local f="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/.credentials.json" rc
  if [[ -e "$f" ]]; then
    _ap_have_jq || return 2
    _ap_json_nonempty "$f" && return 0
  fi
  _AP_REASON=""
  _ap_keychain_item "Claude Code-credentials"; rc=$?
  case "$rc" in
    0) return 0 ;;
    1) [[ -n "$_AP_REASON" ]] || _AP_REASON="not logged in: no keychain item 'Claude Code-credentials' and no usable .credentials.json"
       return 1 ;;
    *) return 2 ;;
  esac
}

_ap_arm_opencode() {
  local f="${XDG_DATA_HOME:-$HOME/.local/share}/opencode/auth.json"
  _ap_have_jq || return 2
  if [[ ! -e "$f" ]]; then _AP_REASON="no opencode auth.json under \$XDG_DATA_HOME or ~/.local/share (no provider configured)"; return 1; fi
  if ! _ap_json_nonempty "$f"; then _AP_REASON="opencode auth.json holds no provider"; return 1; fi
  return 0
}

_ap_arm_opencode_v2() {
  local sj="${XDG_STATE_HOME:-$HOME/.local/state}/opencode/service.json" pid tmp rc url
  url="${AGENT_PREFLIGHT_OC2_MODEL_URL:-http://127.0.0.1:8087/v1/models}"
  _ap_have_jq || return 2
  if [[ ! -r "$sj" ]]; then _AP_REASON="no 2.x service.json under \$XDG_STATE_HOME or ~/.local/state (no service running)"; return 1; fi
  pid="$(jq -r '.pid // empty' "$sj" 2>/dev/null)"
  case "$pid" in ''|*[!0-9]*) _AP_REASON="service.json names no usable pid"; return 1 ;; *) ;; esac  # a pid
  if ! kill -0 "$pid" 2>/dev/null; then _AP_REASON="the 2.x service pid in service.json is not running"; return 1; fi
  tmp="$(_ap_tmp)" || { _AP_REASON="mktemp failed"; return 2; }
  _ap_http_get "$url" "$tmp"; rc=$?
  rm -f "$tmp"
  if [[ "$rc" -ne 0 ]]; then _AP_REASON="the local model at $url did not answer (curl exit $rc)"; return 1; fi
  return 0
}

_ap_arm_hermes() {
  local home="${HERMES_HOME:-$HOME/.hermes}" tmp rc
  command -v docker >/dev/null 2>&1 || { _AP_REASON="docker is not installed: hermes' terminal and file tools vanish without it"; return 1; }
  tmp="$(_ap_tmp)" || { _AP_REASON="mktemp failed"; return 2; }
  _ap_run "$tmp" docker info; rc=$?
  rm -f "$tmp"
  if [[ "$rc" -ne 0 ]]; then _AP_REASON="docker is not answering (docker info exit $rc): hermes' terminal and file tools vanish"; return 1; fi
  if ! grep -Eq '^[[:space:]]*provider:[[:space:]]*[^[:space:]]' "$home/config.yaml" 2>/dev/null; then
    _AP_REASON="no provider: line in \$HERMES_HOME/config.yaml (~/.hermes)"; return 1
  fi
  if [[ ! -s "$home/.env" ]] && [[ ! -s "$home/auth.json" ]]; then
    _AP_REASON="a provider is named but \$HERMES_HOME holds neither .env nor auth.json"; return 1
  fi
  return 0
}

_ap_arm_deepseek_harness() {
  local url="${AGENT_PREFLIGHT_LMSTUDIO_URL:-http://127.0.0.1:1234/v1/models}"
  local model="${AGENT_PREFLIGHT_LMSTUDIO_MODEL:-qwen/qwen3.5-9b}" tmp rc
  _ap_have_jq || return 2
  tmp="$(_ap_tmp)" || { _AP_REASON="mktemp failed"; return 2; }
  _ap_http_get "$url" "$tmp"; rc=$?
  if [[ "$rc" -ne 0 ]]; then rm -f "$tmp"; _AP_REASON="LM Studio did not answer at $url (curl exit $rc)"; return 1; fi
  if ! jq -e --arg m "$model" '[.data[]?.id] | index($m) != null' "$tmp" >/dev/null 2>&1; then
    rm -f "$tmp"; _AP_REASON="LM Studio answers but does not list $model"; return 1
  fi
  rm -f "$tmp"
  return 0
}

_ap_arm_aider() {
  local v conf="$HOME/.aider.conf.yml"
  for v in OPENAI_API_KEY ANTHROPIC_API_KEY GEMINI_API_KEY DEEPSEEK_API_KEY OPENROUTER_API_KEY MISTRAL_API_KEY; do
    [[ -n "$(printenv "$v" 2>/dev/null)" ]] && return 0
  done
  if grep -Eq '^[[:space:]]*(openai-api-key|anthropic-api-key|api-key)[[:space:]]*:[[:space:]]*[^[:space:]]' "$conf" 2>/dev/null; then
    return 0
  fi
  _AP_REASON="no provider API key in the environment and none in ~/.aider.conf.yml"
  return 1
}

_ap_arm_mistral_vibe() {
  local env_file="${VIBE_HOME:-$HOME/.vibe}/.env"
  [[ -n "${MISTRAL_API_KEY:-}" ]] && return 0
  if grep -Eq '^[[:space:]]*(export[[:space:]]+)?MISTRAL_API_KEY=[^[:space:]]' "$env_file" 2>/dev/null; then
    return 0
  fi
  _AP_REASON="MISTRAL_API_KEY is neither set nor in \$VIBE_HOME/.env (~/.vibe/.env)"
  return 1
}

_ap_arm_mistral_vibe_v3() {
  local svc="${AGENT_PREFLIGHT_VIBE_KEYCHAIN_SERVICE:-vibe}" rc
  _AP_REASON=""
  _ap_keychain_item "$svc"; rc=$?
  case "$rc" in
    0) return 0 ;;
    1) [[ -n "$_AP_REASON" ]] || _AP_REASON="no keychain item '$svc' (vibe 3.x keeps its Mistral key there)"
       return 1 ;;
    *) return 2 ;;
  esac
}

_ap_arm_copilot() {
  local svc="${AGENT_PREFLIGHT_COPILOT_KEYCHAIN_SERVICE:-copilot-cli}" rc hosts v
  for v in COPILOT_GITHUB_TOKEN GH_TOKEN GITHUB_TOKEN; do
    [[ -n "$(printenv "$v" 2>/dev/null)" ]] && return 0
  done
  _AP_REASON=""
  _ap_keychain_item "$svc"; rc=$?
  [[ "$rc" -eq 0 ]] && return 0
  [[ "$rc" -eq 2 ]] && return 2
  hosts="${GH_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/gh}/hosts.yml"
  if grep -Eq '^[[:space:]]+(user|oauth_token):[[:space:]]*[^[:space:]]' "$hosts" 2>/dev/null; then
    return 0
  fi
  _AP_REASON="no keychain item '$svc' and no gh login in ~/.config/gh/hosts.yml"
  return 1
}

_ap_arm_gemini_cli() {
  [[ -n "${GEMINI_API_KEY:-}" ]] && return 0
  _AP_REASON="GEMINI_API_KEY is unset (the driver refuses to run without it)"
  return 1
}

_ap_arm_kiro_cli() {
  local dir="$HOME/.aws/sso/cache" f seen=0 verdict
  _ap_have_jq || return 2
  for f in "$dir"/*.json; do
    [[ -r "$f" ]] || continue
    # An SSO cache also holds client registrations; only a file with an
    # accessToken is a login. The filter prints one word, never a value.
    verdict="$(jq -r 'if (type == "object") and has("accessToken") then
        (try (.expiresAt | sub("\\.[0-9]+";"") | fromdateiso8601 | if . > now then "valid" else "expired" end)
         catch "unknown")
      else "skip" end' "$f" 2>/dev/null)" || verdict="unknown"
    case "$verdict" in
      valid) return 0 ;;
      expired) seen=1 ;;
      unknown) _AP_REASON="a ~/.aws/sso/cache token has no parseable expiresAt, so its expiry is undeterminable"; [[ "$seen" -eq 1 ]] || seen=2 ;;
      *) ;; # skip: the file is no login
    esac
  done
  case "$seen" in
    1) _AP_REASON="the ~/.aws/sso/cache token is expired (kiro-cli login needed)"; return 1 ;;
    2) return 1 ;;
    *) ;; # 0: no login file at all, said below
  esac
  _AP_REASON="no SSO token under ~/.aws/sso/cache (kiro-cli login not done)"
  return 1
}

# shellcheck disable=SC2088  # the ~ in a reason is literal text for a reader, never a path to expand
_ap_arm_antigravity() {
  local f="$HOME/.gemini/oauth_creds.json" verdict
  _ap_have_jq || return 2
  if [[ ! -e "$f" ]]; then _AP_REASON="no ~/.gemini/oauth_creds.json (agy login not done)"; return 1; fi
  verdict="$(jq -r 'if (type == "object") and has("access_token") then
      (if (.expiry_date | type) == "number" then (if (.expiry_date / 1000) > now then "valid" else "expired" end) else "unknown" end)
    else "empty" end' "$f" 2>/dev/null)" || verdict="unparsable"
  case "$verdict" in
    valid) return 0 ;;
    expired) _AP_REASON="the ~/.gemini/oauth_creds.json access token is expired (agy login needed)" ;;
    unknown) _AP_REASON="~/.gemini/oauth_creds.json carries no numeric expiry_date, so its expiry is undeterminable" ;;
    empty) _AP_REASON="~/.gemini/oauth_creds.json holds no access token" ;;
    *) _AP_REASON="~/.gemini/oauth_creds.json is unparsable" ;;
  esac
  return 1
}

_ap_arm_muse() {
  _AP_REASON="muse stores its credential in the keychain and prompts on every new daemon (#2062); the rig starts one daemon per cell, so an unattended run would block"
  return 1
}

_ap_arm_junie() {
  _AP_REASON="no driver and no precheck arm for junie"
  return 1
}

# The IDE keeps its sign-in in this one file. Its access token lives about an
# hour and Kiro renews it by itself, so an old access token is no reason to skip
# the column: what counts is the refresh token beside it
# (docs/onboarding-unattended-auth.md has the measurement).
_ap_arm_kiro_ide() {
  local f="$HOME/.aws/sso/cache/kiro-auth-token.json"
  _ap_have_jq || return 2
  if [[ ! -r "$f" ]]; then _AP_REASON="no ~/.aws/sso/cache/kiro-auth-token.json (nobody is signed in to Kiro IDE)"; return 1; fi
  jq -e '.refreshToken? | type == "string" and length > 0' "$f" >/dev/null 2>&1 && return 0
  _AP_REASON="the sign-in file ~/.aws/sso/cache/kiro-auth-token.json holds no refresh token, so Kiro IDE cannot renew the sign-in"
  return 1
}

# _ap_dispatch <agent> — the body of agent_preflight (below).
_ap_dispatch() {
  local agent="${1:-}" known c fn rc
  known=0
  for c in $AGENT_PREFLIGHT_COLUMNS; do [[ "$c" = "$agent" ]] && known=1; done
  if [[ "$known" -ne 1 ]]; then
    echo "agent_preflight: unknown agent '$agent'" >&2
    return 2
  fi
  fn="_ap_arm_$(printf '%s' "$agent" | tr '-' '_')"
  if ! type "$fn" >/dev/null 2>&1; then
    echo "agent_preflight: no probe arm for '$agent'" >&2
    return 2
  fi
  _AP_REASON=""
  "$fn"
  rc=$?
  case "$rc" in
    0) printf 'ok\n'; return 0 ;;
    1) _AP_REASON="${_AP_REASON//[$'\t\n\r']/ }"   # one line, one TAB, whatever an override put in a reason
       printf 'not_run\t%s\n' "${_AP_REASON:-no reason recorded}"; return 0 ;;
    *) echo "agent_preflight: $agent: could not decide: ${_AP_REASON:-the probe errored}" >&2; return 2 ;;
  esac
}

# agent_preflight <agent> — see the contract in the header. A caller running
# under `set -e` must not die on an arm's "NOT RUN" status, so errexit is
# suspended for the call and restored; the caller still sees 0 or 2.
agent_preflight() {
  local had_e=0 rc
  case $- in *e*) had_e=1; set +e ;; *) ;; esac  # errexit is off, so there is nothing to restore
  _ap_dispatch "$@"
  rc=$?
  if [[ "$had_e" -eq 1 ]]; then set -e; fi
  return "$rc"
}
