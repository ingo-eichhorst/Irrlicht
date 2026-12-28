package opencode

import (
	"database/sql"
	"encoding/json"
)

// isTerminalPart reports whether a part JSON blob is a step-finish with a
// turn-ending reason (stop / interrupted / length / error). Returns false for
// tool-calls pauses or any parse failure — fail-open.
func isTerminalPart(data string) bool {
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return false
	}
	if t, _ := raw["type"].(string); t != "step-finish" {
		return false
	}
	switch reason, _ := raw["reason"].(string); reason {
	case "stop", "interrupted", "length", "error", "content-filter":
		return true
	}
	return false
}

// isErrorMessage reports whether a message JSON blob carries a non-empty
// `error`. OpenCode records a turn that aborted (provider/runtime error,
// quota, context overflow) on message.data.error rather than emitting a
// step-finish part with reason="error", so for such turns the message-level
// error is the only signal that the turn has ended — without it the session
// sticks in `working` until the process exits. (#493)
//
// Delegates the shape rules to sessionErrorFrom so this predicate and the
// parser's `_error` branch cannot drift: before #1800 they were two
// independent readings of the same field and disagreed on `{}` and on
// non-error shapes, which meant a replay golden and the live daemon could
// classify one session two ways.
func isErrorMessage(data string) bool {
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return false
	}
	return sessionErrorFrom(raw["error"]) != nil
}

// scanParts queries new/updated part rows for a session since lastCursor and
// emits EventActivity events. Updates the cursor on success.
//
// Uses >= (not >) on time_updated to avoid missing parts that share the same
// millisecond timestamp. A per-cursor set of already-seen part IDs prevents
// re-emitting the same parts on subsequent scans.
func (w *Watcher) scanParts(db *sql.DB, sessionID, directory string, cur *sessionCursor) {
	lastTS := int64(0)
	if cur != nil {
		lastTS = cur.lastTS
	}

	// Join with message to get the role context for each part.
	// Use >= rather than > to catch all parts at the last cursor timestamp
	// (same-ms race). We deduplicate via cur.seenIDs.
	rows, err := db.Query(`
		SELECT p.id, p.data, p.time_updated, m.data as message_data
		FROM part p
		JOIN message m ON p.message_id = m.id
		WHERE p.session_id = ?
		  AND p.time_updated >= ?
		ORDER BY p.time_updated ASC, p.id ASC
	`, sessionID, lastTS)
	if err != nil {
		return
	}
	defer rows.Close()

	acc := partScanAccumulator{seenIDs: make(map[string]struct{})}
	for rows.Next() {
		acc.scanRow(rows, cur, lastTS)
	}
	acc.updateCursor(cur, lastTS)

	if acc.hasActivity {
		w.emitActivity(sessionID, directory, acc.hasTerminal)
	}
}

// partScanAccumulator folds one pass over a session's new rows — scanParts'
// 1.x parts or scanV2Messages' 2.x messages — into the final
// hasActivity/hasTerminal/maxSeen/seenIDs state, keeping each scan a flat
// pipeline of query → accumulate → update cursor → emit.
type partScanAccumulator struct {
	maxSeen     int64
	hasActivity bool
	hasTerminal bool
	seenIDs     map[string]struct{}
}

// scanRow reads one part/message-joined row, observes it, and marks the turn
// terminal when the part or its message ends it.
func (a *partScanAccumulator) scanRow(rows *sql.Rows, cur *sessionCursor, lastTS int64) {
	var partID, partData, msgData string
	var timeUpdated int64
	if err := rows.Scan(&partID, &partData, &timeUpdated, &msgData); err != nil {
		return
	}
	if !a.observe(partID, timeUpdated, cur, lastTS) {
		return
	}
	// A turn ends via a step-finish part with a terminal reason, OR — for an
	// aborted/errored turn — opencode records the failure on
	// message.data.error and emits NO step-finish reason=error part, so the
	// message-level error is the terminal signal for a failed turn. Note this
	// is part-driven: a turn that errors before emitting ANY part won't be
	// surfaced here (the part↔message join has no row to carry msgData) — that
	// rarer zero-part case is the remaining half of #493. (#493)
	if a.hasTerminal || (!isTerminalPart(partData) && !isErrorMessage(msgData)) {
		return
	}
	a.hasTerminal = true
}

// observe folds one row's id and time_updated into the accumulator,
// returning false for a row already seen at the cursor's timestamp (the
// same-ms race, tracked via cur.seenIDs) and tracking dedup IDs as the
// timestamp moves forward. Both readers' cursors are this (time_updated, id)
// pair: a 1.x part and a 2.x session_message row are each rewritten in place
// with a later time_updated.
func (a *partScanAccumulator) observe(id string, timeUpdated int64, cur *sessionCursor, lastTS int64) bool {
	if cur != nil && timeUpdated == lastTS {
		if _, seen := cur.seenIDs[id]; seen {
			return false
		}
	}
	if timeUpdated > a.maxSeen {
		a.maxSeen = timeUpdated
		a.seenIDs = make(map[string]struct{})
	}
	if timeUpdated == a.maxSeen {
		a.seenIDs[id] = struct{}{}
	}
	a.hasActivity = true
	return true
}

// updateCursor advances cur to the accumulator's high-water mark: a full
// replace when the timestamp moved forward, or a same-timestamp merge of
// newly seen IDs when it didn't.
func (a *partScanAccumulator) updateCursor(cur *sessionCursor, lastTS int64) {
	switch {
	case !a.hasActivity:
		return
	case a.maxSeen > lastTS:
		cur.lastTS = a.maxSeen
		cur.seenIDs = a.seenIDs
	case a.maxSeen == lastTS && a.maxSeen != 0:
		// Same timestamp — merge new IDs into the existing set.
		for id := range a.seenIDs {
			cur.seenIDs[id] = struct{}{}
		}
	}
}
