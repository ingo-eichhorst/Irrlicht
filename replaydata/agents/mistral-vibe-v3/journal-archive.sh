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
# The tick is the one #2188's capture poller used (0.1 s), which copied every
# segment of the 2026-11-29 four-turn session before Vibe unlinked it. A
# segment's tail is lost only when two rolls land inside one tick; the fastest
# rolls measured were five in 3 s, during a subagent turn
# (core/adapters/inbound/agents/vibe/unified.go).
ARCHIVE_TICK_S=0.1

# archive_once — one pass of the archiver. A copy that races an unlink fails
# and is skipped; a copy cut short mid-line is replaced on a later pass, or its
# last line is dropped by journal_merge if the segment is gone by then.
archive_once() {
  local d id f seg dst
  for d in "$UNIFIED_ROOT"/*/; do
    [[ -d "$d" ]] || continue
    d="${d%/}"
    id="$(basename "$d")"
    # shellcheck disable=SC2053  # the right-hand side is a glob on purpose
    [[ "$id" == $CHILD_STORE_GLOB ]] && continue
    grep -qxF "$d" <<<"$RUN_PRE_DIRS" && continue
    for f in "$d"/journal/*.jsonl; do
      [[ -f "$f" ]] || continue
      seg="$(basename "$f")"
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
  done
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

# journal_merge <id> — (re)write the session's merged journal from its archived
# segments and print its path. Only lines that parse as a JSON object are kept,
# byte for byte as Vibe wrote them (jq -R + -r re-emits the raw line, never a
# re-serialised one).
journal_merge() {
  local id="$1" out
  out="$JOURNAL_ARCHIVE/$id/transcript.jsonl"
  mkdir -p "$JOURNAL_ARCHIVE/$id/segments"
  find "$JOURNAL_ARCHIVE/$id/segments" -maxdepth 1 -type f -name '*.jsonl' 2>/dev/null | sort \
    | while IFS= read -r f; do cat "$f"; [[ -n "$(tail -c1 "$f")" ]] && echo; done \
    | jq -rR 'select((fromjson? | type) == "object")' > "$out.tmp" 2>/dev/null || true
  mv -f "$out.tmp" "$out"
  echo "$out"
}
