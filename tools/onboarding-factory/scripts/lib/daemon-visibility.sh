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
#       How long after the driver started the daemon first listed a real
#       session under the run's cwd, to within one 0.5 s poll. Warns live, on
#       stderr, past IRRLICHT_ONBOARD_DISCOVERY_WARN_S (default 10 — an
#       estimate, not a measurement: nothing in the rig recorded this figure
#       before this file).
#   visibility_manifest_json
#       {discovery_ms, discovery, ui_capture} for run-manifest.json.
#
# Neither background process touches the EXIT trap: start_recipe_mock refuses
# an EXIT trap it does not recognise, and #2223 rewrites that composition. Each
# ends itself instead. The capture script exits when its parent shell is gone
# or the daemon closes the stream. The watch exits when it finds the session or
# its owner shell is gone.

# shellcheck source=../../../../replaydata/_lib/drive/daemon.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../../replaydata/_lib/drive" && pwd)/daemon.sh"

UI_CAPTURE_PID=""
UI_CAPTURE_STAGING=""
UI_CAPTURE_JSON='{"status":"not_started"}'
DISCOVERY_WATCH_PID=""
DISCOVERY_FILE=""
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
# reported, loudly, in the manifest and on stderr.
stop_ui_capture() {
  local file rc=0 status frames=0 stamped=0
  [[ -n "$UI_CAPTURE_STAGING" ]] || return 0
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

# discovery_watch <url> <bind> <cwd> <start-ms> <warn-s> <out> <owner-pid> —
# the background half of start_discovery_watch. Appends one tab-separated row
# per finding to <out>: "presession|session <id> <adapter> <ms>", and
# "unreadable - - <ms>" for a poll the daemon did not answer. It stops at the
# first real session, or when <owner-pid> is gone.
discovery_watch() {
  local url="$1" bind="$2" cwd="$3" start_ms="$4" warn_s="$5" out="$6" owner="$7"
  local scan kind sid adapter ms seen_pre=0 noted=0
  set +e
  while kill -0 "$owner" 2>/dev/null; do
    if scan="$(daemon_discovery_scan "$url" "$bind" "$cwd" 2>/dev/null)"; then
      while IFS=$'\t' read -r kind sid adapter; do
        ms=$(( $(visibility_now_ms) - start_ms ))
        if [[ "$kind" == "presession" && $seen_pre -eq 0 ]]; then
          seen_pre=1
          printf 'presession\t%s\t%s\t%s\n' "$sid" "$adapter" "$ms" >> "$out"
        elif [[ "$kind" == "session" ]]; then
          printf 'session\t%s\t%s\t%s\n' "$sid" "$adapter" "$ms" >> "$out"
          if (( ms > warn_s * 1000 )); then
            echo "WARNING: discovery took $(visibility_secs "$ms")s, expected <${warn_s}s — session $sid ($adapter) under $cwd" >&2
          fi
          return 0
        fi
      done <<<"$scan"
    else
      printf 'unreadable\t-\t-\t%s\n' "$(( $(visibility_now_ms) - start_ms ))" >> "$out"
    fi
    if (( noted == 0 && $(visibility_now_ms) - start_ms > warn_s * 1000 )); then
      noted=1
      echo "discovery: no session under $cwd is listed after ${warn_s}s — still polling" >&2
    fi
    sleep 0.5
  done
  return 0
}

# start_discovery_watch <bind-address> <staging> <cwd> — start timing, now, how
# long the daemon takes to list a real session under <cwd>. Call it directly,
# immediately before the driver starts. It never fails the run.
start_discovery_watch() {
  local bind="$1" staging="$2" cwd url warn_s="${IRRLICHT_ONBOARD_DISCOVERY_WARN_S:-10}"
  cwd="$(visibility_cwd "$3")"
  if [[ ! "$warn_s" =~ ^[0-9]+$ ]]; then
    echo "discovery: IRRLICHT_ONBOARD_DISCOVERY_WARN_S must be whole seconds, got '$warn_s' — using 10" >&2
    warn_s=10
  fi
  DISCOVERY_FILE="$staging/discovery.tsv"
  DISCOVERY_CWD="$cwd"
  DISCOVERY_WARN_S="$warn_s"
  : > "$DISCOVERY_FILE"
  if ! url="$(daemon_url "$bind" discovery)"; then
    DISCOVERY_JSON="$(jq -nc --arg cwd "$cwd" --argjson warn_s "$warn_s" \
      '{status: "no_address", discovery_ms: null, warn_s: $warn_s, cwd: $cwd}')"
    DISCOVERY_FILE=""
    return 0
  fi
  DISCOVERY_JSON='{"status":"running"}'
  discovery_watch "$url" "$bind" "$cwd" "$(visibility_now_ms)" "$warn_s" "$DISCOVERY_FILE" "$$" &
  DISCOVERY_WATCH_PID=$!
}

# stop_discovery_watch — stop the watch and fold what it found into
# DISCOVERY_JSON. status is "seen" (discovery_ms is a number) or "not_seen"
# (discovery_ms is null — the session never appeared under the cwd, or the
# adapter's rows carry no cwd at all).
stop_discovery_watch() {
  [[ -n "$DISCOVERY_FILE" ]] || return 0
  if [[ -n "$DISCOVERY_WATCH_PID" ]]; then
    kill "$DISCOVERY_WATCH_PID" 2>/dev/null || true
    wait "$DISCOVERY_WATCH_PID" 2>/dev/null || true
    DISCOVERY_WATCH_PID=""
  fi
  DISCOVERY_JSON="$(jq -nRc --arg cwd "$DISCOVERY_CWD" --argjson warn_s "$DISCOVERY_WARN_S" '
    [inputs | split("\t") | {kind: .[0], session_id: .[1], adapter: .[2], ms: (.[3] | tonumber? // null)}] as $rows
    | ($rows | map(select(.kind == "session")) | first) as $s
    | ($rows | map(select(.kind == "presession")) | first) as $p
    | {status: (if $s then "seen" else "not_seen" end),
       discovery_ms: (if $s then $s.ms else null end),
       session_id: (if $s then $s.session_id else null end),
       adapter: (if $s then $s.adapter else null end),
       presession_ms: (if $p then $p.ms else null end),
       unreadable_polls: ($rows | map(select(.kind == "unreadable")) | length),
       warn_s: $warn_s,
       cwd: $cwd}' "$DISCOVERY_FILE")" ||
    DISCOVERY_JSON="$(jq -nc --arg cwd "$DISCOVERY_CWD" '{status: "unreadable_record", discovery_ms: null, cwd: $cwd}')"
  DISCOVERY_FILE=""
  if [[ "$(jq -r '.status' <<<"$DISCOVERY_JSON")" == "seen" ]]; then
    echo "discovery: $(visibility_secs "$(jq -r '.discovery_ms' <<<"$DISCOVERY_JSON")")s — session $(jq -r '.session_id' <<<"$DISCOVERY_JSON")"
  else
    echo "discovery: no session under $DISCOVERY_CWD was listed while the driver ran — discovery_ms is null" \
         "(an adapter whose rows carry no cwd never matches)" >&2
  fi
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
