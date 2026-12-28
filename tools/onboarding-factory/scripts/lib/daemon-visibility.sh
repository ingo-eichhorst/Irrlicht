#!/usr/bin/env bash
# daemon-visibility.sh — what the recording runners see of their own daemon on
# every run (#2225), built on replaydata/_lib/drive/daemon.sh. Sourced by
# run-cell.sh (capture and discovery) and run-cell-multi.sh (capture only:
# the triage design names run-cell.sh alone for the discovery warning).
#
#   start_ui_capture / stop_ui_capture
#       The websocket stream a UI client received, one
#       {"recv_ms":<ms>,"frame":<frame>} line per frame, in
#       $STAGING/ui-updates.jsonl. Started once the daemon is up and BEFORE the
#       driver; start_ui_capture returns non-zero when the capture cannot open,
#       so the runner refuses before the driver has spent anything. Stopped just
#       before the daemon is, so the frames that trail the driver's return are
#       kept and no client is attached while the daemon shuts down.
#       ui-updates.jsonl is NOT on promote-recording.sh's populate_recording
#       allow-list: the stream carries every session the daemon sees, with home
#       paths, and the repo is public. daemon-visibility_test.sh pins that
#       absence.
#   start_discovery_watch / stop_discovery_watch
#       How long after the driver started the daemon first listed this run's
#       session, to within one poll (IRRLICHT_ONBOARD_DISCOVERY_POLL_S, default
#       0.5 s). Live, the session is recognised by the run's cwd or the
#       preferred id the rig hands the driver. A headless claudecode, codex or
#       pi driver.sh runs the agent in the rig's own cwd, and codex and pi
#       assign their own id, so stop_discovery_watch also looks up, among every
#       session the watch saw listed, the id and the transcript path the driver
#       reported. The id is enough for codex, whose daemon id is the thread id
#       its driver reports (read, not run live: codex sessionIDFromPath). pi's
#       is not: its driver reports the transcript header's bare uuid and the
#       daemon names the session <ts>_<uuid> after the file (the committed pi
#       recording 2026-08-22-14-14-18 holds both), so pi is found by the path —
#       the key run-cell.sh's RECORDED_SID lookup uses too. The snapshot's
#       transcript_path is the string the transcript_new event carries (read:
#       session_detector_activity.go records the event and
#       session_detector_new_session.go builds the session, both from one
#       ev.TranscriptPath).
#       A watch that never read a snapshot reports "unpolled", never
#       "not_seen": it could not look. Warns on stderr past
#       IRRLICHT_ONBOARD_DISCOVERY_WARN_S (default 10 — an estimate, not a
#       measurement: nothing in the rig recorded this figure before this file),
#       live when the session was recognised live, at the stop otherwise.
#   ui_capture_preflight
#       Refuses a host whose node cannot run the capture, before the runner
#       spawns a daemon or touches any agent config (daemon_capture_preflight).
#   visibility_manifest_json
#       {discovery_ms, discovery, ui_capture} for run-manifest.json.
#   stop_visibility_on_exit
#       For run_bundle_add_teardown (lib/run-bundle.sh): both runners register
#       it right after run_bundle_arm, before the daemon is spawned, so a
#       refused registration exits with nothing running (pinned by the order
#       section of daemon-visibility_test.sh), and the bundle's EXIT handler stops
#       whatever is still running BEFORE it drains the daemon, on the exits
#       that skip the runner's own stops (a signal, a dead stdout, a bare
#       exit). Without it the capture stayed attached through the shutdown and
#       logged a websocket error the run's own teardown caused (as run: the
#       bundle test's mock and deadpipe cases). After the runner's own stops it
#       does nothing.
#
# Neither background process touches the EXIT trap, which lib/run-bundle.sh
# owns. Each also ends itself when the runner's shell ($$) is gone: the
# capture also when the daemon closes the stream, the watch also when it finds
# the session.

# shellcheck source=../../../../replaydata/_lib/drive/daemon.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../../replaydata/_lib/drive" && pwd)/daemon.sh"

UI_CAPTURE_PID=""
UI_CAPTURE_STAGING=""
UI_CAPTURE_JSON='{"status":"not_started"}'
DISCOVERY_WATCH_PID=""
DISCOVERY_FILE=""
DISCOVERY_CWD=""
DISCOVERY_ID=""
DISCOVERY_WARN_S=10
DISCOVERY_POLL_S=0.5
DISCOVERY_JSON='{"status":"not_started"}'

# visibility_now_ms — the wall clock in milliseconds. bash 3.2, the stock macOS
# shell this rig runs under, has no millisecond clock, so this asks perl's
# Time::HiRes and falls back to whole seconds when perl is not there.
visibility_now_ms() {
  perl -MTime::HiRes=time -e 'printf("%d\n", time() * 1000)' 2>/dev/null ||
    echo "$(( $(date +%s) * 1000 ))"
}

# visibility_secs <ms> — "17.3"
visibility_secs() {
  printf '%d.%d' "$(( $1 / 1000 ))" "$(( ($1 % 1000) / 100 ))"
}

# visibility_cwd <dir> — <dir> with its parent resolved the way the kernel
# reports a process's cwd (symlinks resolved), so the daemon's cwd and ours
# compare equal. The directory itself may not exist yet: the driver creates it.
visibility_cwd() {
  local dir="$1" parent
  if parent="$(cd "$(dirname "$dir")" 2>/dev/null && pwd -P)"; then
    echo "$parent/$(basename "$dir")"
  else
    echo "$dir"
  fi
}

# ui_capture_preflight — whether this host's node can run the capture. Says
# what is missing and returns 1.
ui_capture_preflight() {
  daemon_capture_preflight
}

# start_ui_capture <bind-address> <staging> — call directly, never in $(…)
# (see daemon_capture_start). Returns non-zero, after saying why, when the
# capture did not open.
start_ui_capture() {
  local bind="$1" staging="$2" rc=0
  UI_CAPTURE_STAGING="$staging"
  daemon_capture_start "$bind" "$staging/ui-updates.jsonl" "$staging/ui-updates.ready" \
    "${UI_CAPTURE_READY_TIMEOUT_S:-10}" "$staging/ui-capture.log" || rc=$?
  if [[ $rc -ne 0 ]]; then
    UI_CAPTURE_JSON="$(jq -nc --argjson rc "$rc" '{status: "unready", start_rc: $rc}')"
    echo "ui capture: could not record the websocket stream of the daemon at ${bind:-<no address>} (rc=$rc) —" \
         "refusing before the driver runs. Its log: $staging/ui-capture.log" >&2
    return 1
  fi
  UI_CAPTURE_PID="$DAEMON_CAPTURE_PID"
  UI_CAPTURE_JSON='{"status":"running"}'
  echo "ui capture: recording the daemon's websocket stream to $staging/ui-updates.jsonl (pid $UI_CAPTURE_PID)"
}

# stop_ui_capture — stop the capture and grade what it wrote into
# UI_CAPTURE_JSON. Never fails the run: a short or unstamped capture is
# reported, loudly, in the manifest and on stderr. Does nothing unless a
# capture is running, so a write_error_manifest may call it ahead of the
# runner's own stop.
stop_ui_capture() {
  local file rc=0 status frames=0 stamped=0
  [[ -n "$UI_CAPTURE_PID" ]] || return 0
  file="$UI_CAPTURE_STAGING/ui-updates.jsonl"
  daemon_capture_stop "$UI_CAPTURE_PID" || rc=$?
  UI_CAPTURE_PID=""
  case "$rc" in
    0) status="stopped" ;;
    1) status="ended_early" ;;
    *) status="killed" ;;
  esac
  if [[ -f "$file" ]]; then
    frames="$(wc -l < "$file" | tr -d ' ')"
    stamped="$(jq -nR '[inputs | fromjson? | select(type == "object" and (.recv_ms | type) == "number")] | length' "$file" 2>/dev/null)" ||
      stamped="null"
  fi
  UI_CAPTURE_JSON="$(jq -nc --arg status "$status" --argjson frames "$frames" --argjson stamped "$stamped" \
    '{file: "ui-updates.jsonl", status: $status, frames: $frames, stamped: $stamped}')"
  echo "ui capture: $frames frame(s), $stamped stamped ($status)"
  if [[ "$status" == "ended_early" ]]; then
    echo "WARNING: the websocket capture had already ended before teardown — the daemon closed the stream or the" \
         "capture died, so ui-updates.jsonl stops early. Its log: $UI_CAPTURE_STAGING/ui-capture.log" >&2
  fi
  if [[ "$stamped" != "$frames" ]]; then
    echo "WARNING: $frames line(s) in ui-updates.jsonl but $stamped carry a numeric recv_ms" >&2
  fi
  if [[ "$frames" == "0" ]]; then
    echo "WARNING: the websocket capture received no frame at all during this run" >&2
  fi
  return 0
}

# discovery_scan <daemon-url> <cwd> <session-id> — one snapshot read. Prints
# one "<kind>\t<session_id>\t<adapter>\t<transcript_path>" line per finding,
# "-" standing for an empty adapter or path (a tab-split read would otherwise
# merge the empty field into the next):
#   session     the first real session that is this run's: its id is
#               <session-id>, or its cwd is <cwd>, a slot cwd beside it (<cwd>-2,
#               the shape the slot model's alloc_slot callers use) or a
#               directory under it
#   presession  the first placeholder under <cwd>
#   listed      every real session in the snapshot, this run's or not, so the
#               id or transcript path a driver reports afterwards can be
#               looked up
# A placeholder is a proc-<PID> row with no transcript_path: what the process
# scanner lists before any transcript exists. A proc- row WITH one is real:
# aider keeps its proc- id once the scanner finds its transcript in the cwd
# (processlifecycle's checkTranscriptFile, which only a FilesUnderCWD adapter —
# aider alone, by grep — turns on); its committed 1-1_session-start
# events.jsonl names only proc-76921, and the fifth of its eight events
# carries the transcript_path. An empty <cwd> matches no cwd and an empty
# <session-id> no id. Returns 2 or 3 the way daemon_sessions_snapshot does.
discovery_scan() {
  local url="$1" cwd="$2" id="$3" response
  response="$(daemon_sessions_snapshot "$url" "$url" discovery_scan)" || return $?
  jq -r --arg p "$cwd" --arg id "$id" '
    def under: $p != "" and (.cwd? | type) == "string"
      and (.cwd as $c | $c == $p or ($c | startswith($p + "/")) or ($c | startswith($p + "-")));
    def placeholder: (.session_id | startswith("proc-")) and ((.transcript_path? // "") == "");
    def dash: if . == null or . == "" then "-" else tostring end;
    def cols: "\(.session_id)\t\(.adapter | dash)\t\(.transcript_path? | dash)";
    [.. | objects | select((.session_id? | type) == "string")] as $rows
    | ($rows | map(select(placeholder | not))) as $real
    | first($real[] | select(($id != "" and .session_id == $id) or under) | "session\t\(cols)"),
      first($rows[] | select(placeholder and under) | "presession\t\(cols)"),
      ($real[] | "listed\t\(cols)")' <<<"$response"
}

# discovery_watch <url> <start-ms> — the background half of
# start_discovery_watch; it reads the DISCOVERY_* values that set up. Appends
# one tab-separated "<kind> <id> <adapter> <ms> <transcript_path>" row to
# DISCOVERY_FILE per answered poll ("poll - - <ms> -", written before the
# poll's findings) and per finding: presession (once), listed (each id once,
# and again when it turns up with a transcript path not seen for it before:
# the snapshot omits an empty one), session, and "unreadable - - <ms> -" for a
# poll the daemon did not answer. It stops at the first session recognised as
# this run's, or when the runner's shell is gone ($$, which a background
# subshell still reports as its parent's).
discovery_watch() {
  local url="$1" start_ms="$2" owner="$$" warn_s="$DISCOVERY_WARN_S" poll="$DISCOVERY_POLL_S"
  local scan kind sid adapter path ms seen_pre=0 listed=$'\n' note_at=$(( SECONDS + DISCOVERY_WARN_S ))
  set +e
  while kill -0 "$owner" 2>/dev/null; do
    if scan="$(discovery_scan "$url" "$DISCOVERY_CWD" "$DISCOVERY_ID" 2>/dev/null)"; then
      ms=$(( $(visibility_now_ms) - start_ms ))
      printf 'poll\t-\t-\t%s\t-\n' "$ms" >> "$DISCOVERY_FILE"
      while IFS=$'\t' read -r kind sid adapter path; do
        case "$kind" in
          session) ;;
          presession) (( seen_pre == 0 )) || continue; seen_pre=1 ;;
          listed)
            [[ "$listed" != *$'\n'"$sid"$'\t'"$path"$'\n'* ]] || continue
            listed="$listed$sid"$'\t'"$path"$'\n'
            ;;
          *) continue ;;
        esac
        printf '%s\t%s\t%s\t%s\t%s\n' "$kind" "$sid" "$adapter" "$ms" "$path" >> "$DISCOVERY_FILE"
        [[ "$kind" == session ]] || continue
        if (( ms > warn_s * 1000 )); then
          echo "WARNING: discovery took $(visibility_secs "$ms")s, expected <${warn_s}s — session $sid ($adapter)" >&2
        fi
        return 0
      done <<<"$scan"
    else
      printf 'unreadable\t-\t-\t%s\t-\n' "$(( $(visibility_now_ms) - start_ms ))" >> "$DISCOVERY_FILE"
    fi
    if (( note_at > 0 && SECONDS >= note_at )); then
      note_at=0
      # Only what was checked: a headless driver's own id or transcript path
      # is known when it returns, and stop_discovery_watch looks it up then.
      echo "discovery: after ${warn_s}s no listed session is under ${DISCOVERY_CWD:-<no cwd>} or has id" \
           "${DISCOVERY_ID:-<no preferred id>} — still polling; a session the driver names only when it returns is looked up then" >&2
    fi
    sleep "$poll"
  done
  return 0
}

# start_discovery_watch <bind-address> <staging> <cwd> [<preferred-id>] — start
# timing, now, how long the daemon takes to list this run's session: one under
# <cwd>, or one whose id is <preferred-id>. Call it directly, immediately before
# the driver starts. It never fails the run.
start_discovery_watch() {
  local bind="$1" staging="$2" cwd="" id="${4:-}" url warn_s="${IRRLICHT_ONBOARD_DISCOVERY_WARN_S:-10}"
  local poll="${IRRLICHT_ONBOARD_DISCOVERY_POLL_S:-0.5}" poll_re='^[0-9]+(\.[0-9]+)?$'
  [[ -z "$3" ]] || cwd="$(visibility_cwd "$3")"
  if [[ ! "$warn_s" =~ ^[0-9]+$ ]]; then
    echo "discovery: IRRLICHT_ONBOARD_DISCOVERY_WARN_S must be whole seconds, got '$warn_s' — using 10" >&2
    warn_s=10
  fi
  # `sleep` fails at once on a non-number or a negative value and returns at
  # once for 0, so an unchecked value polls the daemon back to back for the
  # whole drive. A positive decimal has a non-zero digit.
  if [[ ! "$poll" =~ $poll_re || ! "$poll" =~ [1-9] ]]; then
    echo "discovery: IRRLICHT_ONBOARD_DISCOVERY_POLL_S must be a positive number of seconds, got '$poll' — using 0.5" >&2
    poll=0.5
  fi
  DISCOVERY_CWD="$cwd"
  DISCOVERY_ID="$id"
  DISCOVERY_WARN_S="$warn_s"
  DISCOVERY_POLL_S="$poll"
  if ! url="$(daemon_url "$bind" discovery)"; then
    DISCOVERY_JSON="$(jq -nc --arg cwd "$cwd" --argjson warn_s "$warn_s" \
      '{status: "no_address", discovery_ms: null, warn_s: $warn_s, cwd: $cwd}')"
    return 0
  fi
  DISCOVERY_FILE="$staging/discovery.tsv"
  : > "$DISCOVERY_FILE"
  DISCOVERY_JSON='{"status":"running"}'
  discovery_watch "$url" "$(visibility_now_ms)" &
  DISCOVERY_WATCH_PID=$!
}

# stop_discovery_watch [<actual-id> [<transcript-path>]] — stop the watch and
# fold what it found into DISCOVERY_JSON. status is "seen" (discovery_ms is a
# number), "not_seen" (the watch read at least one snapshot and none listed
# the session; discovery_ms is null) or "unpolled" (it never read a snapshot,
# so it cannot say; discovery_ms is null). polls counts the snapshots it read.
# matched_by says how the session was recognised: "live" (its cwd or the
# preferred id, while the driver ran), or, looked up afterwards among the
# sessions the watch saw listed, "actual_id" (<actual-id>, the id the driver
# reported) or "transcript_path" (<transcript-path>, the transcript the driver
# reported; the session's discovery_ms is still the first time its id was
# listed). Does nothing unless a watch was started, so a write_error_manifest
# may call it ahead of the runner's own stop.
stop_discovery_watch() {
  local actual="${1:-}" transcript="${2:-}" status ms sid by unread how
  [[ -n "$DISCOVERY_FILE" ]] || return 0
  if [[ -n "$DISCOVERY_WATCH_PID" ]]; then
    kill "$DISCOVERY_WATCH_PID" 2>/dev/null || true
    wait "$DISCOVERY_WATCH_PID" 2>/dev/null || true
    DISCOVERY_WATCH_PID=""
  fi
  DISCOVERY_JSON="$(jq -nRc --arg cwd "$DISCOVERY_CWD" --arg id "$DISCOVERY_ID" --arg actual "$actual" \
      --arg transcript "$transcript" --argjson warn_s "$DISCOVERY_WARN_S" '
    def orNull: if . == "" or . == "-" then null else . end;
    [inputs | split("\t") | {kind: .[0], session_id: .[1], adapter: (.[2] // "" | orNull),
       ms: (.[3] | tonumber? // null), transcript_path: (.[4] // "" | orNull)}] as $rows
    | [$rows[] | select(.kind == "listed")] as $listed
    | (first($rows[] | select(.kind == "session") | . + {by: "live"})
       // first($listed[] | select($actual != "" and .session_id == $actual) | . + {by: "actual_id"})
       // first($listed[] | select($transcript != "" and .transcript_path == $transcript) | .session_id as $sid
            | first($listed[] | select(.session_id == $sid)) + {by: "transcript_path"})
       // null) as $s
    | (first($rows[] | select(.kind == "presession")) // null) as $p
    | ([$rows[] | select(.kind == "poll")] | length) as $polls
    | {status: (if $s then "seen" elif $polls > 0 then "not_seen" else "unpolled" end),
       discovery_ms: $s.ms, session_id: $s.session_id, adapter: $s.adapter, matched_by: $s.by,
       presession_ms: $p.ms,
       polls: $polls,
       unreadable_polls: ([$rows[] | select(.kind == "unreadable")] | length),
       warn_s: $warn_s, cwd: ($cwd | orNull), preferred_id: ($id | orNull), actual_id: ($actual | orNull),
       actual_transcript_path: ($transcript | orNull)}' \
      "$DISCOVERY_FILE")" ||
    DISCOVERY_JSON="$(jq -nc --arg cwd "$DISCOVERY_CWD" '{status: "unreadable_record", discovery_ms: null, cwd: $cwd}')"
  DISCOVERY_FILE=""
  IFS=$'\t' read -r status ms sid by unread \
    < <(jq -r '[.status, .discovery_ms, .session_id, .matched_by, .unreadable_polls] | map(tostring) | @tsv' <<<"$DISCOVERY_JSON")
  case "$status" in
    seen) ;;
    unpolled)
      echo "discovery: the watch never read a session snapshot from the daemon ($unread unanswered poll(s)) — it cannot" \
           "say whether this run's session was listed; discovery_ms is null" >&2
      return 0
      ;;
    not_seen)
      echo "discovery: the daemon never listed this run's session while the driver ran (cwd ${DISCOVERY_CWD:-none}," \
           "preferred id ${DISCOVERY_ID:-none}, reported id ${actual:-none}, reported transcript ${transcript:-none})" \
           "— discovery_ms is null" >&2
      return 0
      ;;
    *)
      echo "discovery: could not read the watch's own record ($status) — discovery_ms is null" >&2
      return 0
      ;;
  esac
  if [[ "$by" == "live" ]]; then
    echo "discovery: $(visibility_secs "$ms")s — session $sid, matched live by the run's cwd or preferred id"
    return 0
  fi
  how="id"
  [[ "$by" != "transcript_path" ]] || how="transcript path"
  echo "discovery: $(visibility_secs "$ms")s — session $sid, listed then and matched after the run by the $how its driver reported"
  if (( ms > DISCOVERY_WARN_S * 1000 )); then
    echo "WARNING: discovery took $(visibility_secs "$ms")s, expected <${DISCOVERY_WARN_S}s — session $sid, found after the run by the $how its driver reported" >&2
  fi
  return 0
}

# stop_visibility_on_exit — see the header. Each stop is a no-op once it has
# run (stop_discovery_watch clears DISCOVERY_FILE, stop_ui_capture clears
# UI_CAPTURE_PID), so after the runner's own stops this does nothing; the
# exit-stop section of daemon-visibility_test.sh holds that. Everything the
# stops print goes to stdout, which the handler points at exit-handler.log:
# its stderr is still the caller's, and under bash 3.2 a write to a dead
# stderr stays buffered and lands in the handler's next file write,
# daemon.shutdown (review of 08f01378d, as run). Returns 0 whatever a stop
# says, since the handler counts a teardown's status against the run, and each
# stop reports its own trouble.
stop_visibility_on_exit() {
  {
    stop_discovery_watch "${ACTUAL_UUID:-}" "${TRANSCRIPT:-}"
    stop_ui_capture
  } 2>&1
  return 0
}

# visibility_manifest_json — the run-manifest.json fragment. A part that was
# never started, or is still running (an exit before the stop), is left out
# rather than reported with a value nobody measured.
visibility_manifest_json() {
  jq -nc --argjson d "$DISCOVERY_JSON" --argjson u "$UI_CAPTURE_JSON" '
    (if ($d.status == "not_started" or $d.status == "running") then {}
     else {discovery_ms: $d.discovery_ms, discovery: $d} end)
    + (if ($u.status == "not_started" or $u.status == "running") then {} else {ui_capture: $u} end)'
}
