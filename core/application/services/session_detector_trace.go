package services

import (
	"sync"
	"sync/atomic"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
)

// The per-pass decision trace (#2222), written under --record only. Every
// classify pass leaves one line (processActivityLocked), and so does every
// transition authored outside it (recordBypass). Nothing here feeds a
// decision: with d.tracer nil, nothing is built and nothing is written, and
// with it set, the recorded lifecycle events are unchanged — the trace reads
// the recorder's sequence counter and never advances it.

// passOrigin says where a classify pass came from: which entry point, and for
// an activity pass, how it got past the debounce and when onActivity took it.
// It is only read by the trace.
type passOrigin struct {
	kind       string
	debounce   string
	activityAt time.Time
}

// debouncedOrigin classifies an event the Run loop took off debouncedEvents:
// a hook handler's synthetic event, or a coalesced transcript event (or a
// background-liveness nudge, which shares the channel and is not told apart).
func debouncedOrigin(ev agent.Event) passOrigin {
	if ev.Synthetic {
		return passOrigin{kind: lifecycle.PassHook}
	}
	return passOrigin{kind: lifecycle.PassDebounced}
}

// line starts a trace line for an event this origin brought: the fields every
// pass line has, whether or not the pass ran.
func (o passOrigin) line(sessionID string, ev agent.Event) lifecycle.PassTrace {
	return lifecycle.PassTrace{
		SessionID:  sessionID,
		Pass:       o.kind,
		Debounce:   o.debounce,
		ObservedAt: stampOrNil(ev.ObservedAt),
		ActivityAt: stampOrNil(o.activityAt),
	}
}

// classifyOutcome is what classifyAndTransition decided, for the trace.
type classifyOutcome struct {
	verdict StateVerdict
	// from is the state the dwell judged candidate against: the state the pass
	// found, unless a bypass earlier in the same pass (force-ready, a
	// synthesizer) moved it.
	from          string
	candidate     string
	authoritative bool
	dwell         session.DwellDecision
	at            time.Time
}

// passTrace collects one classify pass's trace line. A nil *passTrace is the
// tracing-off case, and every method is a no-op on it.
type passTrace struct {
	line lifecycle.PassTrace
}

// beginPassTrace starts a pass's line, or returns nil when tracing is off.
// Called first in the pass, so PrevState is the state the pass found until
// classified replaces it with the state the verdict was judged against.
func (d *SessionDetector) beginPassTrace(o passOrigin, state *session.SessionState, ev agent.Event) *passTrace {
	if d.tracer == nil {
		return nil
	}
	passAt := d.nowFn()
	pt := &passTrace{line: o.line(state.SessionID, ev)}
	pt.line.PassAt, pt.line.PrevState = &passAt, state.State
	return pt
}

// eventTypeStash is SessionDetector.unlisted: per session, the event types
// read since the session's last pass line by the reads a pass decides from
// (see stashEventTypes for which those are). It lives in
// memory, like dwell and signals, because a read outside any pass — a segment
// switch handled by backfillExistingSession or onSegmentRotated (#2187) —
// reaches the session's next pass only across a Save and a Load, and the
// metrics' PassEventTypes is not persisted (production's Load decodes JSON).
type eventTypeStash struct {
	mu sync.Mutex
	m  map[string]stashedEventTypes
}

type stashedEventTypes struct {
	types []string
	count int
}

// stashEventTypes moves the event types the last metrics read left on state
// to the session's stash, for its next pass line, and clears them from the
// metrics. It is called after every read a pass decides from — switchSegment's
// and processActivityLocked's — because each read replaces the metrics' list.
func (d *SessionDetector) stashEventTypes(state *session.SessionState) {
	m := state.Metrics
	if d.tracer == nil || m == nil || m.PassEventCount == 0 {
		return
	}
	d.unlisted.mu.Lock()
	defer d.unlisted.mu.Unlock()
	if d.unlisted.m == nil {
		d.unlisted.m = make(map[string]stashedEventTypes)
	}
	cur := d.unlisted.m[state.SessionID]
	cur.types = append(cur.types, m.PassEventTypes...)
	if over := len(cur.types) - session.MaxPassEventTypes; over > 0 {
		cur.types = cur.types[over:]
	}
	cur.count += m.PassEventCount
	d.unlisted.m[state.SessionID] = cur
	m.PassEventTypes, m.PassEventCount = nil, 0
}

// drainEventTypes returns and forgets what the session's stash holds.
func (d *SessionDetector) drainEventTypes(sessionID string) ([]string, int) {
	d.unlisted.mu.Lock()
	defer d.unlisted.mu.Unlock()
	cur := d.unlisted.m[sessionID]
	delete(d.unlisted.m, sessionID)
	return cur.types, cur.count
}

// stampOrNil copies t to the heap only when it is set: taking &t of the
// parameter itself would move it there on every call, zero or not.
func stampOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	c := t
	return &c
}

// skip records that the classifier did not run on this pass, and why.
func (pt *passTrace) skip(reason string) {
	if pt == nil {
		return
	}
	pt.line.Skip = reason
}

// classified records the verdict and the dwell's decision on it.
func (pt *passTrace) classified(out classifyOutcome) {
	if pt == nil {
		return
	}
	pt.line.VerdictAt = stampOrNil(out.at)
	pt.line.PrevState = out.from
	pt.line.Verdict = &lifecycle.TraceVerdict{
		State:         out.verdict.State,
		Rule:          out.verdict.Rule,
		Tier:          out.verdict.Tier.String(),
		Authoritative: out.authoritative,
	}
	pt.line.Candidate = out.candidate
	pt.line.Dwell = &lifecycle.TraceDwell{
		Admitted:    out.dwell.Admitted,
		Held:        out.dwell.Held,
		RemainingMS: out.dwell.Remaining.Milliseconds(),
	}
}

// endPassTrace completes and writes a pass's line: the state the pass left the
// session in, and the event types read since the session's last line.
func (d *SessionDetector) endPassTrace(pt *passTrace, state *session.SessionState) {
	if pt == nil {
		return
	}
	pt.line.State = state.State
	pt.line.EventTypes, pt.line.EventCount = d.drainEventTypes(state.SessionID)
	d.emitTrace(pt.line)
}

// traceSkippedEvent writes the line of an event that reached no pass at all,
// because its session is gone (processActivity's tombstone branch).
func (d *SessionDetector) traceSkippedEvent(o passOrigin, ev agent.Event, reason string) {
	if d.tracer == nil {
		return
	}
	line := o.line(ev.SessionID, ev)
	line.Skip = reason
	d.emitTrace(line)
}

// recordBypass records a state transition authored outside the classify pass
// and traces it under site. Every such transition is recorded through here
// rather than through d.record, so none of them can be left out of the trace:
// TestRecordBypass_EveryOtherTransitionRecordGoesThroughIt holds the rest of
// the package to that.
func (d *SessionDetector) recordBypass(site string, ev lifecycle.Event) {
	ev.Seq = d.record(ev)
	d.traceBypass(site, ev)
}

// traceBypass writes a bypass transition's line. ev.Seq is the transition's
// own recorded seq, so the line joins to exactly that event, even with other
// bypasses recording concurrently; seedReevaluateOne, which records no event,
// passes the counter as it stands.
func (d *SessionDetector) traceBypass(site string, ev lifecycle.Event) {
	if d.tracer == nil {
		return
	}
	d.writeTrace(lifecycle.PassTrace{
		Seq:       ev.Seq,
		SessionID: ev.SessionID,
		Pass:      lifecycle.BypassPrefix + site,
		PrevState: ev.PrevState,
		State:     ev.NewState,
		Reason:    ev.Reason,
	})
}

// emitTrace writes a classify pass's line, stamped with the recorder's
// sequence counter as it stands: the newest recorded event's seq. Loaded,
// never added to, so tracing leaves the recording's numbering alone.
func (d *SessionDetector) emitTrace(line lifecycle.PassTrace) {
	line.Seq = d.recordedSeq()
	d.writeTrace(line)
}

// recordedSeq is the newest seq record() has assigned (0 before the first, or
// with recording off). A read: the counter belongs to record().
func (d *SessionDetector) recordedSeq() int64 {
	return atomic.LoadInt64(&d.recorderSeq)
}

// writeTrace stamps a line's ts with the wall clock — the clock record()
// stamps events.jsonl with, so a line sorts among the recording's events —
// and hands it to the tracer.
func (d *SessionDetector) writeTrace(line lifecycle.PassTrace) {
	line.Timestamp = time.Now()
	d.tracer.Trace(line)
}
