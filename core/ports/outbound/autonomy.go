package outbound

// AutonomySpan is one CLOSED autonomy span (#1905): an unbroken stretch of
// `working` for one session, plus the state it left `working` for.
//
// Start/End are unix seconds. Reason is one of session.AutonomyEndReasons().
type AutonomySpan struct {
	Start   int64
	End     int64
	Project string
	Session string
	Adapter string
	Model   string
	Reason  string

	// Source is empty for a span the daemon MEASURED live, and one of
	// session.AutonomySources() for a span reconstructed after the fact by
	// tools/autonomy-backfill. Absence is the live case, so every row written
	// before the back-fill existed keeps its meaning without being rewritten.
	//
	// A span with Source == session.AutonomySourceCost carries
	// session.AutonomyReasonUnknown, because its source records when a
	// session was working and never why it stopped.
	Source string

	// Kind is one of session.AutonomyKinds(): whether this run belonged to a
	// top-level session or to a subagent, or that its producer could not say.
	//
	// WRITTEN EXPLICITLY, including session.AutonomyKindUnknown — never left
	// blank to be inferred. Blank still RESOLVES to unknown
	// (session.AutonomyKindOrUnknown), because rows written before this field
	// existed have to mean something, and "top-level" is the one thing they
	// must not silently mean.
	Kind string

	// Parent is the parent session's id for a subagent run, and "" otherwise.
	// It is what makes a nested interval attributable rather than merely
	// excludable — a subagent run can be shown against the run that contains
	// it. Empty on a subagent run whose source knew it was a child but never
	// named the parent.
	Parent string

	// Running marks a run that HAS NOT ENDED. End is then the instant the run
	// was last observed still going, so Duration() is how long it has lasted
	// SO FAR — a lower bound on its own length, not a measurement of it.
	//
	// Recording only finished runs is how the feature lost the long ones
	// (#1905 recording): a three-hour run that is still going contributes
	// nothing at all, and it is exactly the run the section exists to report.
	// So it is carried, marked, and kept OUT of every percentile — see
	// buildAutonomyDurationResponse, where that choice is made and stated.
	Running bool

	// StartLowerBound marks a run whose START was not measured: Irrlicht began
	// watching a session that was already working, so the run began at or
	// BEFORE the recorded Start and Duration() is a lower bound.
	//
	// The alternative to carrying such runs is dropping them, and dropping
	// them is what produced the under-count this field exists to end: a
	// restart re-discovers every live session as "already working", so on a
	// day with ten restarts nearly every long run is one of these.
	//
	// Never set on a run whose opening transition the daemon actually saw, and
	// never set on a run recovered from the open-run journal — that start was
	// measured by the daemon that died, which is why the journal exists.
	StartLowerBound bool
}

// Duration is the span's length in seconds, floored at 0 so a clock that
// stepped backwards can never contribute a negative sample to a percentile.
func (s AutonomySpan) Duration() int64 {
	if s.End <= s.Start {
		return 0
	}
	return s.End - s.Start
}

// AutonomySpanQuery is a trailing-window read over the span log.
type AutonomySpanQuery struct {
	// Start/End bound the returned spans (unix seconds). A span is included
	// when it ENDED inside [Start, End) — a span is only recorded once it has
	// ended, so its end is the only timestamp guaranteed to exist.
	Start, End int64

	// Limit caps how many spans are returned (0 = no cap). The result's
	// Truncated flag says whether the cap bit, so a clipped strip can say so
	// instead of quietly drawing a partial window as if it were whole.
	Limit int

	// There is deliberately NO subagent filter here (#1905 recording). Every
	// run is counted, subagent runs included, because they are recorded by
	// Irrlicht itself and are part of what it did. The `Kind` and `Parent`
	// fields stay on every row — a subagent run is still identifiable as one,
	// and can still be shown against the run that contains it — but which runs
	// a window HOLDS is no longer a question the caller gets to answer
	// differently from one request to the next.
}

// AutonomySpanResult carries one window read plus the two facts the "no data"
// states need: how far back the log actually goes, and whether the read was
// clipped.
type AutonomySpanResult struct {
	// Spans are the matching spans, ordered by Start ascending.
	Spans []AutonomySpan

	// EarliestStart is the earliest start over EVERY recorded span, not just
	// the ones in the window — 0 when the log is empty. It answers "this
	// feature started collecting on <date>", which is what keeps an empty
	// 12-month view from reading as "you did nothing" (#1905).
	EarliestStart int64

	// TotalRecorded is how many spans the log holds in total, across every
	// project and every date.
	TotalRecorded int

	// Truncated reports that Limit clipped the result.
	Truncated bool

	// Provenance says how much of THIS window was reconstructed rather than
	// measured — the fact both clients need to mark a back-filled view.
	Provenance AutonomySpanProvenance

	// Kinds counts the window by run kind. Nothing is dropped for its kind any
	// more (#1905 recording), so these three now add up to the returned rows —
	// they say what the window is MADE OF rather than what was left out of it.
	Kinds AutonomySpanKinds

	// Measurement says how much of this window is not a finished, fully
	// measured run — the two facts a percentile cannot carry on its own.
	Measurement AutonomySpanMeasurement
}

// AutonomySpanMeasurement counts the runs in one window whose duration is a
// LOWER BOUND rather than a measurement (#1905 recording).
//
// Both kinds are returned, always: dropping them is what produced the
// under-count. What they must never do is pass as measured, which is why they
// are counted separately and said out loud by both clients.
type AutonomySpanMeasurement struct {
	// Running is how many of the returned runs have not ended yet.
	Running int

	// LowerBoundStart is how many of the returned runs began before Irrlicht
	// was watching, so their recorded start is the moment it started watching
	// and not the moment the run began.
	LowerBoundStart int
}

// Any reports whether the window holds a run whose duration is a lower bound —
// the single condition under which a client has something extra to say.
func (m AutonomySpanMeasurement) Any() bool { return m.Running > 0 || m.LowerBoundStart > 0 }

// AutonomySpanKinds is one window's census by run kind (#1905 subagents).
//
// Counted over every span whose end falls in the window, whatever the query
// asked for — so the same three numbers describe the window under either mode
// and a client can state what the active one leaves out.
type AutonomySpanKinds struct {
	// TopLevel is runs of sessions with no parent.
	TopLevel int

	// Subagent is runs of child sessions. Always counted and always returned
	// (#1905 recording) — they are runs Irrlicht recorded, and which ones a
	// window holds is not a per-request choice.
	Subagent int

	// Unknown is runs whose kind nothing established: rows written before the
	// classification existed, and rows the back-fill rebuilt from a source
	// carrying no parent information. ALWAYS included in Spans, and always
	// worth saying out loud, because a view that quietly folded them into
	// either of the other two would report a number nobody could check.
	Unknown int
}

// Total is every run the window holds, of any kind.
func (k AutonomySpanKinds) Total() int { return k.TopLevel + k.Subagent + k.Unknown }

// AutonomySpanProvenance summarizes how much of one window read came from
// tools/autonomy-backfill rather than from live measurement (#1905).
//
// It is computed on the same pass that reads the window, because the
// alternative — a client counting sources itself — cannot work for the
// duration chart, whose payload deliberately carries no individual spans.
type AutonomySpanProvenance struct {
	// Reconstructed is how many of the window's spans carry any source at
	// all (session.IsAutonomyReconstructed).
	Reconstructed int

	// CostDerived is the subset of Reconstructed whose source is
	// session.AutonomySourceCost — the spans whose end reason is unknown and
	// can never become known.
	CostDerived int

	// EraStarts is the earliest start on record for each PROVENANCE, keyed by
	// the row's own `source` value — so "" is the measured era, and
	// session.AutonomySources() name the reconstructed ones. Computed over the
	// WHOLE log, not the window: "everything before this date came from a
	// different source" is a claim about the log.
	//
	// Keyed by the raw field rather than by a translated label so a source
	// this build has never heard of still gets an era, and so nothing has to
	// be special-cased per source (#1905 back-fill). A source with no span on
	// record simply has no key; the map is never nil.
	EraStarts map[string]int64
}

// LiveSince is the earliest start of a MEASURED span across the whole log: the
// date before which everything on record is reconstructed.
//
// 0 when the log holds no measured span at all — a different claim from "the
// beginning of time", which is why every reader tests it for zero before
// formatting a date.
func (p AutonomySpanProvenance) LiveSince() int64 { return p.EraStarts[""] }

// AutonomySpanStore persists closed autonomy spans and reads them back over a
// trailing window. Implementations must be safe for concurrent use.
//
// Deliberately NOT served by the lifecycle recordings that back
// ConcurrencyReader: those are opt-in (--record / IRRLICHT_RECORD=1) and the
// packaged app runs without them, so a recordings-derived autonomy chart shows
// a normal user nothing while looking exactly like a chart of "you did
// nothing". This store follows the cost log instead — written unconditionally,
// pruned on the same schedule (#1905).
// It also keeps the OPEN-RUN JOURNAL — the runs that have started and not
// finished. That journal is not a convenience: it is the only thing that
// survives the daemon process, and a run's whole life is inside one daemon's
// process lifetime only for the short runs. A restart used to end every open
// run silently, so the longer a run was, the likelier it was never recorded at
// all (#1905 recording).
type AutonomySpanStore interface {
	// RecordSpan appends one closed span, and clears whatever open-run entry
	// that session had. Implementations may no-op on a span with no project or
	// a non-positive duration — but the open-run entry is cleared either way,
	// because the run is over whether or not it was worth filing.
	RecordSpan(span AutonomySpan) error

	// RecordOpenSpan records (or refreshes) ONE run that is currently under
	// way, keyed by its session. Called the instant a run opens, so a daemon
	// that dies seconds later still leaves the run recoverable.
	//
	// span.End is the instant the run was last observed alive; it moves
	// forward on every refresh and is where an unrecovered run is finally
	// closed.
	RecordOpenSpan(span AutonomySpan) error

	// SyncOpenSpans replaces the whole journal with exactly these runs.
	//
	// The authoritative reconciliation, run on the detector's refresh ticker:
	// it refreshes every live run's last-seen instant AND drops entries for
	// sessions that no longer exist, in one write, so the journal cannot
	// accumulate runs nothing will ever close.
	SyncOpenSpans(spans []AutonomySpan) error

	// OpenSpans returns every run in the journal, each with Running set and
	// End at the instant it was last observed alive.
	OpenSpans() ([]AutonomySpan, error)

	// SpansInWindow returns the spans that ended inside the query window —
	// plus the runs still in progress that overlap it — with the log-wide
	// earliest start and total count.
	SpansInWindow(q AutonomySpanQuery) (*AutonomySpanResult, error)

	// Prune drops span rows older than the given number of days.
	// Safe to call periodically (e.g. daemon startup).
	Prune(olderThanDays int) error
}
