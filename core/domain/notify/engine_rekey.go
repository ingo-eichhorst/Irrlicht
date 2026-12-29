package notify

// rekey moves OldSessionID's policy state — cooldown stamps, pending
// hold-down, last-known state — under SessionID, so a presession promoted
// to a real session cannot restart its cooldowns (§8.4, the #1002 class).
// An unknown old id is a no-op: there is nothing to move, and inventing a
// record would fake a first sighting that never happened.
func (e *Engine) rekey(ev Event) {
	if ev.OldSessionID == "" || ev.SessionID == "" || ev.OldSessionID == ev.SessionID {
		return
	}
	// Rename burst-window history first — even when the old record is gone
	// (deleted since its candidate), the entries describe the same logical
	// session, and leaving them under the old id double-counts it in the
	// summary's user-visible "N agents need attention".
	e.renameInWindow(ev.OldSessionID, ev.SessionID)
	old, ok := e.sessions[ev.OldSessionID]
	if !ok {
		return
	}
	delete(e.sessions, ev.OldSessionID)
	dst, exists := e.sessions[ev.SessionID]
	if !exists {
		e.sessions[ev.SessionID] = old
		return
	}
	// Both ids were observed (the promotion raced real updates): merge.
	mergeSession(dst, old)
}

// renameInWindow moves the burst-window entries recorded under oldID to newID.
func (e *Engine) renameInWindow(oldID, newID string) {
	for i := range e.window {
		if e.window[i].sessionID == oldID {
			e.window[i].sessionID = newID
		}
	}
}

// mergeSession merges old, the record a rekey moves away from, into dst, the
// record already under the real id. The newer state wins; a tie keeps dst,
// which is where live updates land — and its label/project/parent stay for the
// same reason. When both strands agree on the state, the continuous run began
// at the earlier change: the surviving hold-down may be the earlier strand's,
// and the run start must not postdate the arm that produced it.
func mergeSession(dst, old *session) {
	switch {
	case old.state == dst.state:
		if old.stateAt.Before(dst.stateAt) {
			dst.stateAt = old.stateAt
		}
	case old.stateAt.After(dst.stateAt):
		dst.state, dst.stateAt = old.state, old.stateAt
	}
	if old.lastWaitingPush.After(dst.lastWaitingPush) {
		dst.lastWaitingPush = old.lastWaitingPush
	}
	if old.lastReadyPush.After(dst.lastReadyPush) {
		dst.lastReadyPush = old.lastReadyPush
	}
	if old.lastErrorPush.After(dst.lastErrorPush) {
		dst.lastErrorPush = old.lastErrorPush
	}
	if old.holdDownPending && (!dst.holdDownPending || old.holdDownAt.Before(dst.holdDownAt)) {
		dst.holdDownPending, dst.holdDownAt = true, old.holdDownAt
	}
	if dst.state != StateReady || dst.parent != "" {
		// A merge landing on a non-ready state has left ready like any
		// other path, and the fire path relies on every such path
		// cancelling. A merge landing on a subagent kills the hold-down
		// too: subagents never notify (§8.4), so one cannot inherit a
		// pending push.
		dst.cancelHoldDown()
	}
}
