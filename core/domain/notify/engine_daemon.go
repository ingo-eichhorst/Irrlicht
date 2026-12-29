package notify

import "time"

// daemon is the engine's record of one daemon link (§6.4).
type daemon struct {
	label string
	down  bool
	// gracePending/graceAt: armed by the first down while up; a reconnect
	// within grace cancels silently, because roaming reconnects are seconds
	// (§6.4).
	gracePending bool
	graceAt      time.Time
	// downPushOutstanding marks that a disconnect banner is on the phone,
	// so the next up must replace it silently.
	downPushOutstanding bool
}

// daemonDown marks a daemon link down and arms the disconnect grace (§6.4).
// No immediate push: roaming reconnects are seconds, and the grace is the
// watchdog's debounce.
func (e *Engine) daemonDown(ev Event, now time.Time) {
	if ev.DaemonID == "" {
		return
	}
	d, ok := e.daemons[ev.DaemonID]
	if !ok {
		d = &daemon{}
		e.daemons[ev.DaemonID] = d
	}
	d.label = ev.DaemonLabel
	if d.down {
		// Repeated down frames while down must not push the grace out — a
		// flapping link could otherwise postpone the watchdog forever.
		return
	}
	d.down = true
	d.gracePending = true
	d.graceAt = now.Add(e.cfg.DaemonGrace)
}

// daemonUp clears a daemon's down state. Within grace it cancels silently;
// after a disconnect banner went out it replaces that banner without a
// second buzz — Renotify=false, §6.4 "Topic-replaced by later status".
func (e *Engine) daemonUp(ev Event, now time.Time) []Push {
	if ev.DaemonID == "" {
		return nil
	}
	d, ok := e.daemons[ev.DaemonID]
	if !ok {
		// First sighting of a daemon: record silently, like a session's.
		e.daemons[ev.DaemonID] = &daemon{label: ev.DaemonLabel}
		return nil
	}
	d.label = ev.DaemonLabel
	d.down = false
	if d.gracePending {
		d.gracePending = false
		return nil
	}
	if !d.downPushOutstanding {
		return nil
	}
	d.downPushOutstanding = false
	return []Push{{
		Topic:    daemonTopic(ev.DaemonID),
		TTL:      e.cfg.TTLDaemon,
		Urgency:  UrgencyNormal,
		Renotify: false,
		Payload: Payload{
			Version:     payloadVersion,
			Kind:        PushDaemonUp,
			DaemonID:    ev.DaemonID,
			DaemonLabel: d.label,
			At:          now.Unix(),
		},
	}}
}
