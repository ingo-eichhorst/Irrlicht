package notify

import (
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestStormInvariants drives random event storms through the engine and
// grades the emitted pushes against an independent oracle (arc42 §8.7). The
// seed is fixed so a failure reproduces; the failure message prints the
// config and the full event/tick sequence.
//
// Generator axes (each varied independently, so a blind spot on one axis is
// not shared by the others — the hookjson splicer's widened-generator
// lesson):
//   - session count: 1–6 base ids, growing as rekeys mint fresh ids;
//   - subagent ratio: ~1 in 4 base ids carries a fixed ParentID (parents
//     never flip mid-stream — on the real wire parentage is fixed at
//     creation by the transcript path, see events.md);
//   - event-kind mix: updates dominate, plus deletes, rekeys (to fresh ids
//     AND onto existing ids, forcing merges), daemon flaps on two ids, and
//     malformed frames (empty ids, unknown kinds — wire input is untrusted);
//   - state jumps: legal and illegal alike, drawn uniformly, plus an
//     unknown state name and explicit duplicate same-state updates;
//   - time steps: zero, small, clustered one millisecond around each of the
//     HoldDown / BurstWindow / Cooldown / DaemonGrace boundaries, and far
//     beyond them;
//   - flap bursts: several distinct sessions driven working→waiting within
//     milliseconds (the R3 "ten flapping sessions" scenario) — without this
//     axis the burst threshold is crossed almost never and the summary arm
//     of the oracle grades nothing;
//   - interleaved Ticks at irregular times, under two configs (the §8.4
//     defaults and a shrunk one that packs many timer firings per storm).
func TestStormInvariants(t *testing.T) {
	runStorms(t, 20260814, 2000)
}

// TestStormSweep is the multi-seed local sweep run before changing the
// engine; it is opt-in so the committed suite stays fast.
func TestStormSweep(t *testing.T) {
	if os.Getenv("NOTIFY_STORM_SWEEP") == "" {
		t.Skip("set NOTIFY_STORM_SWEEP=1 for the larger multi-seed sweep")
	}
	for _, seed := range []int64{1, 2, 3} {
		runStorms(t, seed, 8000)
	}
}

func runStorms(t *testing.T, seed int64, iterations int) {
	rng := rand.New(rand.NewSource(seed))
	for i := 0; i < iterations; i++ {
		runStorm(t, rng, seed, i)
	}
}

// fastConfig shrinks every timing knob so a few dozen steps cross many
// boundaries; TTLs are distinct oddball values so a swapped constant cannot
// hide behind an equal one.
func fastConfig() Config {
	return Config{
		HoldDown:       50 * time.Millisecond,
		Cooldown:       800 * time.Millisecond,
		BurstWindow:    300 * time.Millisecond,
		BurstThreshold: 2,
		TTLWaiting:     111 * time.Second,
		TTLReady:       222 * time.Second,
		TTLError:       444 * time.Second,
		TTLDaemon:      333 * time.Second,
		DaemonGrace:    400 * time.Millisecond,
	}
}

func randDelta(rng *rand.Rand, cfg Config) time.Duration {
	const eps = time.Millisecond
	anchors := []time.Duration{
		0,
		time.Duration(rng.Intn(50)) * time.Millisecond,
		cfg.HoldDown - eps, cfg.HoldDown, cfg.HoldDown + eps,
		cfg.BurstWindow - eps, cfg.BurstWindow, cfg.BurstWindow + eps,
		cfg.Cooldown - eps, cfg.Cooldown, cfg.Cooldown + eps,
		cfg.DaemonGrace - eps, cfg.DaemonGrace, cfg.DaemonGrace + eps,
		5 * cfg.Cooldown,
	}
	return anchors[rng.Intn(len(anchors))]
}

func runStorm(t *testing.T, rng *rand.Rand, seed int64, iter int) {
	t.Helper()
	s := newStorm(t, rng, seed, iter)
	steps := 20 + rng.Intn(41)
	for n := 0; n < steps; n++ {
		s.now = s.now.Add(randDelta(rng, s.cfg))
		s.step(n)
	}
}

// storm is one generated event sequence: the engine under test, the oracle
// that grades it, and the generator state the steps draw from.
type storm struct {
	t    *testing.T
	rng  *rand.Rand
	seed int64
	iter int
	cfg  Config
	eng  *Engine
	o    *stormOracle

	universe []string
	parentOf map[string]string
	rekeyed  int

	start time.Time
	now   time.Time
	log   []string
}

func newStorm(t *testing.T, rng *rand.Rand, seed int64, iter int) *storm {
	t.Helper()
	cfg := DefaultConfig()
	if rng.Intn(2) == 0 {
		cfg = fastConfig()
	}
	base := 1 + rng.Intn(6)
	universe := make([]string, 0, base+8)
	parentOf := map[string]string{}
	for i := 0; i < base; i++ {
		id := fmt.Sprintf("s%d", i)
		universe = append(universe, id)
		if rng.Intn(4) == 0 {
			parentOf[id] = "parent-of-" + id
		}
	}
	start := time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC)
	return &storm{
		t: t, rng: rng, seed: seed, iter: iter,
		cfg: cfg, eng: New(cfg), o: newStormOracle(cfg),
		universe: universe, parentOf: parentOf,
		start: start, now: start,
	}
}

func (s *storm) fail(format string, args ...any) {
	s.t.Helper()
	s.t.Fatalf("storm seed=%d iteration=%d: %s\ncfg: %+v\nsequence:\n%s",
		s.seed, s.iter, fmt.Sprintf(format, args...), s.cfg, strings.Join(s.log, "\n"))
}

// record adds one line to the sequence a failure prints.
func (s *storm) record(desc string) {
	s.log = append(s.log, fmt.Sprintf("t=%-12s %s", s.now.Sub(s.start), desc))
}

// afterCall grades what one engine call emitted.
func (s *storm) afterCall(pushes []Push) {
	if len(pushes) > 0 {
		s.log = append(s.log, fmt.Sprintf("   -> %d push(es): %+v", len(pushes), pushes))
	}
	s.o.checkPushes(s.fail, pushes, s.now)
	// After firing due timers at now, every remaining timer is strictly
	// in the future — a NextWake at or before now means fireDue missed
	// one.
	if wake, ok := s.eng.NextWake(); ok && !wake.After(s.now) {
		s.fail("NextWake %v not after now %v", wake, s.now)
	}
}

func (s *storm) handle(desc string, ev Event) {
	s.record(desc)
	pushes := s.eng.Handle(ev, s.now)
	s.afterCall(pushes)
	s.o.applyEvent(ev, s.now)
}

// anyID draws one of the ids the storm has used so far.
func (s *storm) anyID() string {
	return s.universe[s.rng.Intn(len(s.universe))]
}

// step rolls the event kind for step n and plays it.
func (s *storm) step(n int) {
	switch roll := s.rng.Intn(100); {
	case roll < 55:
		s.sessionUpdate()
	case roll < 63:
		id := s.anyID()
		s.handle("delete "+id, Event{Kind: EventSessionDelete, SessionID: id})
	case roll < 70:
		s.rekey()
	case roll < 78:
		s.flapBurst(n)
	case roll < 86:
		s.daemonFlap()
	case roll < 90:
		s.malformedFrame()
	default:
		s.record("tick")
		s.afterCall(s.eng.Tick(s.now))
	}
}

func (s *storm) sessionUpdate() {
	id := s.anyID()
	var st State
	if rec, known := s.o.sessions[id]; known && s.rng.Intn(4) == 0 {
		st = rec.state // explicit duplicate same-state update
	} else {
		jumps := append(allStates, State("compacting"))
		st = jumps[s.rng.Intn(len(jumps))]
	}
	label := "L-" + id
	if s.rng.Intn(3) == 0 {
		label = ""
	}
	ev := Event{Kind: EventSessionUpdate, SessionID: id, ParentID: s.parentOf[id], State: st, Label: label, Project: "proj"}
	s.handle(fmt.Sprintf("update %s state=%s parent=%q label=%q", id, st, ev.ParentID, label), ev)
}

func (s *storm) rekey() {
	// Old ids are drawn from the non-subagent pool: parentage never
	// flips on the real wire, and letting a moved record change
	// parent under an id's fixed ParentID would make I1's "at push
	// time" ambiguous inside a single call.
	old := s.anyID()
	if s.parentOf[old] != "" {
		return
	}
	var target string
	if s.rng.Intn(5) < 3 {
		target = fmt.Sprintf("r%d", s.rekeyed)
		s.rekeyed++
		s.universe = append(s.universe, target)
	} else {
		target = s.anyID()
	}
	s.handle(fmt.Sprintf("rekey %s -> %s", old, target), Event{Kind: EventRekey, OldSessionID: old, SessionID: target})
}

// flapBurst drives distinct sessions, starting at the offset-th, to waiting
// almost at once.
func (s *storm) flapBurst(offset int) {
	for i := 0; i < 3+s.rng.Intn(4) && i < len(s.universe); i++ {
		id := s.universe[(offset+i)%len(s.universe)]
		s.now = s.now.Add(time.Duration(s.rng.Intn(3)) * time.Millisecond)
		ev := Event{Kind: EventSessionUpdate, SessionID: id, ParentID: s.parentOf[id], State: StateWorking, Label: "L-" + id}
		s.handle(fmt.Sprintf("burst update %s state=working parent=%q", id, ev.ParentID), ev)
		ev.State = StateWaiting
		s.handle(fmt.Sprintf("burst update %s state=waiting parent=%q", id, ev.ParentID), ev)
	}
}

func (s *storm) daemonFlap() {
	daemons := []string{"d0", "d1"}
	id := daemons[s.rng.Intn(len(daemons))]
	if s.rng.Intn(2) == 0 {
		s.handle("daemon down "+id, Event{Kind: EventDaemonDown, DaemonID: id, DaemonLabel: "mac-" + id})
	} else {
		s.handle("daemon up "+id, Event{Kind: EventDaemonUp, DaemonID: id, DaemonLabel: "mac-" + id})
	}
}

func (s *storm) malformedFrame() {
	garbage := []Event{
		{Kind: EventKind("bogus"), SessionID: "s0"},
		{Kind: EventSessionUpdate, State: StateWaiting},
		{Kind: EventRekey, SessionID: "x"},
		{Kind: EventRekey, OldSessionID: "x"},
		{Kind: EventDaemonDown},
		{Kind: EventDaemonUp},
	}
	ev := garbage[s.rng.Intn(len(garbage))]
	s.handle(fmt.Sprintf("garbage kind=%s", ev.Kind), ev)
}

// stormOracle is an independent trace grader: it keeps just enough
// bookkeeping to judge every emitted push, and never re-implements the
// decision pipeline — a push the engine wrongly suppresses is the table
// tests' business, a push it wrongly emits is caught here.
type stormOracle struct {
	cfg      Config
	sessions map[string]*oracleSession
	everSeen map[string]bool
	daemons  map[string]*oracleDaemon
	// pushTimes holds session-kind push times for the sliding-window bound.
	pushTimes []time.Time
}

// oracleIdentity survives rekeys: cooldown invariants bind the union of ids
// a session has carried, not the current spelling.
type oracleIdentity struct {
	lastWaitingPush time.Time
	lastReadyPush   time.Time
	lastErrorPush   time.Time
}

type oracleSession struct {
	ident   *oracleIdentity
	state   State
	stateAt time.Time
	parent  string
}

type oracleDaemon struct {
	downSince   time.Time // zero = up
	bannerShown bool
}

func newStormOracle(cfg Config) *stormOracle {
	return &stormOracle{
		cfg:      cfg,
		sessions: map[string]*oracleSession{},
		everSeen: map[string]bool{},
		daemons:  map[string]*oracleDaemon{},
	}
}

// checkPushes grades one call's pushes against the model as it stood BEFORE
// the call's event is applied. That is sound on both push sources: due-timer
// pushes chronologically precede the event, and the event-driven session
// pushes (the waiting and error edges) require a session already known
// before the event.
//
// It is also why neither of those two edges is graded against rec.state the
// way the ready edge is: ready is fired by a timer, so the model already
// holds StateReady when its push is checked, while waiting and error are
// fired by the very event the model has not applied yet. That the error edge
// is not held down is asserted directly, in TestErrorIsNotHeldDown.
func (o *stormOracle) checkPushes(fail func(string, ...any), pushes []Push, now time.Time) {
	for i, p := range pushes {
		if p.Payload.Version != payloadVersion {
			fail("push %d: payload version %d", i, p.Payload.Version)
		}
		if p.Payload.At != now.Unix() {
			fail("push %d: At %d, want %d", i, p.Payload.At, now.Unix())
		}
		switch p.Payload.Kind {
		case PushSession:
			o.checkSessionPush(fail, i, p, now)
		case PushSummary:
			o.checkSummaryPush(fail, i, p)
		case PushDaemonDown:
			o.checkDaemonDownPush(fail, i, p, now)
		case PushDaemonUp:
			o.checkDaemonUpPush(fail, i, p)
		default:
			fail("push %d: unknown push kind %q", i, p.Payload.Kind)
		}
	}
}

func (o *stormOracle) checkDaemonDownPush(fail func(string, ...any), i int, p Push, now time.Time) {
	d := o.daemons[p.Payload.DaemonID]
	if d == nil || d.downSince.IsZero() {
		fail("push %d: I7: daemon_down for %q which is not down", i, p.Payload.DaemonID)
	}
	if now.Sub(d.downSince) < o.cfg.DaemonGrace {
		fail("push %d: I7: daemon_down after %v, grace is %v", i, now.Sub(d.downSince), o.cfg.DaemonGrace)
	}
	if p.TTL != o.cfg.TTLDaemon || p.Urgency != UrgencyNormal || !p.Renotify || p.Topic != "daemon:"+p.Payload.DaemonID {
		fail("push %d: I8: daemon_down headers wrong: %+v", i, p)
	}
	d.bannerShown = true
}

func (o *stormOracle) checkDaemonUpPush(fail func(string, ...any), i int, p Push) {
	d := o.daemons[p.Payload.DaemonID]
	if d == nil || !d.bannerShown {
		fail("push %d: daemon_up with no outstanding banner for %q", i, p.Payload.DaemonID)
	}
	if p.TTL != o.cfg.TTLDaemon || p.Urgency != UrgencyNormal || p.Renotify || p.Topic != "daemon:"+p.Payload.DaemonID {
		fail("push %d: I8: daemon_up headers wrong (Renotify must be false): %+v", i, p)
	}
	d.bannerShown = false
}

func (o *stormOracle) checkSessionPush(fail func(string, ...any), i int, p Push, now time.Time) {
	id := p.Payload.SessionID
	rec := o.sessions[id]
	if rec == nil {
		fail("push %d: I6: session push for %q, unseen or deleted", i, id)
		return
	}
	if rec.parent != "" {
		fail("push %d: I1: session push for subagent %q (parent %q)", i, id, rec.parent)
	}
	edge := p.Payload.State
	if edge == StateWorking {
		fail("push %d: I2: session push with state working", i)
	}
	if edge != StateWaiting && edge != StateReady && edge != StateError {
		fail("push %d: session push on a non-edge state %q", i, edge)
		return
	}
	if edge == StateReady {
		if rec.state != StateReady || now.Sub(rec.stateAt) < o.cfg.HoldDown {
			fail("push %d: I3: ready push for %q ready only %v (hold-down %v, state %q)",
				i, id, now.Sub(rec.stateAt), o.cfg.HoldDown, rec.state)
		}
	}
	var last time.Time
	switch edge {
	case StateReady:
		last = rec.ident.lastReadyPush
	case StateError:
		last = rec.ident.lastErrorPush
	default:
		last = rec.ident.lastWaitingPush
	}
	if !last.IsZero() && now.Sub(last) < o.cfg.Cooldown {
		fail("push %d: I4: %s push for %q only %v after the last (cooldown %v)", i, edge, id, now.Sub(last), o.cfg.Cooldown)
	}
	switch edge {
	case StateReady:
		rec.ident.lastReadyPush = now
	case StateError:
		rec.ident.lastErrorPush = now
	default:
		rec.ident.lastWaitingPush = now
	}

	o.checkBurstBound(fail, i, now)
	o.checkSessionHeaders(fail, i, edge, p)
}

// checkBurstBound grades one session push against the sliding-window bound
// and records it.
func (o *stormOracle) checkBurstBound(fail func(string, ...any), i int, now time.Time) {
	inWindow := 1
	for _, pt := range o.pushTimes {
		if now.Sub(pt) < o.cfg.BurstWindow {
			inWindow++
		}
	}
	if inWindow > o.cfg.BurstThreshold {
		fail("push %d: I5: %d session pushes inside one %v window (threshold %d)", i, inWindow, o.cfg.BurstWindow, o.cfg.BurstThreshold)
	}
	o.pushTimes = append(o.pushTimes, now)
}

func (o *stormOracle) checkSessionHeaders(fail func(string, ...any), i int, edge State, p Push) {
	wantTTL, wantUrgency := o.cfg.TTLWaiting, UrgencyHigh
	switch edge {
	case StateReady:
		wantTTL, wantUrgency = o.cfg.TTLReady, UrgencyNormal
	case StateError:
		wantTTL = o.cfg.TTLError
	}
	if p.TTL != wantTTL || p.Urgency != wantUrgency || !p.Renotify || p.Topic != p.Payload.SessionID {
		fail("push %d: I8: %s push headers wrong: %+v", i, edge, p)
	}
}

func (o *stormOracle) checkSummaryPush(fail func(string, ...any), i int, p Push) {
	// The oracle cannot see cooldown-surviving candidates that were absorbed
	// into summaries, so the "distinct ids in the window" bound is graded
	// against its sound over-approximation: every id the trace has seen.
	if p.Payload.Count < 1 || p.Payload.Count > len(o.everSeen) {
		fail("push %d: I6: summary count %d outside 1..%d", i, p.Payload.Count, len(o.everSeen))
	}
	if len(p.Payload.Sessions) > maxSummarySessions {
		fail("push %d: summary carries %d labels, cap is %d", i, len(p.Payload.Sessions), maxSummarySessions)
	}
	if !sort.StringsAreSorted(p.Payload.Sessions) {
		fail("push %d: summary labels not sorted: %v", i, p.Payload.Sessions)
	}
	if p.TTL != o.cfg.TTLWaiting || p.Urgency != UrgencyHigh || p.Topic != summaryTopic {
		fail("push %d: I8: summary headers wrong: %+v", i, p)
	}
}

// applyEvent mirrors the engine's record bookkeeping — sighting, state,
// parent, delete, rekey move/merge, daemon up/down — with the same ignore
// rules for malformed input.
func (o *stormOracle) applyEvent(ev Event, now time.Time) {
	switch ev.Kind {
	case EventSessionUpdate:
		o.applyUpdate(ev, now)
	case EventSessionDelete:
		delete(o.sessions, ev.SessionID)
	case EventRekey:
		o.applyRekey(ev)
	case EventDaemonDown:
		o.applyDaemonDown(ev, now)
	case EventDaemonUp:
		o.applyDaemonUp(ev)
	}
}

func (o *stormOracle) applyUpdate(ev Event, now time.Time) {
	if ev.SessionID == "" {
		return
	}
	o.everSeen[ev.SessionID] = true
	rec := o.sessions[ev.SessionID]
	if rec == nil {
		o.sessions[ev.SessionID] = &oracleSession{ident: &oracleIdentity{}, state: ev.State, stateAt: now, parent: ev.ParentID}
		return
	}
	rec.parent = ev.ParentID
	if ev.State != rec.state {
		rec.state, rec.stateAt = ev.State, now
	}
}

func (o *stormOracle) applyRekey(ev Event) {
	if ev.OldSessionID == "" || ev.SessionID == "" || ev.OldSessionID == ev.SessionID {
		return
	}
	old := o.sessions[ev.OldSessionID]
	if old == nil {
		return
	}
	delete(o.sessions, ev.OldSessionID)
	o.everSeen[ev.SessionID] = true
	dst := o.sessions[ev.SessionID]
	if dst == nil {
		o.sessions[ev.SessionID] = old
		return
	}
	mergeOracleSession(dst, old)
}

// mergeOracleSession mirrors the engine's merge: newer state wins (tie keeps
// the destination), same-state strands date the run from the earlier change,
// cooldown stamps take the per-edge max.
func mergeOracleSession(dst, old *oracleSession) {
	switch {
	case old.state == dst.state:
		if old.stateAt.Before(dst.stateAt) {
			dst.stateAt = old.stateAt
		}
	case old.stateAt.After(dst.stateAt):
		dst.state, dst.stateAt = old.state, old.stateAt
	}
	if old.ident.lastWaitingPush.After(dst.ident.lastWaitingPush) {
		dst.ident.lastWaitingPush = old.ident.lastWaitingPush
	}
	if old.ident.lastReadyPush.After(dst.ident.lastReadyPush) {
		dst.ident.lastReadyPush = old.ident.lastReadyPush
	}
	if old.ident.lastErrorPush.After(dst.ident.lastErrorPush) {
		dst.ident.lastErrorPush = old.ident.lastErrorPush
	}
}

func (o *stormOracle) applyDaemonDown(ev Event, now time.Time) {
	if ev.DaemonID == "" {
		return
	}
	d := o.daemons[ev.DaemonID]
	if d == nil {
		d = &oracleDaemon{}
		o.daemons[ev.DaemonID] = d
	}
	if d.downSince.IsZero() {
		d.downSince = now
	}
}

func (o *stormOracle) applyDaemonUp(ev Event) {
	if ev.DaemonID == "" {
		return
	}
	d := o.daemons[ev.DaemonID]
	if d == nil {
		o.daemons[ev.DaemonID] = &oracleDaemon{}
		return
	}
	d.downSince = time.Time{}
}
