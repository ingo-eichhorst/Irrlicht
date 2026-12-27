#!/usr/bin/env bash
# kiro-ide-driver-mutations_test.sh — committed mutation fixture for the
# kiro-ide column's own files (#2192). Each row takes one guard away and requires
# the test that watches it to go red with the named message. In order:
#
#   driver-interactive.sh   what it refuses before the start, while Kiro starts
#                           and in a turn; what it hands the app; that it ends
#                           its own instance, always, and no other one
#   chat.mjs                the cheapest readable price, a choice that took, a
#                           prompt that arrived and was sent, its own time limit
#   scrub-recording.mjs     unknown types and fields, row length, host traces,
#                           personal words, all-or-nothing writing, --check
#
# The shared scripts' rows are in kiro-ide-rig-mutations_test.sh, so that a
# change to one of those does not run this suite.

set -uo pipefail

# shellcheck disable=SC2034  # read by the file sourced below
NAME="kiro-ide-driver-mutations"
# shellcheck source=kiro-ide-mutations.sh
source "$(cd "$(dirname "$0")" && pwd)/kiro-ide-mutations.sh"

DRIVER="replaydata/agents/kiro-ide/driver-interactive.sh"
CHAT="replaydata/agents/kiro-ide/chat.mjs"
SCRUB="replaydata/agents/kiro-ide/scrub-recording.mjs"
DRIVER_TEST="$SCRIPTS/lib/kiro-ide-driver_test.sh"

# A driver or chat row runs one section of the driver test, so it costs seconds.
# The 25 s of watchdog are for the rows that take a time limit away.
driver_red() { # <label> <section> <anchor> <replacement> <want>
  assert_red "driver: $1" "$DRIVER" "$3" "$4" "FAIL: $5" "KIRO_IDE_DRIVER_TEST_WATCHDOG_S=25 KIRO_IDE_DRIVER_TEST_ONLY=$2 bash $DRIVER_TEST"
}
chat_red() { # same arguments
  assert_red "chat: $1" "$CHAT" "$3" "$4" "FAIL: $5" "KIRO_IDE_DRIVER_TEST_WATCHDOG_S=25 KIRO_IDE_DRIVER_TEST_ONLY=$2 bash $DRIVER_TEST"
}
scrub_red() { # <label> <section> <anchor> <replacement> <want>
  assert_red "scrub: $1" "$SCRUB" "$3" "$4" "FAIL: $5" "KIRO_IDE_SCRUB_TEST_ONLY=$2 bash $SCRUB_TEST"
}

# A section name the driver test does not have must fail it without a FAIL: line,
# so a typo below reads as "could not run" and never as proof.
out="$(cd "$REPO_ROOT" && KIRO_IDE_DRIVER_TEST_ONLY=no-such-section bash "$DRIVER_TEST" 2>&1)"; rc=$?
if [[ $rc -ne 0 && "$out" == *"no section named 'no-such-section'"* && "$out" != *"FAIL:"* ]]; then
  echo "ok  the driver test refuses an unknown section"
else
  bad "section filter" "the driver test accepted a section it does not have (rc $rc)" "$out"
fi

# ── the driver: before the start ─────────────────────────────────────────────
driver_red "no KIRO_HOME accepted" preconditions \
  '[[ -n "${KIRO_HOME:-}" ]] ||' 'true ||' \
  "no KIRO_HOME: says why"
driver_red "the real ~/.kiro accepted" preconditions \
  'if [[ "$KIRO_HOME" -ef "$HOME/.kiro" ]]; then' 'if false; then' \
  "the operator's own store: says why"
driver_red "a node without a WebSocket accepted" preconditions \
  'typeof WebSocket === "function" ? 0 : 1' '0' \
  "a node without a WebSocket: says why"
driver_red "a missing kiro command not named" preconditions \
  '[[ -n "$LAUNCHER" ]] ||' 'true ||' \
  "no kiro command: says why"
driver_red "any program called kiro accepted" preconditions \
  '[[ "$LAUNCHER_REAL" == */Kiro.app/Contents/* ]] ||' 'true ||' \
  "a kiro that is no app: says why"
driver_red "an app without its program started" preconditions \
  '[[ -x "$APP_BIN" ]] ||' 'true ||' \
  "an app without its program: says why"

# ── the driver: what the app gets ────────────────────────────────────────────
driver_red "the caller's environment handed on" ok \
  '  env -i "${env_args[@]}" "$APP_BIN"' '  env "${env_args[@]}" "$APP_BIN"' \
  "the app got no token, no API key, no Electron switch"
driver_red "the login shell's environment fetched" ok \
  '  local v env_args=(VSCODE_CLI=1)' '  local v env_args=(NO_CLI=1)' \
  "the app does not fetch the login shell's environment"
driver_red "the operator's recently-opened list" ok \
  $'    --shared-data-dir="$APP_DATA/shared" \\\n' '' \
  "the recently-opened list is the run's own"
driver_red "the operator's extensions" ok \
  $'    --extensions-dir="$APP_DATA/extensions" \\\n' '' \
  "the extensions are the run's own"
driver_red "an app that may update itself" ok \
  ' --disable-updates \' ' \' \
  "the app may not update itself"

# ── the driver: while Kiro starts ────────────────────────────────────────────
driver_red "an app that ended is waited for" start \
  $'    kill -0 "$APP_PID" 2>/dev/null ||\n      refuse' $'    true ||\n      refuse' \
  "the app ends at once: says why"
driver_red "a wait longer than the run" start \
  '  (( end < DEADLINE )) || end="$DEADLINE"' '  true' \
  "the run's own deadline ends a longer wait: exit code"
driver_red "a port file taken for a port that answers" start \
  '  curl -fsS --max-time 2 "http://127.0.0.1:$PORT/json/version" >/dev/null 2>&1' '  true' \
  "a port that does not answer: says why"
driver_red "a panel without an editor accepted" start \
  'chat_is_there() { [[ "$(chat_state)" =~ ^(ready|no-model-menu)$ ]]; }' 'chat_is_there() { true; }' \
  "no chat editor: says why"
driver_red "a signed-out app accepted" start \
  'model_menu_is_there() { [[ "$(chat_state)" == "ready" ]]; }' 'model_menu_is_there() { true; }' \
  "signed out: says why"

# ── the driver: a turn ───────────────────────────────────────────────────────
driver_red "one finished turn enough for two prompts" ok \
  '>= SENT )) && break' '>= 1 )) && break' \
  "both turns ended before the app was"
driver_red "a turn waited for without end" turn \
  '    if (( $(now) >= DEADLINE )); then' '    if false; then' \
  "a turn that never ends: exit code"
driver_red "a broken-off turn taken for an answer" turn \
  '  if [[ "$last" != "end_turn" ]]; then' '  if false; then' \
  "a turn that ended without an answer: exit code"
driver_red "one of two new sessions taken" turn \
  $'  [[ "$new" != *$\'\\n\'* ]] ||' '  true ||' \
  "two new sessions: says why"
driver_red "a wait before any prompt" script \
  '  if (( SENT == 0 )); then' '  if false; then' \
  "a wait before any prompt: says why"
driver_red "a run without a session" script \
  'if [[ -z "$TRANSCRIPT" && "$EXIT_REASON" == "ok" ]]; then' 'if false; then' \
  "a run without a session: exit code"
driver_red "an unknown step passed over" script \
  'fault "unknown step type: $type"; break ;;' ': ;;' \
  "an unknown step: says why"

# ── the driver: it ends its own app, and no other ────────────────────────────
driver_red "a refused run leaves the app" start \
  $'  echo "$EXIT_REASON" > "$STAGING/driver.exit-reason"\n  stop_app || true' $'  echo "$EXIT_REASON" > "$STAGING/driver.exit-reason"' \
  "signed out: the app and its helpers are gone"
driver_red "an app without a noted pid left running" signals \
  $'  [[ -n "$APP_DATA" ]] || return 0\n  local n=0' $'  [[ -n "$APP_PID" ]] || return 0\n  local n=0' \
  "TERM right after the fork: the app is gone"
driver_red "TERM without its trap" signals \
  $'trap \'EXIT_REASON="nonzero(143)"; exit 143\' TERM' ':' \
  "TERM: exit reason"
driver_red "INT without its trap" signals \
  $'trap \'EXIT_REASON="nonzero(130)"; exit 130\' INT' ':' \
  "INT: exit reason"
driver_red "an app that ignores TERM left running" quit \
  '    signal_own KILL' '    :' \
  "it ignores TERM: the app and its helpers are gone"
# Processes picked by their program instead of by their directory. The program
# here is node running the stand-in, anchored to the start of the command line.
# A looser pattern ends whatever merely mentions it: the first form of this row
# matched the text in mutate.sh's own arguments and killed it. One that named
# Kiro, or any user-data-dir, would end the operator's own.
driver_red "processes picked by program" foreign \
  'index($0 " ", "--user-data-dir=" ENVIRON["APP_DATA"] " ")' '$0 ~ /^ *[0-9]+ [^ ]*node [^ ]*stand-in.mjs /' \
  "it and both its helpers still run after every case"

# ── chat.mjs ─────────────────────────────────────────────────────────────────
chat_red "an unreadable price taken for one" model \
  'm.id && m.name && factor !== undefined ?' 'm.id && m.name ?' \
  "a menu without prices: exit code"
chat_red "the dearest model" ok \
  '(b.factor < a.factor ? b : a)' '(b.factor > a.factor ? b : a)' \
  "the cheapest model was taken"
chat_red "a choice that did not take" model \
  '  if (!chosen) {' '  if (false) {' \
  "a choice that does not take: exit code"
chat_red "a prompt cut short is sent" turn \
  '  if (!(await until(2000, async () => (await editorText()) === text))) {' '  if (false) {' \
  "a prompt that arrives cut short: exit code"
chat_red "an Enter without effect" turn \
  '  if (!(await until(3000, async () => (await editorText()) !== text))) {' '  if (false) {' \
  "a prompt that is not sent: says why"
chat_red "no time limit" start \
  '}, CALL_LIMIT_MS).unref();' '}, 10_000_000).unref();' \
  "a page list that never comes: exit code"

# ── scrub-recording.mjs ──────────────────────────────────────────────────────
scrub_red "the system prompt kept" clean \
  '    "payload.content": "[vendor system prompt removed]",' '    "payload.content": KEEP,' \
  "gone: System Prompt"
scrub_red "the session context kept" clean \
  '  agent_note: { "payload.content": "[session context removed]" },' '  agent_note: { "payload.content": KEEP },' \
  "gone: session_context"
scrub_red "the trace id kept" clean \
  '    "payload._meta.traceparent": ZERO_TRACE,' '    "payload._meta.traceparent": KEEP,' \
  "gone: 00-0af7651916cd43dd8448eb211c80319c"
scrub_red "the request ids kept" clean \
  '    "payload.requestIds[]": ZERO_UUID,' '    "payload.requestIds[]": KEEP,' \
  "gone: 7b1f6cf4"
scrub_red "rows not filled up" clean \
  'return clean + " ".repeat(Math.max(spare, 0));' 'return clean;' \
  "every row keeps its byte length"
scrub_red "an unknown row type passed on" unknown \
  'return [notListed(`row type "${type}"`)];' 'return [];' \
  "a row type: refused"
scrub_red "an unknown field passed on" unknown \
  'unknown.push(`field ${at} of ${where}`);' '{}' \
  "a number: refused"
scrub_red "a refused recording written all the same" unknown \
  '  if (problems.length === 0) cleaned.forEach' '  cleaned.forEach' \
  "a row type: the files are as they were"
scrub_red "a mail address passed on" personal \
  ', ...hostTraces(name, after));' ');' \
  "a mail address: refused"
scrub_red "the user name passed on" personal \
  '      if (holdsWord(after, word))' '      if (false)' \
  "the user name: refused"
scrub_red "a name with a dot never found" personal \
  '  return new RegExp(' '  if (word.includes(".")) return false;
  return new RegExp(' \
  "a user name with a dot: refused"
scrub_red "a home path outside the workspace passed on" personal \
  '  const pairs = [[process.env.KIRO_HOME, "/kiro-home"], [workspace, "/workspace"]]' '  const pairs = [[process.env.KIRO_HOME, "/kiro-home"], [workspace, "/workspace"], [process.env.HOME, "/h"]]' \
  "a file outside the workspace: refused"
scrub_red "a row that grew" grown \
  '    if (spare < 0) problems.add' '    if (false) problems.add' \
  "a short workspace path: says what"
scrub_red "--check blind for a home directory" check \
  '  ["a home directory", /\/(?:Users|home)\/[^/"\s]+/],' '' \
  "a home directory: red"
scrub_red "--check blind for a temp directory" check \
  '  ["a temp directory of the host", /\/(?:private|tmp|var\/folders)\//],' '' \
  "a temp directory: red"
scrub_red "--check blind for an account id" check \
  '  ["an AWS account or profile id", /\barn:aws/],' '' \
  "an account id: red"
scrub_red "--check blind for text to remove" check \
  'after === text ? []' 'true ? []' \
  "a trace id put back: red"
scrub_red "an unknown empty list passed on" unknown \
  ' && Object.keys(value).length > 0;' ';' \
  "an empty list: refused"
scrub_red "a session.json that is a list passed on" unknown \
  ' || Array.isArray(doc)) return' ') return' \
  "a session.json that is a list: refused"
scrub_red "session.json passed on unseen" unknown \
  ', "transcript.json": cleanSession };' ' };' \
  "a field of session.json: refused"
scrub_red "the workspace of session.json kept" check \
  '"workspacePaths[]": "/workspace"' '"workspacePaths[]": KEEP' \
  "another workspace put back into session.json: red"
scrub_red "a broken session.json passed on" unknown \
  'problems: ["session.json is no JSON object"] };' 'problems: [] };' \
  "a broken session.json: refused"
scrub_red "--check of nothing passes" check \
  $'  const files = recordingFiles(dir);\n  if (!files.includes("transcript.jsonl")) return [`${dir} has no transcript.jsonl: nothing was checked`];' '  const files = recordingFiles(dir);' \
  "a directory without a transcript is no pass"

finish
