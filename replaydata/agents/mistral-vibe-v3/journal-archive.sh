#!/usr/bin/env bash
# journal-archive.sh — the mistral-vibe-v3 driver's journal archive, sourced by
# driver-interactive.sh. A sibling lib, like turn-count.sh, so
# journal-archive_test.sh can exercise it without running the driver, which
# walks its recipe at source time. Sourced as a library; MUST NOT call `set`
# at top level.
#
# Caller-owned globals:
#   UNIFIED_ROOT     <session root>/unified, the directory Vibe 3.x keeps its
#                    session stores in
#   RUN_PRE_DIRS     the stores that existed when the run started, one path
#                    per line, as `find "$UNIFIED_ROOT" -mindepth 1 -maxdepth 1
#                    -type d` prints them; never archived
#   JOURNAL_ARCHIVE  where the copies and the merged journals go
#   ARCHIVER_PID     "" until start_archiver runs

# CHILD_STORE_GLOB — a subagent's store, unified/child-<24 hex>/, which is not
# a session (measured 2026-11-30; vibe/app_server/_storage_usage/
# attribution.py:46 _CHILD_PREFIX = "child-").
CHILD_STORE_GLOB='child-*'

# --- Why an archive ----------------------------------------------------------
# Vibe 3.1.5 unlinks a journal segment when the segment after next appears, so
# a transcript read at the end of a run holds only the last two segments — for
# a one-turn run, the turn's segment and the empty one opened at its end, and
# for anything longer, not the early turns at all. The archiver copies each
# segment of every session this run created into
#   $JOURNAL_ARCHIVE/<id>/segments/<16 digits>.jsonl
# again whenever its size changed, every ARCHIVE_TICK_S, for as long as the
# driver runs. journal_merge then writes $JOURNAL_ARCHIVE/<id>/transcript.jsonl,
# the copies concatenated in segment order (the name is the zero-padded
# sequence of the segment's first record, so name order is journal order).
#
# Polling can lose a tail, so the loss is made loud rather than prevented:
# #2188's subagent capture, polled at this same 0.1 s tick, ended with segment
# 0060 holding 8 records where 13 belonged (the next segment is 0073) and a
# child store's 0032 empty where 4 belonged (the next is 0036). journal_gaps
# finds exactly that shape, and the driver fails a run that has one.
ARCHIVE_TICK_S=0.1

# stores_not_in <paths> — the session stores under UNIFIED_ROOT that are not in
# <paths> (newline-separated) and are not a subagent's, one per line, in C
# collation. A fixed number of processes however many stores the home holds:
# an operator's VIBE_HOME keeps every earlier run's stores, and a per-store
# fork on every tick could let a pass outlast a segment's life (measured in
# review: ~1.7–1.9 s per pass with 200 stale stores, 0.011 s this way, against
# ~1.2 s for the shortest-lived segment — an estimate from the fastest rolls
# measured).
stores_not_in() {
  find "$UNIFIED_ROOT" -mindepth 1 -maxdepth 1 -type d ! -name "$CHILD_STORE_GLOB" 2>/dev/null \
    | LC_ALL=C sort | LC_ALL=C comm -13 <(printf '%s\n' "${1:-}" | LC_ALL=C sort) -
}

# archive_once — one pass of the archiver over the stores this run created. A
# copy that races an unlink fails and is skipped; a copy cut short mid-line is
# replaced on a later pass, or its last line is dropped by journal_merge if the
# segment is gone by then.
archive_once() {
  local d id f seg dst
  while IFS= read -r d; do
    [[ -n "$d" ]] || continue
    id="${d##*/}"
    for f in "$d"/journal/*.jsonl; do
      [[ -f "$f" ]] || continue
      seg="${f##*/}"
      dst="$JOURNAL_ARCHIVE/$id/segments/$seg"
      # 2>/dev/null BEFORE the redirect, so a segment unlinked since the glob
      # fails quietly instead of printing the shell's open error.
      if [[ ! -f "$dst" || "$(wc -c 2>/dev/null < "$f" || echo 0)" -ne "$(wc -c < "$dst")" ]]; then
        mkdir -p "$JOURNAL_ARCHIVE/$id/segments"
        if cp "$f" "$dst.tmp" 2>/dev/null; then
          mv -f "$dst.tmp" "$dst"
        else
          rm -f "$dst.tmp"
        fi
      fi
    done
  done < <(stores_not_in "$RUN_PRE_DIRS")
  return 0
}

# start_archiver runs archive_once in the background until the driver exits.
# It also stops on its own when the driver's pid is gone, so a driver killed
# with SIGKILL (no cleanup) does not leave it running.
start_archiver() {
  [[ -n "$ARCHIVER_PID" ]] && return 0
  local parent=$$
  ( set +e
    while kill -0 "$parent" 2>/dev/null; do
      archive_once
      sleep "$ARCHIVE_TICK_S"
    done ) &
  ARCHIVER_PID=$!
  echo "[driver] journal archiver started (pid $ARCHIVER_PID, tick ${ARCHIVE_TICK_S}s)" >&2
}

stop_archiver() {
  [[ -n "$ARCHIVER_PID" ]] || return 0
  kill "$ARCHIVER_PID" 2>/dev/null || true
  wait "$ARCHIVER_PID" 2>/dev/null || true
  ARCHIVER_PID=""
}

# journal_merge <id> — (re)write the session's merged journal,
# $JOURNAL_ARCHIVE/<id>/transcript.jsonl, from its archived segments, and its
# segment layout, $JOURNAL_ARCHIVE/<id>/segments.json. Only lines that parse as
# a JSON object are kept, byte for byte as Vibe wrote them (jq -R + -r re-emits
# the raw line, never a re-serialised one). The first awk ends every file's
# last line with a newline (getline returns an unterminated last line too), so
# a copy cut mid-line is dropped on its own instead of swallowing the next
# segment's first line. One pipeline for all segments, because wait_turn
# re-merges every second and the archive only grows.
#
# The layout (#2199). The daemon records each transcript_activity's file_size
# relative to the segment it fired on, so replay needs to know where each
# segment starts in the merge. The offsets are counted from the merge's own
# output, not from the copies' sizes, because the filter drops lines: the
# first awk puts a marker line before each segment's lines, jq passes markers
# through, and the last awk writes every other line to the transcript and
# records, at each marker, how many bytes it has written so far (LC_ALL=C, so
# length() counts bytes). A segment with no kept lines yet — the empty one Vibe
# opens at a turn end — is listed at the transcript's end. The marker starts
# with ASCII RS (\036), which no JSON text can start with, so no kept line is
# ever taken for one. Shape: {"schema_version":1,"segments":[{"name":
# "<16 digits>.jsonl","offset":<bytes>}, ...]}, in merge order; replay's reader
# is tools/onboarding-factory/cmd/replay/segment_layout.go.
journal_merge() {
  local id="$1" out layout f
  local -a segs=()
  out="$JOURNAL_ARCHIVE/$id/transcript.jsonl"
  layout="$JOURNAL_ARCHIVE/$id/segments.json"
  mkdir -p "$JOURNAL_ARCHIVE/$id/segments"
  for f in "$JOURNAL_ARCHIVE/$id/segments"/*.jsonl; do
    [[ -f "$f" ]] && segs+=("$f")
  done
  if (( ${#segs[@]} > 0 )); then
    LC_ALL=C awk 'BEGIN {
      for (i = 1; i < ARGC; i++) {
        name = ARGV[i]; sub(/.*\//, "", name); print "\036segment " name
        while ((getline line < ARGV[i]) > 0) print line
        close(ARGV[i])
      }
      exit
    }' "${segs[@]}"
  fi \
    | jq -rR 'if startswith("\u001esegment ") then . else select((fromjson? | type) == "object") end' 2>/dev/null \
    | LC_ALL=C awk -v out="$out.tmp" -v lay="$layout.tsv.tmp" '
        BEGIN { printf "" > out; printf "" > lay }
        /^\036segment / { print substr($0, 10) "\t" (bytes + 0) > lay; next }
        { print > out; bytes += length($0) + 1 }' || true
  jq -nR '{schema_version: 1, segments: [inputs | split("\t") | {name: .[0], offset: (.[1] | tonumber)}]}' \
    < "$layout.tsv.tmp" > "$layout.tmp" 2>/dev/null || true
  rm -f "$layout.tsv.tmp"
  mv -f "$out.tmp" "$out"
  mv -f "$layout.tmp" "$layout"
}

# journal_gaps <id> — print one line per hole in the session's archived
# journal, nothing when there is none. A segment is named by the sequence of
# its first record, one record per line, so segment N holding L complete lines
# must be followed by segment N+L. That held for every complete pair in
# #2188's captures (1+14=15, 15+27=42, 42+29=71) and in the 2-1 recording
# (1+14=15); the only pairs it failed were the two the capture poller lost
# records from (see above). The last segment has no successor and is not
# checked.
#
# The first segment must also be record 1. Every session store whose first
# segment was captured (6fa8ed43, b82ca26f and 3c53f235 in #2188's polls) and
# the 2-1 recording's start at 0000000000000001; child-* stores start later
# (0009 in the subagent capture), and the driver never binds one, nor a store
# that existed at launch (resume is not elicited).
#
# wc -l counts newlines, so a line cut off mid-copy is a missing record here
# too — as it is in the merged journal, which drops it.
journal_gaps() {
  local id="$1" f name lines next=1 prev=""
  while IFS= read -r f; do
    name="${f##*/}"; name="${name%.jsonl}"
    if [[ "$((10#$name))" -ne "$next" ]]; then
      if [[ -z "$prev" ]]; then
        echo "the journal starts at record 1, but the first archived segment is $name"
      else
        echo "after segment $prev the journal continues at record $next, but the next archived segment is $name"
      fi
    fi
    lines="$(wc -l < "$f" | tr -d ' ')"
    next=$(( 10#$name + lines )); prev="$name"
  done < <(find "$JOURNAL_ARCHIVE/$id/segments" -maxdepth 1 -type f -name '*.jsonl' 2>/dev/null | sort)
  return 0
}
