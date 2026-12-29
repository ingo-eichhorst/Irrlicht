package notify

import (
	"sort"
	"time"
)

// payloadVersion is stamped into every Payload so installed service workers
// can refuse shapes newer than they understand instead of mis-rendering them.
const payloadVersion = 1

// summaryTopic collapses every burst summary onto one notification: a newer
// "N agents need attention" replaces the last (§8.4).
const summaryTopic = "summary"

func daemonTopic(id string) string { return "daemon:" + id }

// session is the engine's record of one live session.
type session struct {
	state State
	// stateAt is when state last *changed*; same-state updates leave it
	// alone, so for a ready record it doubles as the start of the current
	// continuous-ready run. Only rekey merges read it.
	stateAt time.Time
	parent  string
	label   string
	project string

	// lastWaitingPush / lastReadyPush / lastErrorPush are the
	// per-(session, edge) cooldown stamps (§8.4). Zero means never pushed on
	// that edge. Reached only through cooldownStamp.
	lastWaitingPush time.Time
	lastReadyPush   time.Time
	lastErrorPush   time.Time

	holdDownPending bool
	holdDownAt      time.Time
}

// cooldownStamp addresses one edge's cooldown stamp, for reading and for
// writing. A pointer rather than a get/set pair on purpose: two parallel
// switches would have to agree on which field each edge maps to, and a
// disagreement between them is silent — the read consults one stamp while
// the write refreshes another, so the edge never comes off cooldown, or
// never goes on. There is one mapping here because there is one switch.
//
// An unrecognized edge shares the waiting stamp, which is where the engine's
// degrade-silent path already sends anything it does not know.
func (s *session) cooldownStamp(edge State) *time.Time {
	switch edge {
	case StateReady:
		return &s.lastReadyPush
	case StateError:
		return &s.lastErrorPush
	default:
		return &s.lastWaitingPush
	}
}

func (s *session) cancelHoldDown() {
	s.holdDownPending = false
	s.holdDownAt = time.Time{}
}

// Engine folds transition events into delivery decisions. The zero value is
// unusable; construct with New. Not safe for concurrent use — see the
// package comment.
type Engine struct {
	cfg      Config
	sessions map[string]*session
	daemons  map[string]*daemon

	// window holds every candidate that survived cooldown within the last
	// BurstWindow — including candidates absorbed into summaries. Entries
	// outlive deletes of their session: they are history, and a delete
	// cannot unmake the load they represent. A rekey renames its entries in
	// place, though — the window tracks logical sessions, and a renamed
	// session is not a second agent in the summary's count.
	window []windowEntry
	// summaryRenotifyArmed: the first summary of a burst episode buzzes
	// (Renotify true); refreshes replace silently until a candidate finds
	// the window back under threshold, which re-arms the next episode.
	summaryRenotifyArmed bool
}

// New builds an Engine, applying DefaultConfig() values for zero fields
// (lets tests shorten individual knobs without restating the rest).
func New(cfg Config) *Engine {
	def := DefaultConfig()
	if cfg.HoldDown == 0 {
		cfg.HoldDown = def.HoldDown
	}
	if cfg.Cooldown == 0 {
		cfg.Cooldown = def.Cooldown
	}
	if cfg.BurstWindow == 0 {
		cfg.BurstWindow = def.BurstWindow
	}
	if cfg.BurstThreshold == 0 {
		cfg.BurstThreshold = def.BurstThreshold
	}
	if cfg.TTLWaiting == 0 {
		cfg.TTLWaiting = def.TTLWaiting
	}
	if cfg.TTLReady == 0 {
		cfg.TTLReady = def.TTLReady
	}
	if cfg.TTLError == 0 {
		cfg.TTLError = def.TTLError
	}
	if cfg.TTLDaemon == 0 {
		cfg.TTLDaemon = def.TTLDaemon
	}
	if cfg.DaemonGrace == 0 {
		cfg.DaemonGrace = def.DaemonGrace
	}
	return &Engine{
		cfg:                  cfg,
		sessions:             make(map[string]*session),
		daemons:              make(map[string]*daemon),
		summaryRenotifyArmed: true,
	}
}

// Handle folds one event into the policy state and returns the pushes it
// decides. Due-timer pushes come first: both Handle and Tick fire any
// elapsed hold-downs and daemon graces before anything else, so chronology
// holds even when the caller is late. now must be non-decreasing across
// calls.
func (e *Engine) Handle(ev Event, now time.Time) []Push {
	pushes := e.fireDue(now)
	switch ev.Kind {
	case EventSessionUpdate:
		pushes = append(pushes, e.sessionUpdate(ev, now)...)
	case EventSessionDelete:
		e.sessionDelete(ev)
	case EventRekey:
		e.rekey(ev)
	case EventDaemonDown:
		e.daemonDown(ev, now)
	case EventDaemonUp:
		pushes = append(pushes, e.daemonUp(ev, now)...)
	default:
		// Unknown kinds are wire input from a newer peer: ignored, never a
		// panic — domain code never panics on input.
	}
	return pushes
}

// Tick fires any timers due at now — ready hold-downs and daemon disconnect
// graces — and returns their pushes. The caller schedules Ticks off
// NextWake; a late Tick still fires with the now it is given.
func (e *Engine) Tick(now time.Time) []Push {
	return e.fireDue(now)
}

// NextWake returns the earliest pending timer (hold-down or daemon grace);
// ok=false when nothing is pending. The caller schedules its next Tick off
// it.
func (e *Engine) NextWake() (time.Time, bool) {
	var wake time.Time
	var ok bool
	consider := func(t time.Time) {
		if !ok || t.Before(wake) {
			wake, ok = t, true
		}
	}
	for _, rec := range e.sessions {
		if rec.holdDownPending {
			consider(rec.holdDownAt)
		}
	}
	for _, d := range e.daemons {
		if d.gracePending {
			consider(d.graceAt)
		}
	}
	return wake, ok
}

// fireDue runs every timer that has elapsed by now. Hold-downs fire in
// sorted session-id order, then graces in sorted daemon-id order — wherever
// several pushes emerge from one call, the order is deterministic.
func (e *Engine) fireDue(now time.Time) []Push {
	var pushes []Push
	var dueSessions []string
	for id, rec := range e.sessions {
		if rec.holdDownPending && !rec.holdDownAt.After(now) {
			dueSessions = append(dueSessions, id)
		}
	}
	sort.Strings(dueSessions)
	for _, id := range dueSessions {
		rec := e.sessions[id]
		rec.cancelHoldDown()
		// State is necessarily still ready here: every path that leaves
		// ready — re-working (§6.2), waiting, a subagent event, an unknown
		// state name, a delete, a rekey merge landing elsewhere — cancels
		// the hold-down before this can run.
		pushes = append(pushes, e.candidate(id, rec, StateReady, now)...)
	}

	var dueDaemons []string
	for id, d := range e.daemons {
		if d.gracePending && !d.graceAt.After(now) {
			dueDaemons = append(dueDaemons, id)
		}
	}
	sort.Strings(dueDaemons)
	for _, id := range dueDaemons {
		d := e.daemons[id]
		d.gracePending = false
		if !d.down {
			continue // an up cancels the grace, so this is unreachable; kept as the §6.4 "still down" guard
		}
		d.downPushOutstanding = true
		pushes = append(pushes, Push{
			Topic:    daemonTopic(id),
			TTL:      e.cfg.TTLDaemon,
			Urgency:  UrgencyNormal,
			Renotify: true,
			Payload: Payload{
				Version:     payloadVersion,
				Kind:        PushDaemonDown,
				DaemonID:    id,
				DaemonLabel: d.label,
				At:          now.Unix(),
			},
		})
	}
	return pushes
}

// sessionUpdate applies one session_update. First sightings record silently
// — live or snapshot-seeded (§8.4) — which is what makes snapshot reconcile
// need no special casing: an unchanged session diffs to nothing and a
// genuine diff notifies (§6.3).
func (e *Engine) sessionUpdate(ev Event, now time.Time) []Push {
	if ev.SessionID == "" {
		return nil
	}
	rec, known := e.sessions[ev.SessionID]
	if !known {
		e.sessions[ev.SessionID] = &session{
			state:   ev.State,
			stateAt: now,
			parent:  ev.ParentID,
			label:   ev.Label,
			project: ev.Project,
		}
		return nil
	}
	prev := rec.state
	rec.parent, rec.label, rec.project = ev.ParentID, ev.Label, ev.Project
	if rec.parent != "" {
		// A parentage flip cannot arrive on a conforming wire (events.md
		// fixes it at creation), but wire input is untrusted, and a session
		// recorded as a subagent must never notify (§8.4) — so even a
		// same-state update that flips ParentID kills a pending hold-down,
		// or the fire path below would push for a subagent.
		rec.cancelHoldDown()
	}
	if ev.State == prev {
		// The daemon emits session_updated on every metrics tick —
		// same-state updates are the common case and must change nothing
		// beyond the descriptive fields above.
		return nil
	}
	rec.state = ev.State
	rec.stateAt = now

	// Every state change ends the pending hold-down, and the fire path relies
	// on that: re-entering working within it means the ready was a flap (§6.2),
	// and a future state name has left ready like any other.
	rec.cancelHoldDown()
	if ev.ParentID != "" {
		// Subagents never notify — the parent covers them (§8.4, matching
		// both existing client implementations).
		return nil
	}
	switch ev.State {
	case StateReady:
		// events.md says only working → ready occurs, but wire input is
		// untrusted: any prev arms (or replaces) the hold-down.
		rec.holdDownPending = true
		rec.holdDownAt = now.Add(e.cfg.HoldDown)
		return nil
	case StateWaiting, StateError:
		// An error is not held down, unlike ready. §6.2's hold-down exists
		// because a ready is undone by a follow-up prompt within seconds; an
		// error is cleared by the next SUCCESSFUL turn and by nothing else
		// (session.StateError), so there is no flap to wait out. A session
		// whose agent died mid-turn is the case a phone is most useful for,
		// and holding it for 7s would only delay it.
		return e.candidate(ev.SessionID, rec, ev.State, now)
	default:
		// Entering working never pushes, and a future state name degrades
		// silent rather than crashing or spamming.
		return nil
	}
}

// sessionDelete drops the session record entirely: the pending hold-down is
// cancelled and the cooldown stamps are forgotten (§8.4 "no push; cancels
// pending hold-downs"). Burst-window entries already recorded stay — they
// are history.
func (e *Engine) sessionDelete(ev Event) {
	delete(e.sessions, ev.SessionID)
}
