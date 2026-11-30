#!/usr/bin/env bash
# turn-count.sh — the mistral-vibe-v3 column's turn counter, sourced by
# driver-interactive.sh. A sibling lib, like replaydata/agents/mistral-vibe/
# turn-count.sh, so replaydata/_lib/drive/turn-count_test.sh can call it without
# executing the driver. Reads $TRANSCRIPT, echoes the completed-turn count.
#
# $TRANSCRIPT here is the driver's merged journal (journal_merge in
# driver-interactive.sh): every record of one Vibe 3.x session, gathered from
# the rolling journal/<16 digits>.jsonl segments while they were on disk. A
# single live segment would not do — Vibe 3.1.5 keeps only two, so the records
# of earlier turns are gone by the time later ones are counted.
#
# A turn is complete when an envelope's latestTurn reports status "completed".
# Every projection_delta of a turn repeats latestTurn, so the count is of
# DISTINCT turn ids, not of records. Measured on the 2026-11-29 Vibe 3.1.5
# capture (four turns, the fourth interrupted with Esc; its journal is
# core/adapters/inbound/agents/vibe/testdata/vibe-3.1.5/): its latestTurn
# statuses were in_progress, completed and interrupted, and this counter
# answers 3 over the four segments (replaydata/_lib/drive/turn-count_test.sh). "interrupted" is excluded because
# step_interrupt already takes the aborted turn off EXPECTED_TURNS, as the 2.x
# counter's missing assistant line does. "failed" is excluded too; it is
# source-read in the daemon's parser (core/adapters/inbound/agents/vibe/
# parser_unified.go envelopeError), not measured.
turn_count() {
  if [[ -f "$TRANSCRIPT" ]]; then
    # -R + fromjson?: a line cut short mid-copy is skipped rather than ending
    # jq's whole pass at the first parse error.
    jq -rR 'fromjson? | .. | objects | .latestTurn? | objects | select(.status == "completed") | .id // empty' \
      "$TRANSCRIPT" 2>/dev/null | sort -u | grep -c . || true
  else
    echo 0
  fi
}
