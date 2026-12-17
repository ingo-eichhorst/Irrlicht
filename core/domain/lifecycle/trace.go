package lifecycle

import "time"

// PassTrace is one line of the per-pass decision trace (#2222): what one
// evaluation of one session decided, and why. The daemon writes it only under
// --record, to <recordings>/trace/<recording-stem>.jsonl, never into the
// recording itself — a new Kind in events.jsonl would change every replay
// golden, and the trace is a diagnostic, not an observable.
//
// Where Event records the edges, PassTrace records the decisions, including
// the ones that publish nothing: a pass the #1366 waiting-exit dwell holds
// back, a pass whose verdict agrees with the current state, and a pass the
// classifier skips. ClassifierInputs stays edge-only on Event; this type is
// where the non-edge passes are kept.
//
// Each line is one of two shapes, told apart by Pass:
//
//   - a classify pass (PassActivity, PassDebounced, PassHook, PassRefreshTick):
//     the hop stamps, the event types the pass parsed, the verdict and the
//     dwell decision, or Skip with no verdict;
//   - a transition authored outside the classify pass, Pass = BypassPrefix +
//     its site: PrevState, State and Reason, and nothing else.
type PassTrace struct {
	// Seq is the recorder's sequence counter as this line was written — the
	// seq of the newest events.jsonl event written before it. It is read, not
	// advanced, so the recording's own numbering stays exactly what it was
	// without the trace; a line joins to the events whose seq is <= its own.
	Seq       int64     `json:"seq"`
	Timestamp time.Time `json:"ts"`
	SessionID string    `json:"session_id"`
	Pass      string    `json:"pass"`

	// Debounce says how an activity pass got past the 2 s debounce:
	// "immediate" (first event of a window) or "terminal" (turn-end fast
	// path). Empty on every other pass; a debounced pass IS the coalesced one.
	Debounce string `json:"debounce,omitempty"`

	// Hop stamps. ObservedAt is when the transcript watcher emitted the event
	// the pass runs on (absent for hook, refresh-tick and nudge passes, which
	// have no such event); ActivityAt is when onActivity took it (activity
	// passes only — a coalesced pass runs later from the debounce timer, so
	// its ObservedAt to PassAt gap IS the debounce); PassAt is when the pass
	// started under the session-state lock; VerdictAt is the classify clock
	// the dwell measured against. ObservedAt is the watcher's wall clock; the
	// other three are the detector's pass clock, which is the wall clock in
	// the daemon (a test may substitute a virtual one). Timestamp is the wall
	// clock at write time, the clock events.jsonl's ts uses.
	ObservedAt *time.Time `json:"observed_at,omitempty"`
	ActivityAt *time.Time `json:"activity_at,omitempty"`
	PassAt     *time.Time `json:"pass_at,omitempty"`
	VerdictAt  *time.Time `json:"verdict_at,omitempty"`

	// EventTypes are the types of the transcript events this line's pass is
	// the first to see, oldest first: the newest 64 of them
	// (session.MaxPassEventTypes) when there were more, and EventCount says
	// how many there were. Normally the pass read them itself. A rolling
	// transcript's segment switch handled outside any pass (#2187) reads the
	// old segment's unread tail, and the session's next pass line lists what
	// it found, because that is the pass those events decide. Two reads are
	// listed on no line: a new session's first read, which its bypass:new-session
	// line decides from, and the startup re-evaluation's (bypass:seed-reeval).
	// Skipped (non-substantive) lines are not events and are not listed.
	EventTypes []string `json:"event_types,omitempty"`
	EventCount int      `json:"event_count,omitempty"`

	// Skip names why the classifier did not run on this pass; Verdict and
	// Dwell are then absent.
	Skip string `json:"skip,omitempty"`

	// PrevState is the state the pass found or, on a classified line, the
	// state the dwell judged Candidate against. The two differ when a bypass
	// earlier in the same pass (force-ready, a synthesizer) moved the state;
	// that bypass's own line precedes this one and starts from the found state.
	PrevState string        `json:"prev_state,omitempty"`
	Verdict   *TraceVerdict `json:"verdict,omitempty"`
	// Candidate is the state the pass proposed after the parent-child hold
	// and the same-pass synthesizers had their say — what the dwell judged.
	Candidate string      `json:"candidate,omitempty"`
	Dwell     *TraceDwell `json:"dwell,omitempty"`
	// State is the session's state when the pass ended.
	State string `json:"state,omitempty"`
	// Reason is a bypass line's transition reason.
	Reason string `json:"reason,omitempty"`
}

// TraceVerdict is the classifier's verdict on a pass: the deciding rule and its
// authority tier, and whether the pass was authoritative enough to skip the
// dwell (isAuthoritativePass).
type TraceVerdict struct {
	State         string `json:"state"`
	Rule          string `json:"rule,omitempty"`
	Tier          string `json:"tier,omitempty"`
	Authoritative bool   `json:"authoritative"`
}

// TraceDwell is the #1366 publication gate's decision on a pass. Admitted is
// whether the candidate was published; Held is whether it is serving the
// waiting-exit dwell, with RemainingMS of it left.
type TraceDwell struct {
	Admitted    bool  `json:"admitted"`
	Held        bool  `json:"held,omitempty"`
	RemainingMS int64 `json:"remaining_ms,omitempty"`
}

// The classify-pass kinds a trace line names in Pass.
const (
	// PassActivity runs from onActivity on a transcript event.
	PassActivity = "activity"
	// PassDebounced runs from the debounce timer on the coalesced event, or
	// from a background-liveness nudge.
	PassDebounced = "debounced"
	// PassHook runs on a hook handler's synthetic activity event.
	PassHook = "hook"
	// PassRefreshTick runs from the 5 s stale-session refresh.
	PassRefreshTick = "refresh-tick"
)

// Debounce values of an activity pass.
const (
	// DebounceImmediate: no pass ran for the session within the debounce
	// window, so this one ran at once.
	DebounceImmediate = "immediate"
	// DebounceTerminal: a turn-ending event, which skips the debounce.
	DebounceTerminal = "terminal"
)

// BypassPrefix starts the Pass of a transition authored outside the classify
// pass; the site's name follows it, e.g. "bypass:force-ready".
const BypassPrefix = "bypass:"

// Skip reasons.
const (
	// SkipNoSubstantiveActivity: every transcript line the pass read was
	// non-substantive (SessionMetrics.NoSubstantiveActivity, #329).
	SkipNoSubstantiveActivity = "no_substantive_activity"
	// SkipSessionDeleted: the event's session had been torn down, so the
	// event was dropped before any pass ran.
	SkipSessionDeleted = "session_deleted"
)
