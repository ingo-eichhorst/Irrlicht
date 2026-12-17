package services

import (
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

// Debounce values for an activity pass (lifecycle.PassTrace.Debounce).
const (
	debounceImmediate = "immediate"
	debounceTerminal  = "terminal"
)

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
	pt := &passTrace{line: lifecycle.PassTrace{
		SessionID: state.SessionID,
		Pass:      o.kind,
		Debounce:  o.debounce,
		PassAt:    &passAt,
		PrevState: state.State,
	}}
	pt.line.ObservedAt = stampOrNil(ev.ObservedAt)
	pt.line.ActivityAt = stampOrNil(o.activityAt)
	return pt
}

func stampOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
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
// session in and the event types it parsed.
func (d *SessionDetector) endPassTrace(pt *passTrace, state *session.SessionState) {
	if pt == nil {
		return
	}
	pt.line.State = state.State
	if m := state.Metrics; m != nil {
		pt.line.EventTypes = append([]string(nil), m.PassEventTypes...)
		pt.line.EventCount = m.PassEventCount
	}
	d.emitTrace(pt.line)
}

// traceSkippedEvent writes the line of an event that reached no pass at all,
// because its session is gone (processActivity's tombstone branch).
func (d *SessionDetector) traceSkippedEvent(o passOrigin, ev agent.Event, reason string) {
	if d.tracer == nil {
		return
	}
	d.emitTrace(lifecycle.PassTrace{
		SessionID:  ev.SessionID,
		Pass:       o.kind,
		Debounce:   o.debounce,
		ObservedAt: stampOrNil(ev.ObservedAt),
		ActivityAt: stampOrNil(o.activityAt),
		Skip:       reason,
	})
}

// recordBypass records a state transition authored outside the classify pass
// and traces it under site. Every such transition is recorded through here
// rather than through d.record, so none of them can be left out of the trace:
// TestRecordBypass_EveryOtherTransitionRecordGoesThroughIt holds the rest of
// the package to that.
func (d *SessionDetector) recordBypass(site string, ev lifecycle.Event) {
	seq := d.record(ev)
	d.traceBypass(site, ev.SessionID, ev.PrevState, ev.NewState, ev.Reason, seq)
}

// traceBypass writes a bypass transition's line. seq is the transition's own
// recorded seq, so the line joins to exactly that event; seedReevaluateOne,
// which records no event, passes the counter as it stands.
func (d *SessionDetector) traceBypass(site, sessionID, prev, next, reason string, seq int64) {
	if d.tracer == nil {
		return
	}
	d.writeTrace(lifecycle.PassTrace{
		Seq:       seq,
		SessionID: sessionID,
		Pass:      lifecycle.BypassPrefix + site,
		PrevState: prev,
		State:     next,
		Reason:    reason,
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
