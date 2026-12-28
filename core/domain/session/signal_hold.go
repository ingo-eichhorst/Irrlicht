package session

import (
	"sync"
	"time"
)

// SignalHolds is the per-session store of out-of-band signals awaiting a
// classify pass — one mechanism shared by the daemon's live path and the
// offline replay harness, which before #1288 each carried their own copy of
// the same overlay logic and could drift apart without any test noticing.
//
// Safe for concurrent use: hooks arrive on HTTP handler goroutines while the
// event loop classifies.
type SignalHolds struct {
	mu   sync.Mutex
	held map[string]map[SignalKind]heldSignal
}

// SignalExpiry reports one hold that Overlay dropped because its wall-clock
// ceiling elapsed, rather than because its own staleness rule ended it or a
// Release retired it (#1360).
//
// Overlay returns these so its caller can log the expiry and record it in the
// lifecycle trace. That indirection is the price of the domain layer owning no
// logger: a ceiling that rewrites a session's state without saying so anywhere
// is a debugging blind spot, and the whole failure mode being fixed here is one
// nobody could see from the outside.
type SignalExpiry struct {
	// Kind is the signal whose hold ran out of time.
	Kind SignalKind

	// Tier is the authority that hold had been asserting. A TierHook expiry is
	// the consequential one: while it stood, nothing below it was permitted to
	// correct the session.
	Tier SignalTier

	// HeldFor is how long the hold stood before the ceiling dropped it,
	// measured Now-HeldSince against the clock the caller injected.
	HeldFor time.Duration

	// Ceiling is the bound that was exceeded. Carried alongside HeldFor so a
	// recorded trace stays readable after the constant is retuned — otherwise
	// an old event and a new one are indistinguishable.
	Ceiling time.Duration
}

// SignalRelease reports one hold that ReleaseTier dropped because the channel
// that asserted it was declared dead, rather than because it went stale, was
// consumed, or ran out its ceiling (#1368).
//
// It is deliberately a different type from SignalExpiry, carrying no Ceiling,
// because the two answer different questions and a reader must not have to
// guess which happened. A SignalExpiry says "this hold's release was late past
// the point of belief" — one hold, one session, wall clock. A SignalRelease
// says "every hold from this channel is being dropped because the channel
// itself stopped delivering" — a per-adapter verdict that happens to land on
// this session. Collapsing them into one type with a zero Ceiling would make
// the distinction depend on a reader noticing an absent field.
type SignalRelease struct {
	// Kind is the signal whose hold was dropped.
	Kind SignalKind

	// Tier is the authority the hold had been asserting, and the tier the
	// caller asked to have released. Carried rather than implied so a recorded
	// trace stands alone.
	Tier SignalTier

	// HeldFor is how long the hold had stood, measured Now-HeldSince against
	// the clock the caller injected. Usually long: a hold placed by a channel
	// that has since gone silent was, by definition, placed before it did.
	HeldFor time.Duration
}

// heldSignal is one stored hold: what the signal carried, and when it arrived.
// The arrival time is what a time-based staleness rule reads through
// holdContext.HeldSince.
type heldSignal struct {
	payload SignalPayload
	heldAt  time.Time
}

// NewSignalHolds returns an empty, ready-to-use store.
func NewSignalHolds() *SignalHolds {
	return &SignalHolds{held: map[string]map[SignalKind]heldSignal{}}
}

// Hold records that kind has fired for sessionID at time at, replacing any
// previous hold of the same kind — a second Stop hook for the same session
// describes the same turn ending, and its payload is the fresher one.
//
// Replacing resets the arrival time along with the payload, so a re-fired
// signal restarts any timeout its policy measures from it.
func (h *SignalHolds) Hold(sessionID string, kind SignalKind, p SignalPayload, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.holdLocked(sessionID, kind, p, at)
}

// HoldIfAbsent records kind for sessionID at time at, only if no hold of that
// kind is already in place.
//
// THE ARM-ONCE RATIONALE, stated here once for everything that depends on it.
// Hold deliberately *resets* HeldSince, which is right for a signal that
// genuinely re-fires — a second Stop hook describes a new turn ending — but
// wrong for a condition a producer merely keeps observing. Such a producer
// re-arms on every poll, and each re-arm would push a ripe rule's deadline out
// by one poll interval, so the rule could never come due. Any producer of an
// arm-then-fire policy therefore calls this, not Hold.
//
// It must stay one critical section rather than `if !Held() { Hold() }`: two
// producers racing through the gap between those two calls would both see
// "absent", and the second Hold would perform exactly the clock reset this
// method exists to prevent.
func (h *SignalHolds) HoldIfAbsent(sessionID string, kind SignalKind, p SignalPayload, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.held[sessionID][kind]; ok {
		return
	}
	h.holdLocked(sessionID, kind, p, at)
}

// holdLocked stores a hold, creating the session's inner map if needed. The
// caller must hold h.mu. Shared by Hold and HoldIfAbsent so heldSignal has one
// construction site.
func (h *SignalHolds) holdLocked(sessionID string, kind SignalKind, p SignalPayload, at time.Time) {
	if h.held[sessionID] == nil {
		h.held[sessionID] = map[SignalKind]heldSignal{}
	}
	h.held[sessionID][kind] = heldSignal{payload: p, heldAt: at}
}

// Release drops one held signal — the explicit end-of-life path, used when
// something other than the policy's own staleness rule ends the hold (a
// PostToolUse closing a permission prompt).
func (h *SignalHolds) Release(sessionID string, kind SignalKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.held[sessionID]; s != nil {
		delete(s, kind)
		if len(s) == 0 {
			delete(h.held, sessionID)
		}
	}
}

// Held reports whether kind is currently held for sessionID, without applying
// or consuming it.
func (h *SignalHolds) Held(sessionID string, kind SignalKind) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.held[sessionID][kind]
	return ok
}

// HasAny reports whether any signal at all is currently held for sessionID.
//
// It exists for scheduling, not classification (#1360). A ceiling can only be
// evaluated by a classify pass, and the daemon's periodic refresh skips
// sessions that are not working — which is every session a hook hold has
// pinned at waiting. The refresh asks this to find the few sessions it must
// revisit anyway, without re-reading the transcript of every idle session on
// the machine.
func (h *SignalHolds) HasAny(sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.held[sessionID]) > 0
}

// DropSession forgets every hold for a session, for when the session itself
// goes away.
func (h *SignalHolds) DropSession(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.held, sessionID)
}

// ReleaseTier drops every hold on sessionID whose policy declares tier, and
// reports what it dropped (#1368).
//
// This is the mechanism behind "demote the adapter to TierTranscript". Holds
// are how a tier asserts authority over time — a TierHook hold suppresses every
// lower tier for as long as it stands — so demoting a channel while leaving its
// holds in place would demote nothing at all. The session would stay pinned by
// the very channel just declared dead, and the only thing that changed would be
// a line in a diagnostics bundle.
//
// Why this is sound and not a guess: the caller only reaches here after
// observing N completed turns for the adapter with zero hook receipts. A hold
// asserted by that channel is therefore older than those N turns, because
// nothing from the channel has arrived since. The evidence has already been
// collected; this is acting on it.
//
// Releasing does not force a state. It removes a suppression, and the next
// classify pass decides from the transcript — which is exactly what
// TierTranscript means and exactly what the adapter would do if it had no hook
// channel at all. If the channel comes back, the next hook re-asserts its hold
// from scratch.
//
// Two things this API cannot check and the caller therefore owes it. First, the
// evidence above is a CALLER invariant — the domain cannot see turns or
// receipts, so a caller that reaches here without them gets a silent, confident
// wrong answer. Second, it releases every hold of the tier on this session, and
// the verdict driving it is per ADAPTER; those coincide only because a session
// belongs to one adapter and each hook receiver resolves its own transcript
// roots, so every TierHook hold on a session came from that session's adapter.
// That holds today and is worth re-checking if a TierHook-authority signal ever
// arrives on a channel that is not an adapter's own receiver.
//
// Dropping the holds rather than suppressing them is deliberate. A
// Suppress/Unsuppress pair would make recovery symmetric for free, but it
// leaves stale holds alive indefinitely for a channel that may never return and
// so needs a reaper of its own; deletion is the simpler end state, and the
// freshness guard below is the price it pays.
//
// Idempotent and cheap on the common path: a session with no holds returns nil
// without allocating, so the caller may invoke it on every pass while an
// adapter is silent rather than tracking which sessions it has already swept.
//
// now is the pass clock, injected for the same reason Overlay takes one: HeldFor
// must be measured on the transcript's virtual timeline so a recording replays
// deterministically.
func (h *SignalHolds) ReleaseTier(sessionID string, tier SignalTier, now time.Time) []SignalRelease {
	h.mu.Lock()
	defer h.mu.Unlock()

	holds := h.held[sessionID]
	if len(holds) == 0 {
		return nil
	}

	var released []SignalRelease
	// signalPolicies order, not map order: the result reaches a log and a
	// recorded lifecycle trace, and a nondeterministic order there would make
	// two identical runs produce different recordings.
	for _, policy := range signalPolicies {
		if policy.tier != tier {
			continue
		}
		hs, ok := holds[policy.kind]
		if !ok {
			continue
		}
		// A hold placed at or after `now` was asserted AFTER the caller took
		// the verdict it is acting on, so the evidence for that verdict says
		// nothing about it. The receiver runs on its own goroutine: a hook can
		// land, dispatch and place a fresh hold in the window between a classify
		// pass reading the liveness counters and reaching this sweep, and
		// dropping that hold would discard the first signal from a channel that
		// has just come back — while the next pass reports it as recovered.
		// Leaving it stands the hold up against a demotion that predates it,
		// which is the correct reading of both facts.
		if hs.heldAt.After(now) {
			continue
		}
		delete(holds, policy.kind)
		released = append(released, SignalRelease{
			Kind:    policy.kind,
			Tier:    policy.tier,
			HeldFor: now.Sub(hs.heldAt),
		})
	}

	if len(holds) == 0 {
		delete(h.held, sessionID)
	}
	return released
}

// Overlay folds every currently-valid held signal for sessionID onto m, in
// signalOrder. Stale holds are dropped without being applied; consume-once
// holds are dropped as they are applied.
//
// Call this after the metrics have been rebuilt from the transcript — which
// zeroes the transient fields these signals set — and before classification,
// which reads them.
//
// now is this pass's clock, injected rather than read here so a time-based
// policy (SignalCompactInProgress today; the Phase 5/6 grace timers next) stays
// testable and replays deterministically on the transcript's virtual timeline.
//
// Each hold runs the same four-way gate: stale drops it unapplied, an elapsed
// ceiling drops it unapplied *and* reports it, an unripe ripe leaves it
// untouched for a later pass, and otherwise it is applied (and consumed, if
// consume-once).
//
// Returns the holds dropped by their ceiling, in table order — normally none.
// Callers that ignore the result still get the expiry; what they give up is
// being able to say it happened, which for a TierHook row is the difference
// between a fix and a silent state rewrite (#1360). The daemon's caller logs
// each one and records a lifecycle.KindHoldExpired event.
//
// Note that staleness is evaluated before apply on every pass, including the
// first: a signal that is already contradicted when it arrives is discarded
// rather than applied once. That matters for a late signal (the ~6s
// idle_prompt, or a retrospective OTel span) that lands after the condition it
// describes has already ended.
func (h *SignalHolds) Overlay(sessionID string, m *SessionMetrics, now time.Time) []SignalExpiry {
	if m == nil {
		return nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	holds := h.held[sessionID]
	if len(holds) == 0 {
		return nil
	}

	var expired []SignalExpiry

	for _, policy := range signalPolicies {
		hs, ok := holds[policy.kind]
		if !ok {
			continue
		}

		c := holdContext{Metrics: m, HeldSince: hs.heldAt, Now: now, Payload: hs.payload}

		if policy.stale != nil && policy.stale(c) {
			delete(holds, policy.kind)
			continue
		}

		// The backstop, checked after stale so a hold that ended for its own
		// declared reason is never mis-reported as having run out of time.
		// >= rather than >: the deadline itself is outside the window, which
		// is what the compact row's tests have pinned since #657.
		if heldFor := c.Now.Sub(c.HeldSince); policy.ceiling > 0 && heldFor >= policy.ceiling {
			delete(holds, policy.kind)
			expired = append(expired, SignalExpiry{
				Kind:    policy.kind,
				Tier:    policy.tier,
				HeldFor: heldFor,
				Ceiling: policy.ceiling,
			})
			continue
		}

		// Not yet due: leave the hold exactly as it is. Deliberately not a
		// delete and deliberately not a consume — an unripe hold has not
		// happened yet, so there is nothing to apply and nothing to expire,
		// and consuming it here would discard the signal one pass before it
		// came due.
		if policy.ripe != nil && !policy.ripe(c) {
			continue
		}

		policy.apply(c)
		if policy.consumeOnce {
			delete(holds, policy.kind)
		}
	}

	if len(holds) == 0 {
		delete(h.held, sessionID)
	}

	return expired
}
