package notify

import (
	"sort"
	"time"
)

// maxSummarySessions caps the member labels a summary payload carries: the
// banner names a handful and says "N agents need attention", and the
// envelope is padded to a fixed size anyway (arc42 §8.2), so labels past six
// buy nothing.
const maxSummarySessions = 6

// windowEntry is one candidate that survived cooldown, timestamped for the
// sliding burst window.
type windowEntry struct {
	at        time.Time
	sessionID string
}

// candidate runs one push candidate through cooldown and burst coalescing
// (§8.4). edge is StateWaiting, StateReady or StateError, and equals
// rec.state on every path that reaches here.
func (e *Engine) candidate(id string, rec *session, edge State, now time.Time) []Push {
	last := rec.cooldownStamp(edge)
	// A suppressed candidate does not refresh the stamp — otherwise a
	// flapping session could silence itself forever. Exactly Cooldown
	// elapsed is allowed.
	if !last.IsZero() && now.Sub(*last) < e.cfg.Cooldown {
		return nil
	}
	*last = now

	e.window = append(e.window, windowEntry{at: now, sessionID: id})
	e.pruneWindow(now)
	if len(e.window) > e.cfg.BurstThreshold {
		return []Push{e.summaryPush(now)}
	}
	// Back under threshold: this candidate pushes individually and the
	// current burst episode (if any) is over — the next summary buzzes
	// again.
	e.summaryRenotifyArmed = true

	// A stale ready is noise, so it expires in ten minutes and defers to the
	// device's power state. A waiting and an error both stay TRUE until a
	// human or a successful turn changes them, so both keep the long TTL and
	// the urgency that wakes the phone.
	ttl, urgency := e.cfg.TTLWaiting, UrgencyHigh
	switch edge {
	case StateReady:
		ttl, urgency = e.cfg.TTLReady, UrgencyNormal
	case StateError:
		ttl = e.cfg.TTLError
	}
	return []Push{{
		Topic:    id,
		TTL:      ttl,
		Urgency:  urgency,
		Renotify: true,
		Payload: Payload{
			Version:   payloadVersion,
			Kind:      PushSession,
			SessionID: id,
			Label:     rec.label,
			Project:   rec.project,
			State:     edge,
			At:        now.Unix(),
		},
	}}
}

// pruneWindow drops burst-window entries that have aged out. An entry at
// exactly BurstWindow old is outside the window.
func (e *Engine) pruneWindow(now time.Time) {
	cut := now.Add(-e.cfg.BurstWindow)
	keep := e.window[:0]
	for _, w := range e.window {
		if w.at.After(cut) {
			keep = append(keep, w)
		}
	}
	e.window = keep
}

// summaryPush composes the "N agents need attention" coalescer: distinct
// sessions in the window, their labels (falling back to the session id)
// sorted and capped, on the single summary topic.
func (e *Engine) summaryPush(now time.Time) Push {
	distinct := make(map[string]bool, len(e.window))
	for _, w := range e.window {
		distinct[w.sessionID] = true
	}
	labels := make([]string, 0, len(distinct))
	for id := range distinct {
		label := id
		// A member deleted or rekeyed away since its candidate has no
		// record anymore; its id still names it.
		if rec, ok := e.sessions[id]; ok && rec.label != "" {
			label = rec.label
		}
		labels = append(labels, label)
	}
	sort.Strings(labels)
	if len(labels) > maxSummarySessions {
		labels = labels[:maxSummarySessions]
	}
	renotify := e.summaryRenotifyArmed
	e.summaryRenotifyArmed = false
	return Push{
		Topic:    summaryTopic,
		TTL:      e.cfg.TTLWaiting,
		Urgency:  UrgencyHigh,
		Renotify: renotify,
		Payload: Payload{
			Version:  payloadVersion,
			Kind:     PushSummary,
			Count:    len(distinct),
			Sessions: labels,
			At:       now.Unix(),
		},
	}
}
