#!/usr/bin/env bash
# curate-lifecycle-fixture.sh — copy a raw lifecycle recording + its
# transcript + any subagent transcripts into
# replaydata/agents/<adapter>/scenarios/<scenario>/ as a committable
# per-scenario fixture bundle.
#
# Filters the recording down to events for the named session and all
# of its file-based subagents (anything with parent_linked pointing at
# the parent), then copies the transcript verbatim along with every
# subagent .jsonl under <parent>/subagents/. The result is a
# self-contained fixture that lets a future replay tool reproduce the
# full parent-with-subagents lifecycle.
#
# Usage:
#   tools/curate-lifecycle-fixture.sh [-d <agents-root>] \
#     <recording.jsonl> <session-id> <transcript.jsonl> <adapter> <scenario>
#
# -d <agents-root> overrides the default ($REPO_ROOT/replaydata/agents).
# Used by the onboarding factory's record path to stage fixtures under .build/refresh/
# before a human reviews and copies them into the real replaydata/ tree.
#
# Example:
#   tools/curate-lifecycle-fixture.sh \
#     ~/.local/share/irrlicht/recordings/2026-04-11T153839-46b20d.jsonl \
#     b27fdaef-6de4-403a-b277-790fe8d803bb \
#     ~/.claude/projects/-Users-ingo-projects-irrlicht/b27fdaef-6de4-403a-b277-790fe8d803bb.jsonl \
#     claudecode \
#     11-background-agents-b27fdaef
#
# Writes:
#   <agents-root>/<adapter>/scenarios/<scenario>/transcript.jsonl
#       — parent transcript (unchanged)
#   <agents-root>/<adapter>/scenarios/<scenario>/events.jsonl
#       — lifecycle events for the parent AND every detected subagent,
#         sorted by seq
#   <agents-root>/<adapter>/scenarios/<scenario>/subagents/agent-*.jsonl
#       — each subagent transcript found under <parent>/subagents/
#   <agents-root>/<adapter>/scenarios/<scenario>/segments.json
#       — the segment layout, when the transcript has one beside it (#2199)

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
AGENTS_ROOT="$REPO_ROOT/replaydata/agents"

while [[ $# -gt 0 ]]; do
  case "$1" in
    -d)
      [[ $# -ge 2 ]] || { echo "-d requires an <agents-root> argument" >&2; exit 2; }
      AGENTS_ROOT="$2"
      shift 2
      ;;
    --)
      shift
      break
      ;;
    -h|--help)
      sed -n '2,/^$/p' "$0"
      exit 0
      ;;
    -*)
      echo "unknown flag: $1" >&2
      exit 2
      ;;
    *)
      break
      ;;
  esac
done

if [[ $# -ne 5 ]]; then
  sed -n '2,/^$/p' "$0"
  exit 2
fi

RECORDING="$1"
SESSION_ID="$2"
TRANSCRIPT="$3"
ADAPTER="$4"
SCENARIO="$5"

SCENARIO_DIR="$AGENTS_ROOT/$ADAPTER/scenarios/$SCENARIO"
mkdir -p "$SCENARIO_DIR"

if [[ ! -f "$RECORDING" ]]; then
  echo "recording not found: $RECORDING" >&2
  exit 1
fi
if [[ ! -f "$TRANSCRIPT" ]]; then
  echo "transcript not found: $TRANSCRIPT" >&2
  exit 1
fi

OUT_EVENTS="$SCENARIO_DIR/events.jsonl"
OUT_SUBAGENTS_DIR="$SCENARIO_DIR/subagents"

# Adapter declares its native transcript extension in the catalog's meta block
# (replaydata/agents/scenarios.json since #524). Default "jsonl"; preserve it so
# the parser can ingest the file verbatim during replay.
CATALOG_JSON="$REPO_ROOT/replaydata/agents/scenarios.json"
TRANSCRIPT_EXT="$(jq -r --arg a "$ADAPTER" '.meta.transcript_extensions[$a] // "jsonl"' "$CATALOG_JSON")"
OUT_TRANSCRIPT="$SCENARIO_DIR/transcript.$TRANSCRIPT_EXT"

# Discover child session IDs by scanning parent_linked events in the
# recording. Each such event carries (session_id=child, parent_session_id=parent).
CHILD_IDS=$(jq -rc --arg sid "$SESSION_ID" '
  select(.kind == "parent_linked" and .parent_session_id == $sid)
  | .session_id
' "$RECORDING" | sort -u)

CHILD_COUNT=$(printf '%s\n' "$CHILD_IDS" | grep -c . || true)

# Build a newline-delimited list of session IDs the filter should accept:
# the parent plus every discovered child.
SESSION_SET=$(printf '%s\n%s\n' "$SESSION_ID" "$CHILD_IDS" | grep -v '^$')

# Multi-session: when the driver chained `restart` steps (claudecode's
# session-end scenario records three lifetimes in one recording), the
# secondary UUIDs come in via $IRRLICHT_EXTRA_SESSION_IDS as a
# comma-separated list. Union them into SESSION_SET so the filter
# accepts events from all sessions in the recording.
if [[ -n "${IRRLICHT_EXTRA_SESSION_IDS:-}" ]]; then
  EXTRA_NEWLINE=$(echo "$IRRLICHT_EXTRA_SESSION_IDS" | tr ',' '\n' | grep -v '^$')
  SESSION_SET=$(printf '%s\n%s\n' "$SESSION_SET" "$EXTRA_NEWLINE" | grep -v '^$' | sort -u)
fi

# Pull in pre-session events (proc-<pid>) whose pid matches a
# pid_discovered for any session in the set. The scanner emits
# presession_created/removed under session_id="proc-<pid>" before the
# real transcript arrives, so without this step the fixture would miss
# the detection window.
PROC_IDS=$(jq -rc --argjson ids "$(printf '%s\n' "$SESSION_SET" | jq -R . | jq -s .)" '
  select(.kind == "pid_discovered" and (.session_id as $s | $ids | index($s)))
  | "proc-\(.pid)"
' "$RECORDING" | sort -u)

# A session hosted by a shared server is bound to the server's PID, not to the
# TUI's (codex 0.179.0, #2233), so the scan above names a proc-<pid> that never
# was a pre-session row and misses the TUI's. For such a PID, take the
# pre-sessions this run's cwd (IRRLICHT_RUN_CWD) handed over to a real session
# instead. The server's own proc-<pid> goes when the recording only retracts it:
# its transcript_removed can precede the run and would become the "start" the
# spec's first phase is timed from.
#
# codex only. claudecode, deepseek-harness, kiro-cli, opencode and opencode-v2
# have committed recordings of sessions bound to a PID without a pre-session row
# too (2026-12-23), and their specs are timed from recordings without the row
# this would add.
if [[ "$ADAPTER" == codex && -n "${IRRLICHT_RUN_CWD:-}" && -n "$PROC_IDS" ]]; then
  RUN_CWD_REAL="$(cd "$IRRLICHT_RUN_CWD" 2>/dev/null && pwd -P || true)"
  PROC_IDS=$(jq -rs --argjson procs "$(printf '%s\n' "$PROC_IDS" | jq -R . | jq -s .)" \
    --arg cwd "$IRRLICHT_RUN_CWD" --arg real "$RUN_CWD_REAL" '
    def ids: map(.session_id);
    def isin($set): . as $x | $set | index($x) != null;
    # The run cwd, or a later slot of it: a driver names those <cwd>-2, <cwd>-3.
    def in_run: (.cwd // "") as $c | any($cwd, $real; . as $d | $d != "" and ($c == $d or ($c | startswith($d + "-"))));
    map(select(.kind == "presession_created")) as $born
    | ($procs - ($born | ids)) as $hosts          # PIDs with no pre-session row
    | if ($hosts | length) == 0 then $procs else
        (map(select(.kind == "pid_discovered" and ("proc-\(.pid)" | isin($hosts)))) | ids) as $hosted
        | (map(select(.kind == "transcript_new" and (.session_id | isin($hosted))) | .adapter)) as $adapters
        | (map(select(.kind == "presession_removed" and ((.reason // "") | startswith("superseded by real session")))) | ids) as $handed
        | ($born | map(select(in_run and (.adapter | isin($adapters))
                              and (.session_id | isin($handed)))) | ids) as $tuis
        | (map(select(.kind != "transcript_removed" and (.session_id | isin($hosts)))) | ids) as $seen
        | ($procs | map(select((isin($hosts) | not) or isin($seen)))) + $tuis
      end | unique | .[]
  ' "$RECORDING")
fi
PROC_COUNT=$(printf '%s\n' "$PROC_IDS" | grep -c . || true)
SESSION_SET=$(printf '%s\n%s\n' "$SESSION_SET" "$PROC_IDS" | grep -v '^$')

# Pass the set via an argfile-style jq variable so we don't exceed shell
# arg length limits when there are many subagents.
jq -c --argjson ids "$(printf '%s\n' "$SESSION_SET" | jq -R . | jq -s .)" '
  select(.session_id as $s | $ids | index($s))
' "$RECORDING" > "$OUT_EVENTS.unsorted"

# Re-sort by sequence number so the fixture events are in canonical order.
jq -s -c 'sort_by(.seq) | .[]' "$OUT_EVENTS.unsorted" > "$OUT_EVENTS"
rm -f "$OUT_EVENTS.unsorted"

EVENT_COUNT="$(wc -l < "$OUT_EVENTS" | tr -d ' ')"
if [[ "$EVENT_COUNT" -eq 0 ]]; then
  echo "no events matched session_id=$SESSION_ID (or its children) in $RECORDING" >&2
  rm -f "$OUT_EVENTS"
  exit 1
fi

# Transcript: single-session is a straight copy. Multi-session
# (IRRLICHT_EXTRA_TRANSCRIPTS set by run-cell.sh) concatenates all
# transcripts in the order the driver chained the sessions. Plain JSONL
# records and concatenated zstd frames are both valid replay inputs.
#
# Segment layout (#2199; format: tools/onboarding-factory/cmd/replay/
# segment_layout.go): a transcript merged from rolling segments has a
# segments.json beside it, which goes with it. A concatenation of several gets
# one layout for all (schema_version 2): each transcript's segments, moved to
# where that transcript starts in the concatenation, and named by session — the
# transcript's directory, which must be a session this fixture keeps. One
# transcript with a layout beside one without is refused, since the bytes of the
# second would be nobody's.
SEGMENTS_NAME="segments.json"
if [[ -n "${IRRLICHT_EXTRA_TRANSCRIPTS:-}" ]]; then
  : > "$OUT_TRANSCRIPT"
  JOINED_LAYOUT="" WITH_LAYOUT=0 WITHOUT_LAYOUT=0
  while IFS= read -r tpath; do
    [[ -f "$tpath" ]] || continue
    if [[ -f "$(dirname "$tpath")/$SEGMENTS_NAME" ]]; then
      WITH_LAYOUT=$((WITH_LAYOUT + 1))
      tsession="$(basename "$(dirname "$tpath")")"
      if ! grep -qxF -- "$tsession" <<<"$SESSION_SET"; then
        echo "$tpath has a $SEGMENTS_NAME, but its directory names no session of this run ($tsession)" >&2
        exit 1
      fi
      JOINED_LAYOUT+="$(jq -ce --arg session "$tsession" --argjson base "$(wc -c < "$OUT_TRANSCRIPT")" '
        if .schema_version != 1 then error("schema_version \(.schema_version), want 1") else . end
        | .segments[] | {name, offset: (.offset + $base), session: $session}
      ' "$(dirname "$tpath")/$SEGMENTS_NAME")"$'\n'
    else
      WITHOUT_LAYOUT=$((WITHOUT_LAYOUT + 1))
    fi
    cat "$tpath" >> "$OUT_TRANSCRIPT"
  done <<< "$IRRLICHT_EXTRA_TRANSCRIPTS"
  if (( WITH_LAYOUT > 0 && WITHOUT_LAYOUT > 0 )); then
    echo "$WITHOUT_LAYOUT of this run's transcripts have no $SEGMENTS_NAME and $WITH_LAYOUT do; a layout for only some of the concatenation would misplace the rest" >&2
    exit 1
  fi
  if (( WITH_LAYOUT > 0 )); then
    jq -sc '{schema_version: 2, segments: .}' <<<"$JOINED_LAYOUT" > "$SCENARIO_DIR/$SEGMENTS_NAME"
    echo "wrote $SCENARIO_DIR/$SEGMENTS_NAME (segment layout of $WITH_LAYOUT transcripts)"
  fi
else
  cp "$TRANSCRIPT" "$OUT_TRANSCRIPT"
  if [[ -f "$(dirname "$TRANSCRIPT")/$SEGMENTS_NAME" ]]; then
    cp "$(dirname "$TRANSCRIPT")/$SEGMENTS_NAME" "$SCENARIO_DIR/$SEGMENTS_NAME"
    echo "wrote $SCENARIO_DIR/$SEGMENTS_NAME (segment layout)"
  fi
fi

# Metadata sidecar: some agents (kiro-cli) keep model/context metrics in a
# <base>.json sidecar next to the <base>.jsonl transcript, which the parser
# reads at turn_done and the replay engine stages next to its scratch copy
# (#599). Capture it as transcript.json so replay reproduces the metrics.
# Kiro IDE's is the session.json beside messages.jsonl (#2192).
SIDECAR_SRC="${TRANSCRIPT%.jsonl}.json"
[[ "$ADAPTER" != "kiro-ide" ]] || SIDECAR_SRC="$(dirname "$TRANSCRIPT")/session.json"
if [[ "$TRANSCRIPT" == *.jsonl && -f "$SIDECAR_SRC" ]]; then
  cp "$SIDECAR_SRC" "$SCENARIO_DIR/transcript.json"
  echo "wrote $SCENARIO_DIR/transcript.json (metadata sidecar)"
fi

# Antigravity conversation store: token usage and the canonical model id live in
# a per-conversation SQLite store BESIDE the transcript tree (not a sibling), at
# <root>/conversations/<conv>.db — where <root> is five levels above
# <root>/brain/<conv>/.system_generated/logs/transcript.jsonl (dbmetrics.go's
# storePathForTranscript). The live daemon reads it (#719) but the transcript
# carries no tokens, so capture it (with any -wal/-shm) under store/conversations/
# so replay can rebuild the layout and resolve the same metrics it does live (#766).
if [[ "$ADAPTER" == "antigravity" && -f "$TRANSCRIPT" ]]; then
  CONV="$(basename "$(dirname "$(dirname "$(dirname "$TRANSCRIPT")")")")"
  ROOT="$(cd "$(dirname "$TRANSCRIPT")/../../../.." && pwd)"
  DB="$ROOT/conversations/$CONV.db"
  if [[ -f "$DB" ]]; then
    mkdir -p "$SCENARIO_DIR/store/conversations"
    for ext in "" "-wal" "-shm"; do
      [[ -f "$DB$ext" ]] && cp "$DB$ext" "$SCENARIO_DIR/store/conversations/"
    done
    echo "wrote $SCENARIO_DIR/store/conversations/$CONV.db (antigravity usage store)"
  fi
fi

# Copy all subagent transcripts, if any. The real-world layout is
# <project-dir>/<parent-id>/subagents/<agent-id>.jsonl (Claude Code's
# subagent convention) — we mirror that flat in the fixture sibling dir.
REAL_SUBAGENTS_DIR="$(dirname "$TRANSCRIPT")/$SESSION_ID/subagents"
SUBAGENT_COUNT=0
if [[ -d "$REAL_SUBAGENTS_DIR" ]]; then
  rm -rf "$OUT_SUBAGENTS_DIR"
  mkdir -p "$OUT_SUBAGENTS_DIR"
  while IFS= read -r -d '' subfile; do
    cp "$subfile" "$OUT_SUBAGENTS_DIR/"
    SUBAGENT_COUNT=$((SUBAGENT_COUNT + 1))
  done < <(find "$REAL_SUBAGENTS_DIR" -maxdepth 1 -name '*.jsonl' -print0)
fi

echo "wrote $OUT_TRANSCRIPT ($(wc -l < "$OUT_TRANSCRIPT" | tr -d ' ') lines)"
echo "wrote $OUT_EVENTS ($EVENT_COUNT events from parent + $CHILD_COUNT children + $PROC_COUNT pre-sessions)"
if [[ "$SUBAGENT_COUNT" -gt 0 ]]; then
  echo "wrote $OUT_SUBAGENTS_DIR ($SUBAGENT_COUNT subagent transcripts)"
elif [[ "$CHILD_COUNT" -gt 0 ]]; then
  echo "note: $CHILD_COUNT children in recording but no transcripts found at $REAL_SUBAGENTS_DIR"
fi
