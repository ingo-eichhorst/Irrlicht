#!/usr/bin/env bash
# kiro-ide-scrub_test.sh — scrub-recording.mjs, and every committed kiro-ide
# recording held to its --check (#2192).
#
#   KIRO_IDE_SCRUB_TEST_ONLY=<section>   run one section (the mutation suites')

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$DIR/../../../.." && pwd)"
COLUMN="$ROOT/replaydata/agents/kiro-ide"
SCRUB="$COLUMN/scrub-recording.mjs"
for tool in node jq; do
  command -v "$tool" >/dev/null || { echo "kiro-ide-scrub_test: $tool is not on PATH, so this test cannot run" >&2; exit 1; }
done
TMP="$(mktemp -d)"; TMP="$(cd "$TMP" && pwd -P)"
trap 'rm -rf "$TMP"' EXIT

fails=0; SECTIONS_RUN=0; ONLY="${KIRO_IDE_SCRUB_TEST_ONLY:-}"
section() { [[ -z "$ONLY" || "$1" == "$ONLY" ]] || return 1; SECTIONS_RUN=$((SECTIONS_RUN + 1)); echo "== $2 =="; }   # key title
pass() { echo "  PASS: $1"; }
fail() { echo "  FAIL: $1 — $2"; fails=$((fails + 1)); }
assert_eq() { if [[ "$3" == "$2" ]]; then pass "$1"; else fail "$1" "expected [$2] got [$3]"; fi; }   # label want got
assert_has() { case "$3" in *"$2"*) pass "$1" ;; *) fail "$1" "wanted to find [$2] in: ${3:0:700}" ;; esac; }

ME="$(id -un)"
STORE="$TMP/run/kiro-home"; WORK="$TMP/run/cwd"
TRACE="00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
REQUEST="7b1f6cf4-0000-4000-8000-00000000abcd"

# recording <name> [extra transcript row] stages a raw recording: Kiro's row
# types and its session.json as 1.7.76 writes them, with made-up personal values.
recording() {
  local d="$TMP/$1"
  mkdir -p "$d"
  {
    printf '{"id":"a","timestamp":"t","payload":{"type":"agent_note","content":"<session_context> workspace %s, home %s, by %s"}}\n' "$WORK" "$HOME" "$ME"
    printf '{"id":"b","timestamp":"t","payload":{"type":"user","content":"Say ok, grüße","documents":[],"_meta":{"traceparent":"%s","kiro":{"peerPromptGeneration":1,"userMessageTag":"p"}}}}\n' "$TRACE"
    [[ $# -lt 2 ]] || printf '%s\n' "$2"
    printf '{"id":"c","timestamp":"t","payload":{"type":"usage_summary","promptTurnSummaries":[{"unit":"credit","unitPlural":"credits","usage":0.01}],"status":"success","executionId":"e","turnId":"e","requestIds":["%s"]}}\n' "$REQUEST"
    printf '{"id":"d","timestamp":"t","payload":{"type":"turn_end","stopReason":"end_turn","executionId":"e","turnId":"e"}}\n'
    printf '{"id":"e","timestamp":"t","payload":{"type":"session_start","agentType":"default-v2","content":"# Kiro - System Prompt. Home Directory: %s, and much more vendor text","messageId":"m"}}\n' "$HOME"
  } > "$d/transcript.jsonl"
  jq -n --arg w "$WORK" '{schemaVersion:"1.0.0",id:"sess_1",title:"Ok",agentMode:"vibe",workspacePaths:[$w],rootPaths:[$w],
    modelId:"qwen3-coder-next",modelNamedBy:{modelId:"qwen3-coder-next",by:"client"},ftaEnabled:false,
    skillCatalogueContextWindow:{modelId:"qwen3-coder-next",tokens:256000},status:"idle",
    _meta:{kiro:{policyPreset:["edit-workspace"],settings:{goal:{enabled:false}}}}}' > "$d/transcript.json"
  printf '{"seq":1,"kind":"transcript_new","transcript_path":"%s/sessions/h/sess_1/messages.jsonl","cwd":"%s"}\n' "$STORE" "$WORK" > "$d/events.jsonl"
  cp -R "$d" "$d.raw"
}
line_sizes() { LC_ALL=C awk '{ print length($0) }' "$1"; }
scrub() { OUT="$(KIRO_HOME="$STORE" node "$SCRUB" "$TMP/$1" "$WORK" 2>&1)"; RC=$?; }
check() { OUT="$(node "$SCRUB" --check "$1" 2>&1)"; RC=$?; }
refused() { # <name> <label> <reason>
  scrub "$1"
  assert_eq "$2: refused" 1 "$RC"
  assert_has "$2: says what" "$3" "$OUT"
  if diff -r "$TMP/$1" "$TMP/$1.raw" >/dev/null; then pass "$2: the files are as they were"; else fail "$2: the files are as they were" "they changed"; fi
}
# session <name> <jq program> stages a recording whose session.json that program changed.
session() {
  recording "$1"
  jq "$2" "$TMP/$1.raw/transcript.json" > "$TMP/$1/transcript.json"
  cp "$TMP/$1/transcript.json" "$TMP/$1.raw/transcript.json"
}

if section clean "a raw recording is cleaned"; then
recording good
scrub good
ALL="$(cat "$TMP/good"/*)"
assert_eq "accepted" "0:" "$RC:$OUT"
for secret in "$HOME" "$TMP" "System Prompt" "session_context" "$TRACE" "$REQUEST"; do
  case "$ALL" in *"$secret"*) fail "gone: $secret" "still in the recording" ;; *) pass "gone: $secret" ;; esac
done
assert_eq "every row keeps its byte length, so recorded sizes still fit" \
  "$(line_sizes "$TMP/good.raw/transcript.jsonl")" "$(line_sizes "$TMP/good/transcript.jsonl")"
assert_eq "the rows the replay reads are untouched" \
  "$(jq -c 'select(.payload.type == "turn_end")' "$TMP/good.raw/transcript.jsonl")" "$(jq -c 'select(.payload.type == "turn_end")' "$TMP/good/transcript.jsonl")"
assert_eq "the prompt is kept" "Say ok, grüße" "$(jq -r 'select(.payload.type == "user") | .payload.content' "$TMP/good/transcript.jsonl")"
assert_eq "the store and the workspace get fixed names" "/kiro-home/sessions/h/sess_1/messages.jsonl /workspace" "$(jq -r '"\(.transcript_path) \(.cwd)"' "$TMP/good/events.jsonl")"
assert_eq "session.json: the paths get the fixed name, the model stays" '["/workspace"] ["/workspace"] qwen3-coder-next' \
  "$(jq -r '"\(.workspacePaths) \(.rootPaths) \(.modelId)"' "$TMP/good/transcript.json")"
assert_eq "session.json: nothing else changed" "$(jq -S 'del(.workspacePaths, .rootPaths)' "$TMP/good.raw/transcript.json")" \
  "$(jq -S 'del(.workspacePaths, .rootPaths)' "$TMP/good/transcript.json")"
check "$TMP/good"
assert_eq "and it passes its own check" "0:" "$RC:$OUT"

fi
if section tools "a tool call and a failed turn"; then
READ="$(jq -nc --arg p "$WORK/note.txt" '{id:"x",timestamp:"t",payload:{type:"tool_call",toolCallId:"call_1",toolName:"read_file",args:{path:$p},status:"pending",title:"Read File",responseMessageId:"r",_meta:{kiro:{agentMode:"vibe",toolOrigin:"default"}}}}')"
GAVE="$(jq -nc --arg c "<file name=\"$WORK/note.txt\">my private diary</file>" '{id:"x",timestamp:"t",payload:{type:"tool_result",toolCallId:"call_1",content:$c,success:true,status:"approved",title:"Read File",kind:"read",actionType:"read_files",_meta:{kiro:{agentMode:"vibe",toolOrigin:"default"}}}}')"
FAILED='{"id":"x","timestamp":"t","payload":{"type":"session_metadata","key":"displayError","value":{"message":"A network error occurred.","errorType":"ClientNetworkError","retryErrorType":"TRANSIENT"}}}'
USED='{"id":"x","timestamp":"t","payload":{"type":"usage_summary","promptTurnSummaries":[{"unit":"credit","usage":0.01,"usedTools":["read_file"]}],"status":"success"}}'
UNUSED='{"id":"x","timestamp":"t","payload":{"type":"usage_summary","promptTurnSummaries":[],"elapsedTime":5139,"status":"failed"}}'
recording tool "$READ"$'\n'"$GAVE"$'\n'"$FAILED"$'\n'"$USED"$'\n'"$UNUSED"
scrub tool
assert_eq "accepted" "0:" "$RC:$OUT"
kept() { jq -r --arg t "$1" 'select(.payload.type == $t) | '"$2" "$TMP/tool/transcript.jsonl"; }
assert_eq "the call keeps the tool and the file's name in the workspace" "read_file /workspace/note.txt" "$(kept tool_call '"\(.payload.toolName) \(.payload.args.path)"')"
assert_eq "what the tool gave back is gone, that it worked is not" "[tool output removed] true approved" "$(kept tool_result '"\(.payload.content) \(.payload.success) \(.payload.status)"')"
assert_eq "the error a user saw is kept" "ClientNetworkError" "$(kept session_metadata '.payload.value.errorType')"
assert_eq "the rows keep their byte length" "$(line_sizes "$TMP/tool.raw/transcript.jsonl")" "$(line_sizes "$TMP/tool/transcript.jsonl")"
recording tool-elsewhere "${READ/"$WORK"/$HOME}"
refused tool-elsewhere "a file outside the workspace in a call" "a home directory: $HOME"
recording tool-other '{"id":"x","timestamp":"t","payload":{"type":"tool_call","toolCallId":"c","toolName":"read_file","args":{"command":"env"}}}'
refused tool-other "an argument nobody has looked at" "field payload.args.command of a tool_call row"
recording tool-path "${READ/read_file/delete_file}"
refused tool-path "another tool with a known argument" 'value "delete_file" of payload.toolName'
recording error-id "${FAILED/occurred./occurred. (Request ID: 3f2a9c1e-aaaa-4bbb-8ccc-0123456789ab)}"
refused error-id "a request id in an error text" "of payload.value.message"

fi
if section unknown "what nobody has looked at is refused, and nothing is written"; then
recording new-type '{"id":"x","timestamp":"t","payload":{"type":"account_info","plan":"free"}}'
refused new-type "a row type" 'row type "account_info"'
recording new-field '{"id":"x","timestamp":"t","payload":{"type":"turn_start","executionId":"e","region":"eu"}}'
refused new-field "a field" "field payload.region of a turn_start row"
recording new-number '{"id":"x","timestamp":"t","payload":{"type":"turn_start","account":123456789012}}'
refused new-number "a number" "field payload.account of a turn_start row"
recording new-list '{"id":"x","timestamp":"t","payload":{"type":"turn_start","accounts":[]}}'
refused new-list "an empty list" "field payload.accounts of a turn_start row"
recording filled-list '{"id":"x","timestamp":"t","payload":{"type":"user","content":"ok","documents":[{"name":"client.pdf"}]}}'
refused filled-list "an entry in a list seen empty so far" "field payload.documents[].name of a user row"
recording broken-line '{"id":"x","timestamp"'
refused broken-line "a broken line" "is not JSON"
session session-field '.accountId = "123456789012"'
refused session-field "a field of session.json" "field accountId of session.json"
session session-empty '.trust = {"client-project": {}}'
refused session-empty "an empty object in session.json" "field trust.client-project of session.json"
session session-list '[]'
refused session-list "a session.json that is a list" "session.json is no JSON object"
recording session-broken; printf '{"id":' | tee "$TMP/session-broken/transcript.json" > "$TMP/session-broken.raw/transcript.json"
refused session-broken "a broken session.json" "session.json is no JSON object"

fi
if section personal "personal text in a field that is kept is refused"; then
session session-title '.title = "Write to someone@example.com"'
refused session-title "a mail address in the title of session.json" "a mail address"
recording mail '{"id":"x","timestamp":"t","payload":{"type":"assistant","content":"write to someone@example.com"}}'
refused mail "a mail address" "a mail address"
recording name "{\"id\":\"x\",\"timestamp\":\"t\",\"payload\":{\"type\":\"assistant\",\"content\":\"hello $ME, ok\"}}"
refused name "the user name" "still holds the user name"

recording elsewhere "{\"id\":\"x\",\"timestamp\":\"t\",\"payload\":{\"type\":\"assistant\",\"content\":\"see $HOME/clients/x.md\"}}"
refused elsewhere "a file outside the workspace" "a home directory: $HOME"
# A user name with a dot, which this host's may not have.
echo 'const os = require("os"); os.userInfo = () => ({ username: "first.last" }); require("module").syncBuiltinESMExports();' > "$TMP/dotted.cjs"
recording dotted '{"id":"x","timestamp":"t","payload":{"type":"assistant","content":"hello first.last."}}'
NODE_OPTIONS="--require=$TMP/dotted.cjs" refused dotted "a user name with a dot" "still holds the user name"

fi
if section grown "a row that would get longer is refused"; then
recording grown '{"id":"x","timestamp":"t","payload":{"type":"assistant","content":"see /w1/x"}}'
WORK_BEFORE="$WORK"; WORK=/w1
refused grown "a short workspace path" "grew by 7 bytes"
WORK="$WORK_BEFORE"

fi
if section run-cell "run-cell.sh cleans before it grades"; then
RUN_CELL="$DIR/../run-cell.sh"
BLOCK="$(sed -n '/^# BEGIN scrub_recording$/,/^# END scrub_recording$/p' "$RUN_CELL")"
assert_has "the block is there" 'node "$SCRUBBER"' "$BLOCK"
at() { grep -nF -- "$1" "$RUN_CELL" | head -n1 | cut -d: -f1; }
if (( $(at 'BEGIN scrub_recording') > $(at 'curate-lifecycle-fixture.sh"') && $(at 'END scrub_recording') < $(at 'replay_one "$STAGED_TRANSCRIPT"') )); then
  pass "after curation, before the replay"
else
  fail "after curation, before the replay" "curation $(at 'curate-lifecycle-fixture.sh"'), cleaning $(at 'BEGIN scrub_recording'), replay $(at 'replay_one "$STAGED_TRANSCRIPT"')"
fi
# rig <exit code of the cleaner> runs that block alone, with a cleaner that
# notes what it was called with.
rig() {
  local root="$TMP/rig$1"
  mkdir -p "$root/replaydata/agents/kiro-ide"
  printf 'console.log(process.argv.slice(2).join(" ")); process.exit(%s)\n' "$1" > "$root/replaydata/agents/kiro-ide/scrub-recording.mjs"
  OUT="$(REPO_ROOT="$root" STAGING=/staging FOLDER=cell ADAPTER="$2" bash -c 'write_error_manifest() { echo "manifest: $1"; }'$'\n'"$BLOCK"$'\n''echo "went on"' 2>&1)"; RC=$?
}
rig 0 kiro-ide
assert_eq "a clean recording goes on" "/staging/replaydata/agents/kiro-ide/scenarios/cell /staging/cwd|went on" "$(tr '\n' '|' <<< "$OUT" | sed 's/|$//')"
rig 1 kiro-ide
assert_eq "a refused one stops the run" 1 "$RC"
assert_has "a refused one is written down" "manifest: scrub_refused" "$OUT"
rig 1 other
assert_eq "a column without a cleaner is left alone" "went on" "$OUT"

fi
if section promote "promote-recording.sh asks again"; then
PROMOTE="$ROOT/tools/promote-recording.sh"
BLOCK="$(sed -n '/^# BEGIN scrub_check$/,/^# END scrub_check$/p' "$PROMOTE")"
assert_has "the block is there" 'node "$SCRUBBER" --check' "$BLOCK"
if (( $(grep -n 'BEGIN scrub_check' "$PROMOTE" | cut -d: -f1) < $(grep -n 'cp "$STAGED_DIR/' "$PROMOTE" | head -n1 | cut -d: -f1) )); then
  pass "before anything is copied"
else
  fail "before anything is copied" "the block comes after the first cp"
fi
promote() { # <agent> <staged dir>
  OUT="$(REPO_ROOT="$ROOT" AGENT="$1" STAGED_DIR="$2" bash -c "$BLOCK"$'\n''echo "went on"' 2>&1)"; RC=$?
}
recording staged
promote kiro-ide "$TMP/staged"
assert_eq "a raw recording is not promoted" 1 "$RC"
assert_has "a raw recording: says what is left" "still holds text that is to be removed" "$OUT"
scrub staged
promote kiro-ide "$TMP/staged"
assert_eq "a cleaned one is" "0:went on" "$RC:$OUT"
promote kiro-cli "$TMP/staged.raw"
assert_eq "a column without a cleaner is not asked" "0:went on" "$RC:$OUT"

fi
if section check "--check finds each kind of trace in a recording that has one"; then
plant() { # <label> <text for the reply> <want>
  recording planted; scrub planted
  printf '{"id":"x","timestamp":"t","payload":{"type":"assistant","content":"%s"}}\n' "$2" >> "$TMP/planted/transcript.jsonl"
  check "$TMP/planted"
  assert_eq "$1: red" 1 "$RC"
  assert_has "$1: named" "$3" "$OUT"
  rm -rf "$TMP/planted" "$TMP/planted.raw"
}
plant "a home directory" "see /Users/somebody/x" "a home directory: /Users/somebody"
plant "a temp directory" "see /private/tmp/x" "a temp directory of the host"
plant "a mail address" "someone@example.com" "a mail address"
plant "an account id" "arn:aws:codewhisperer:us-east-1:1:profile/X" "an AWS account or profile id"
recording traced; scrub traced
sed "s/00-0\{32\}-0\{16\}-00/$TRACE/" "$TMP/traced/transcript.jsonl" > "$TMP/t" && mv "$TMP/t" "$TMP/traced/transcript.jsonl"
check "$TMP/traced"
assert_has "a trace id put back: red" "still holds text that is to be removed" "$OUT"
recording rooted; scrub rooted; cp "$TMP/rooted/transcript.json" "$TMP/rooted.clean"
jq '.workspacePaths = ["/srv/client"]' "$TMP/rooted.clean" > "$TMP/rooted/transcript.json"
check "$TMP/rooted"
assert_has "another workspace put back into session.json: red" "transcript.json still holds text that is to be removed" "$OUT"
jq '.region = "eu"' "$TMP/rooted.clean" > "$TMP/rooted/transcript.json"
check "$TMP/rooted"
assert_has "an unknown field in session.json: red" "field region of session.json" "$OUT"
mkdir -p "$TMP/empty"; check "$TMP/empty"
assert_has "a directory without a transcript is no pass" "nothing was checked" "$OUT"

fi
if section committed "every committed kiro-ide recording"; then
n=0
for rec in "$COLUMN"/scenarios/*/recordings/*/; do
  [[ -d "$rec" ]] || continue
  n=$((n + 1))
  check "$rec"
  assert_eq "${rec#"$COLUMN"/scenarios/}" "0:" "$RC:$OUT"
done
if (( n > 0 )); then pass "$n looked at"; else fail "there is a recording to look at" "found none under $COLUMN/scenarios"; fi
fi

if (( SECTIONS_RUN == 0 )); then echo "kiro-ide-scrub_test: no section named '$ONLY'"; exit 1; fi
if (( fails > 0 )); then echo "kiro-ide-scrub_test: $fails FAILED"; exit 1; fi
echo "kiro-ide-scrub_test: ALL PASS"
