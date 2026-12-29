#!/usr/bin/env bash
# agent-preflight_test.sh — unit tests for agent-preflight.sh (#2234).
# Plain bash, no framework. Run directly or via scripts/smoke-test.sh.
#
# Every case runs the lib in a child under `env -i` with a throwaway HOME and a
# PATH whose first entry holds stub `security`, `docker` and `curl`, so the
# host's real logins, keychain and services can never decide a result — and
# nothing here reads or writes the operator's real state. The stubs log their
# argv, which is how "never reads a secret" and "the probe really ran" are
# OBSERVED rather than assumed.

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$DIR/../../../.." && pwd)"
LIB="$DIR/agent-preflight.sh"
SCENARIOS="$ROOT/replaydata/agents/scenarios.json"
TAB=$'\t'

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — $2"; fails=$((fails + 1)); return 0; }
assert_eq() {
  if [[ "$3" == "$2" ]]; then pass "$1"; else fail "$1" "expected [$2] got [$3]"; fi
  return 0
}
assert_has() { # label haystack needle
  if [[ "$2" == *"$3"* ]]; then pass "$1"; else fail "$1" "wanted [$3] in [$2]"; fi
  return 0
}

for tool in jq curl; do
  command -v "$tool" >/dev/null 2>&1 || { echo "agent-preflight_test: $tool is required and not on PATH — this test cannot run" >&2; exit 1; }
done
[[ -r "$SCENARIOS" ]] || { echo "agent-preflight_test: $SCENARIOS is unreadable — this test cannot run" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
H="$TMP/home"; mkdir -p "$H"
STUBS="$TMP/stubs"; mkdir -p "$STUBS"
LOG="$TMP/stub.log"

# security: logs argv; exit status from $STUB_SECURITY_RC (default 44 = not found).
cat > "$STUBS/security" <<STUB
#!/bin/sh
echo "security \$*" >> "$LOG"
exit \${STUB_SECURITY_RC:-44}
STUB
# docker: logs argv; STUB_DOCKER_HANG=1 marks "started" then outlives any bound.
cat > "$STUBS/docker" <<STUB
#!/bin/sh
echo "docker \$*" >> "$LOG"
if [ -n "\$STUB_DOCKER_HANG" ]; then echo started > "$TMP/docker-started"; sleep 30; fi
exit \${STUB_DOCKER_RC:-1}
STUB
# curl: logs argv; prints \$STUB_CURL_BODY when set, else fails like a refused connection.
cat > "$STUBS/curl" <<STUB
#!/bin/sh
echo "curl \$*" >> "$LOG"
[ -n "\$STUB_CURL_BODY" ] || exit 7
printf '%s' "\$STUB_CURL_BODY"
STUB
chmod +x "$STUBS"/*

# ap <agent> [VAR=val …] → sets OUT (stdout), ERR (stderr), RC. A fresh HOME
# subtree per call is the caller's job (reset_home).
ap() {
  local agent="$1"; shift
  OUT="$(env -i HOME="$H" PATH="$STUBS:$PATH" TMPDIR="$TMP" "$@" \
    "$BASH" -c 'source "$1"; agent_preflight "$2"' _ "$LIB" "$agent" 2>"$TMP/err")"
  RC=$?
  ERR="$(cat "$TMP/err")"
  return 0
}
reset_home() { rm -rf "$H"; mkdir -p "$H"; : > "$LOG"; rm -f "$TMP/docker-started"; return 0; }
expect_ok() { # label agent [env…]
  local label="$1" agent="$2"; shift 2
  ap "$agent" "$@"
  if [[ "$RC" == 0 && "$OUT" == "ok" ]]; then pass "$label"; else fail "$label" "wanted ok/rc0, got rc=$RC out=[$OUT] err=[$ERR]"; fi
  return 0
}
expect_not_run() { # label agent reason-fragment [env…]
  local label="$1" agent="$2" frag="$3"; shift 3
  ap "$agent" "$@"
  if [[ "$RC" == 0 && "$OUT" == "not_run${TAB}"*"$frag"* && "$OUT" != *$'\n'* ]]; then pass "$label"; else fail "$label" "wanted not_run…[$frag], got rc=$RC out=[$OUT] err=[$ERR]"; fi
  return 0
}

now_plus() { jq -rn --argjson s "$1" '(now + $s) | todate'; }

echo "== the column list is exactly meta.min_versions (the coverage tripwire) =="
want="$(jq -r '.meta.min_versions | keys[]' "$SCENARIOS" | sort | tr '\n' ' ')"
got="$(env -i "$BASH" -c 'source "$1"; printf "%s\n" $AGENT_PREFLIGHT_COLUMNS' _ "$LIB" | sort | tr '\n' ' ')"
assert_eq "AGENT_PREFLIGHT_COLUMNS == meta.min_versions keys" "$want" "$got"

echo "== a bare host: no column may come out ok (a default-ok arm cannot hide) =="
reset_home
for a in $(jq -r '.meta.min_versions | keys[]' "$SCENARIOS"); do
  ap "$a"
  if [[ "$RC" == 0 && "$OUT" == "not_run${TAB}"?* ]]; then pass "bare host: $a is not_run"; else fail "bare host: $a" "rc=$RC out=[$OUT] err=[$ERR]"; fi
done

echo "== unknown agent: rc 2, stdout empty, reason on stderr =="
ap "no-such-agent"
assert_eq "unknown agent rc" "2" "$RC"
assert_eq "unknown agent stdout empty" "" "$OUT"
assert_has "unknown agent names itself on stderr" "$ERR" "no-such-agent"
ap ""
assert_eq "empty agent rc" "2" "$RC"

echo "== codex =="
reset_home; mkdir -p "$H/.codex"
echo '{"canary":"SECRETCANARY-codex"}' > "$H/.codex/auth.json"
expect_ok "codex: auth.json parses" codex
ap codex
[[ "$OUT$ERR" != *SECRETCANARY* ]] && pass "codex: the credential's content is never printed" || fail "codex: secret leaked" "$OUT$ERR"
echo 'not json' > "$H/.codex/auth.json"
expect_not_run "codex: unparsable auth.json" codex "unreadable or not"
rm "$H/.codex/auth.json"
expect_not_run "codex: missing auth.json" codex "no auth.json"
mkdir -p "$TMP/ch"; echo '{"a":1}' > "$TMP/ch/auth.json"
expect_ok "codex: CODEX_HOME wins over ~/.codex" codex CODEX_HOME="$TMP/ch"

echo "== pi =="
reset_home
expect_not_run "pi: missing" pi "no auth.json"
mkdir -p "$H/.pi/agent"; echo '{"x":{"k":1}}' > "$H/.pi/agent/auth.json"
expect_ok "pi: auth.json under ~/.pi/agent" pi
echo '{}' > "$H/.pi/agent/auth.json"
expect_not_run "pi: empty object" pi "not a non-empty"

echo "== claudecode =="
reset_home
expect_not_run "claudecode: no file, no keychain item" claudecode "not logged in"
expect_ok "claudecode: keychain item exists" claudecode STUB_SECURITY_RC=0
if grep -qE 'security .*-(w|g)( |$)' "$LOG"; then fail "claudecode: keychain probed by attributes only" "argv: $(cat "$LOG")"; else pass "claudecode: keychain probed by attributes only (no -w/-g in: $(head -1 "$LOG"))"; fi
mkdir -p "$H/.claude"; echo '{"claudeAiOauth":{"x":1}}' > "$H/.claude/.credentials.json"
expect_ok "claudecode: credentials file" claudecode
reset_home
expect_not_run "claudecode: keychain item missing" claudecode "Claude Code-credentials"
ap claudecode STUB_SECURITY_RC=51
assert_eq "claudecode: an erroring keychain probe is 'could not decide'" "2" "$RC"
assert_eq "claudecode: …and stdout stays empty" "" "$OUT"

echo "== opencode =="
reset_home
expect_not_run "opencode: no auth.json" opencode "no opencode auth.json"
mkdir -p "$H/.local/share/opencode"; echo '{"anthropic":{"type":"api"}}' > "$H/.local/share/opencode/auth.json"
expect_ok "opencode: a provider is configured" opencode
echo '{}' > "$H/.local/share/opencode/auth.json"
expect_not_run "opencode: auth.json holds no provider" opencode "no provider"

echo "== opencode-v2 =="
reset_home
expect_not_run "opencode-v2: no service.json" opencode-v2 "no 2.x service.json"
mkdir -p "$H/.local/state/opencode"
sleep 60 & SVC=$!
echo "{\"pid\": $SVC, \"url\": \"http://127.0.0.1:1\"}" > "$H/.local/state/opencode/service.json"
expect_not_run "opencode-v2: service alive but the model does not answer" opencode-v2 "did not answer"
expect_ok "opencode-v2: service alive and model answers" opencode-v2 STUB_CURL_BODY='{"data":[]}'
kill "$SVC" 2>/dev/null; wait "$SVC" 2>/dev/null
expect_not_run "opencode-v2: service pid is gone" opencode-v2 "not running" STUB_CURL_BODY='{"data":[]}'

echo "== hermes =="
reset_home; mkdir -p "$H/.hermes"
printf 'model:\n  provider: openrouter\n' > "$H/.hermes/config.yaml"
echo 'KEY=1' > "$H/.hermes/.env"
expect_not_run "hermes: docker down" hermes "docker is not answering" STUB_DOCKER_RC=1
expect_ok "hermes: docker up, provider and credentials present" hermes STUB_DOCKER_RC=0
rm "$H/.hermes/.env"
expect_not_run "hermes: provider named but no credentials" hermes "neither .env nor auth.json" STUB_DOCKER_RC=0
printf 'model:\n  default: x\n' > "$H/.hermes/config.yaml"
echo 'KEY=1' > "$H/.hermes/.env"
expect_not_run "hermes: no provider" hermes "no provider: line" STUB_DOCKER_RC=0

echo "== deepseek-harness =="
reset_home
expect_not_run "deepseek-harness: LM Studio unreachable" deepseek-harness "did not answer"
expect_not_run "deepseek-harness: model not listed" deepseek-harness "does not list" STUB_CURL_BODY='{"data":[{"id":"other/model"}]}'
expect_ok "deepseek-harness: model listed" deepseek-harness STUB_CURL_BODY='{"data":[{"id":"qwen/qwen3.5-9b"}]}'

echo "== aider =="
reset_home
expect_not_run "aider: nothing" aider "no provider API key"
expect_ok "aider: API key in the environment" aider ANTHROPIC_API_KEY=x
printf 'model: gpt-4o\nopenai-api-key: sk-canary\n' > "$H/.aider.conf.yml"
expect_ok "aider: key in ~/.aider.conf.yml" aider
printf 'model: gpt-4o\n' > "$H/.aider.conf.yml"
expect_not_run "aider: conf without a key" aider "no provider API key"

echo "== mistral-vibe =="
reset_home
expect_not_run "mistral-vibe: none" mistral-vibe "MISTRAL_API_KEY"
expect_ok "mistral-vibe: env var" mistral-vibe MISTRAL_API_KEY=x
mkdir -p "$H/.vibe"; echo 'MISTRAL_API_KEY=abc' > "$H/.vibe/.env"
expect_ok "mistral-vibe: ~/.vibe/.env" mistral-vibe
echo 'OTHER=abc' > "$H/.vibe/.env"
expect_not_run "mistral-vibe: .env without the key" mistral-vibe "MISTRAL_API_KEY"

echo "== mistral-vibe-v3 =="
reset_home
expect_not_run "mistral-vibe-v3: keychain item missing" mistral-vibe-v3 "no keychain item"
expect_ok "mistral-vibe-v3: keychain item exists" mistral-vibe-v3 STUB_SECURITY_RC=0
expect_ok "mistral-vibe-v3: the service name is overridable" mistral-vibe-v3 STUB_SECURITY_RC=0 AGENT_PREFLIGHT_VIBE_KEYCHAIN_SERVICE=custom-svc
assert_has "mistral-vibe-v3: the probe asked for that service" "$(cat "$LOG")" "-s custom-svc"

echo "== copilot =="
reset_home
expect_not_run "copilot: nothing" copilot "no keychain item"
expect_ok "copilot: keychain item" copilot STUB_SECURITY_RC=0
mkdir -p "$H/.config/gh"; printf 'github.com:\n    user: someone\n' > "$H/.config/gh/hosts.yml"
expect_ok "copilot: gh login" copilot
reset_home
expect_ok "copilot: token env var" copilot GH_TOKEN=x

echo "== gemini-cli =="
reset_home
expect_not_run "gemini-cli: unset" gemini-cli "GEMINI_API_KEY is unset"
expect_ok "gemini-cli: set" gemini-cli GEMINI_API_KEY=x
expect_not_run "gemini-cli: set but empty" gemini-cli "GEMINI_API_KEY is unset" GEMINI_API_KEY=

echo "== kiro-cli =="
reset_home; mkdir -p "$H/.aws/sso/cache"
expect_not_run "kiro-cli: no cache" kiro-cli "no SSO token"
echo "{\"clientId\":\"c\",\"expiresAt\":\"$(now_plus 3600)\"}" > "$H/.aws/sso/cache/reg.json"
expect_not_run "kiro-cli: a client registration is not a login" kiro-cli "no SSO token"
echo "{\"accessToken\":\"t\",\"expiresAt\":\"$(now_plus -3600)\"}" > "$H/.aws/sso/cache/tok.json"
expect_not_run "kiro-cli: expired token" kiro-cli "expired"
echo "{\"accessToken\":\"t\",\"expiresAt\":\"$(now_plus 3600)\"}" > "$H/.aws/sso/cache/tok.json"
expect_ok "kiro-cli: token not expired" kiro-cli
echo '{"accessToken":"t"}' > "$H/.aws/sso/cache/tok.json"
expect_not_run "kiro-cli: expiry undeterminable is named, never assumed ok" kiro-cli "undeterminable"

echo "== antigravity =="
reset_home; mkdir -p "$H/.gemini"
expect_not_run "antigravity: missing" antigravity "no ~/.gemini/oauth_creds.json"
echo "{\"access_token\":\"t\",\"expiry_date\":$(( ($(date +%s) + 3600) * 1000 ))}" > "$H/.gemini/oauth_creds.json"
expect_ok "antigravity: not expired" antigravity
echo "{\"access_token\":\"t\",\"expiry_date\":$(( ($(date +%s) - 3600) * 1000 ))}" > "$H/.gemini/oauth_creds.json"
expect_not_run "antigravity: expired" antigravity "expired"
echo '{"access_token":"t"}' > "$H/.gemini/oauth_creds.json"
expect_not_run "antigravity: expiry undeterminable is named, never assumed ok" antigravity "undeterminable"
echo 'garbage' > "$H/.gemini/oauth_creds.json"
expect_not_run "antigravity: unparsable" antigravity "unparsable"

echo "== kiro-ide =="
IDE_TOKEN="$H/.aws/sso/cache/kiro-auth-token.json"
reset_home; mkdir -p "$H/.aws/sso/cache"
echo "{\"accessToken\":\"t\",\"refreshToken\":\"r\",\"expiresAt\":\"$(now_plus 3600)\"}" > "$H/.aws/sso/cache/kiro-auth-token-cli.json"
expect_not_run "kiro-ide: another program's token is not its sign-in" kiro-ide "nobody is signed in"
echo "{\"accessToken\":\"SECRET-A\",\"refreshToken\":\"SECRET-R\",\"expiresAt\":\"$(now_plus 3600)\"}" > "$IDE_TOKEN"
expect_ok "kiro-ide: signed in" kiro-ide
echo "{\"accessToken\":\"SECRET-A\",\"refreshToken\":\"SECRET-R\",\"expiresAt\":\"$(now_plus -86400)\"}" > "$IDE_TOKEN"
expect_ok "kiro-ide: an old access token that can be renewed is signed in" kiro-ide
echo "{\"accessToken\":\"SECRET-A\",\"refreshToken\":\"\",\"expiresAt\":\"$(now_plus 3600)\"}" > "$IDE_TOKEN"
expect_not_run "kiro-ide: no refresh token" kiro-ide "holds no refresh token"
assert_eq "kiro-ide: no token text in the answer" "0" "$(printf '%s%s' "$OUT" "$ERR" | grep -c SECRET)"
echo 'garbage' > "$IDE_TOKEN"
expect_not_run "kiro-ide: unreadable file" kiro-ide "holds no refresh token"

echo "== always NOT RUN: muse, junie =="
reset_home
expect_not_run "muse" muse "#2062" MISTRAL_API_KEY=x STUB_SECURITY_RC=0
expect_not_run "junie" junie "no driver"

echo "== a hung probe is cut off within its bound and comes out not_run =="
reset_home; mkdir -p "$H/.hermes"
printf 'model:\n  provider: x\n' > "$H/.hermes/config.yaml"; echo 'K=1' > "$H/.hermes/.env"
SECONDS=0
ap hermes STUB_DOCKER_HANG=1 AGENT_PREFLIGHT_TIMEOUT=1
took=$SECONDS
if [[ -e "$TMP/docker-started" ]]; then pass "the hung stub really started (the subject ran)"; else fail "the hung stub started" "no marker — the probe never ran docker"; fi
if [[ "$RC" == 0 && "$OUT" == "not_run${TAB}"*"not answering"* ]]; then pass "hung docker → not_run"; else fail "hung docker → not_run" "rc=$RC out=[$OUT]"; fi
if [[ "$took" -le 6 ]]; then pass "cut off within its bound (took ${took}s for a 1s bound, stub sleeps 30s)"; else fail "cut off within its bound" "took ${took}s"; fi

echo "== robustness (review of #2270) =="
reset_home; mkdir -p "$H/.codex"
echo '{"OPENAI_API_KEY":null,"tokens":null}' > "$H/.codex/auth.json"
expect_not_run "codex: a hollow auth.json (all null) is not a login" codex "not a non-empty"
OUT="$(env -i HOME="$H" PATH="$STUBS:$PATH" "$BASH" -c 'set -e; source "$1"; agent_preflight gemini-cli; echo after-$?' _ "$LIB" 2>&1)"
assert_eq "a set -e caller survives a NOT RUN arm and sees rc 0" "not_run${TAB}GEMINI_API_KEY is unset (the driver refuses to run without it)
after-0" "$OUT"
ap deepseek-harness AGENT_PREFLIGHT_LMSTUDIO_URL=$'http://x\ty\nz'
assert_eq "a control character in an override cannot break the one-line contract" "1" "$(printf '%s\n' "$OUT" | wc -l | tr -d ' ')"
assert_eq "…and leaves exactly one TAB" "1" "$(printf '%s' "$OUT" | tr -cd '\t' | wc -c | tr -d ' ')"
cat > "$STUBS/security" <<STUB
#!/bin/sh
echo "security \$*" >> "$LOG"
[ -n "\$STUB_SECURITY_HANG" ] && sleep 30
exit \${STUB_SECURITY_RC:-44}
STUB
SECONDS=0
ap claudecode STUB_SECURITY_HANG=1 AGENT_PREFLIGHT_TIMEOUT=1
assert_has "a hung keychain probe comes out not_run" "$OUT" "did not answer within"
[[ "$SECONDS" -le 6 ]] && pass "…within its bound" || fail "keychain probe bound" "took ${SECONDS}s"
assert_eq "a bound of 08 is 8 seconds" "8" "$(AGENT_PREFLIGHT_TIMEOUT=08 "$BASH" -c 'source "$1"; _ap_timeout' _ "$LIB" 2>&1)"
ap copilot STUB_SECURITY_RC=51
assert_eq "copilot: an erroring keychain probe is 'could not decide'" "2" "$RC"
JQLESS="$TMP/nojq"; mkdir -p "$JQLESS"; ln -sf "$(command -v tr)" "$JQLESS/tr"
OUT="$(env -i HOME="$H" PATH="$JQLESS" "$BASH" -c 'source "$1"; agent_preflight codex' _ "$LIB" 2>/dev/null)"; RC=$?
assert_eq "no jq: codex could not decide (rc 2)" "2" "$RC"

echo "== no probe ever asks the keychain for a secret =="
if grep -qE 'security .*-(w|g)( |$)' "$LOG"; then fail "no -w/-g across the run" "$(grep -E 'security' "$LOG")"; else pass "no -w/-g across the run"; fi

echo
if [[ "$fails" -gt 0 ]]; then echo "agent-preflight_test: $fails FAILED"; exit 1; fi
echo "agent-preflight_test: all passed"
