package filesystem

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// concurrencyProjectResolver is the narrow git-aware project-name resolution
// ConcurrencyTracker needs to fold worktree sessions (.claude/worktrees/<N>-
// <slug>/, created by the ir:exec skill per GitHub issue) into their real repo
// instead of keying them as their own separate project (issue #1046).
// *git.Adapter already satisfies this structurally. nil is valid (falls back
// to a bare basename, i.e. pre-#1046 behavior) so every recordings-dir-only
// test fixture can omit it.
type concurrencyProjectResolver interface {
	GetProjectName(ctx context.Context, dir string) (name string, answered bool)
}

// noGitBudget is the context this tracker's one git read runs under: a
// deliberately absent aggregate deadline, named so the absence is reviewable
// rather than inferred (#1563, the shape #1529's noAggregateBudget established).
//
// It is the services twin's argument in its weakest and therefore easiest form:
// there is nothing here to aggregate. resolveProject makes exactly ONE git call
// per distinct CWD, memoised for the daemon's lifetime on success and behind a
// TTL on a non-answer, so no sequence of calls exists for a budget to span. The
// per-call ceiling the adapter derives from this (gitTimeout, 5s) is the whole
// bound and is unchanged.
//
// It is spelled here rather than imported from application/services because
// core/architecture_test.go forbids an adapter from importing that layer — and
// because a package-local helper is what core/architecture_shellout_test.go can
// resolve: a shared one in pkg/ would be invisible to that rule, so handing it
// straight to exec.CommandContext would stop being caught.
func noGitBudget() context.Context { return context.Background() }

// ConcurrencyTracker reconstructs concurrent-agent counts over time from the
// lifecycle recordings irrlichd writes under <dataDir>/recordings when started
// with --record (issue #751, History tab Phase 3). It is read-only — it never
// writes the recordings dir — and is the recordings analog of CostTracker's
// CostSeries over the cost dir. One instance is constructed at daemon startup
// and reused for every chart=agents/chart=state request, which is what makes
// resolveCache (below) an effective cross-request cache rather than a
// per-request one.
type ConcurrencyTracker struct {
	dir string
	git concurrencyProjectResolver

	// resolveMu guards resolveCache: chart=agents/state can be requested
	// concurrently (dashboard polling + a manual refresh), and this tracker
	// instance is shared across every request.
	resolveMu    sync.Mutex
	resolveCache map[string]string // raw CWD -> resolved project name

	// unresolvedUntil is the NEGATIVE cache: raw CWD -> when its non-answer
	// stops being reused. It is separate from resolveCache because the two
	// have opposite lifetimes, and that asymmetry is the whole point.
	//
	// A resolved project is effectively permanent (#1049) — a historical
	// session's working directory does not change repos after the fact — so
	// resolveCache never expires. A NON-answer is the opposite: it says
	// nothing about the directory, only that one probe did not run, so
	// caching it forever would make a transient git failure permanent.
	//
	// Caching it for NOTHING is just as wrong, and that is the version #1543
	// shipped first. resolveProject is called once per recording EVENT, not
	// once per distinct cwd, and loadTimelines re-scans every recording file
	// on every request — so skipping the cache entirely costs one `git
	// rev-parse` per event, each up to the git adapter's 5s ceiling, while
	// holding resolveMu, on an endpoint the dashboard polls. #1049's comment
	// measured the uncached pathology at "~20s+ … for every distinct
	// historical CWD"; per event it is that multiplied again.
	unresolvedUntil map[string]time.Time

	// clock is nil in production; a test replaces it to drive unresolvedTTL
	// without sleeping.
	clock func() time.Time
}

// unresolvedTTL bounds how long a non-answer is reused before the probe is
// retried. Short enough that a git outage self-heals within one dashboard poll
// cycle, long enough that one unreadable repo costs one probe per request
// rather than one per event.
const unresolvedTTL = 30 * time.Second

// NewConcurrencyTrackerWithDir returns a reader rooted at the given recordings
// directory. The daemon passes the same dir the recorder writes to (see
// resolveRecordingsDir), so reads and writes can't drift. git resolves each
// event's raw CWD to its git repo's project name (issue #1046); pass nil to
// fall back to a bare filepath.Base(cwd).
func NewConcurrencyTrackerWithDir(dir string, git concurrencyProjectResolver) *ConcurrencyTracker {
	return &ConcurrencyTracker{
		dir:             dir,
		git:             git,
		resolveCache:    make(map[string]string),
		unresolvedUntil: make(map[string]time.Time),
	}
}

// Dir returns the recordings directory this reader scans.
func (t *ConcurrencyTracker) Dir() string { return t.dir }

// stateChange is one (timestamp, state) point in a session's reconstructed
// state timeline.
type stateChange struct {
	ts    int64
	state string // any session.CanonicalStates() value
}

// sessionTimeline accumulates one session's state transitions and project label
// while recordings are scanned. transitions are appended in scan order and
// sorted by ts before use; lastEventTS bounds a session that is still active at
// the end of the recording (no process_exited / transcript_removed) so it isn't
// counted as alive forever.
type sessionTimeline struct {
	project     string
	lastEventTS int64
	transitions []stateChange
}

// interval is a half-open [enter, exit) span during which a session is active
// (working or waiting). A session contributes +1 to concurrency over it.
type interval struct {
	enter int64
	exit  int64
}

// concurrencyActive reports whether a state counts toward concurrency: an agent
// is "concurrent" while working or waiting, and stops once it goes ready
// (process exited / cancelled / transcript removed) — #751 read literally,
// back when those three were the whole vocabulary.
//
// `error` is NOT active, and that is a settled decision rather than an
// oversight of #1798's fourth state (events.md; #1801). Nothing clears a
// session error until the next successful turn, so an errored session counted
// here would inflate the concurrency metric for the whole rest of its life —
// the failure mode is permanent, not transient.
//
// This is one half of a partition whose other half is
// session.SessionState.HasWorkInFlight ("is more work coming?"), where an
// errored-but-retrying session DOES count. The two cannot be one function and
// this one cannot read the error detail even if it wanted to: it is handed a
// bare state string off a persisted timeline that carries no SessionError at
// all. Read HasWorkInFlight's doc before merging them.
func concurrencyActive(state string) bool {
	return state == session.StateWorking || state == session.StateWaiting
}

// resolveProject derives a project label for a raw CWD, preferring git-root
// resolution (folding a worktree session into its parent repo, issue #1046)
// when a resolver is available, falling back to a bare basename otherwise
// (nil resolver, or a directory GetProjectName itself can't resolve to a git
// repo). Resolutions are cached on the tracker for its whole lifetime (issue
// #1049): a git-backed resolution shells out to `git rev-parse`, and this
// endpoint is polled repeatedly by the dashboard — caching only within one
// request meant every poll re-ran that subprocess for every distinct
// historical CWD ever recorded (~20s+ once a recordings dir accumulates a few
// hundred of them). A CWD's resolved project is effectively permanent (a
// historical session's working directory doesn't change repos after the
// fact), so caching for the daemon's lifetime is safe.
func (t *ConcurrencyTracker) resolveProject(cwd string) string {
	if cwd == "" {
		return ""
	}
	t.resolveMu.Lock()
	defer t.resolveMu.Unlock()
	if cached, ok := t.resolveCache[cwd]; ok {
		return cached
	}
	p := filepath.Base(cwd)
	if t.git != nil {
		// A recent non-answer is reused rather than re-probed — see
		// unresolvedUntil for why this is neither permanent nor absent.
		if until, ok := t.unresolvedUntil[cwd]; ok {
			if t.now().Before(until) {
				return p
			}
			delete(t.unresolvedUntil, cwd)
		}
		resolved, answered := t.git.GetProjectName(noGitBudget(), cwd)
		if !answered {
			// #1543: resolveCache is for the daemon's LIFETIME, on the
			// reasoning that a historical cwd's repo does not change after the
			// fact. That holds for a resolution; it does not hold for a git
			// that never ran, whose basename fallback is a guess — and for a
			// worktree cwd it is the guess #1046 exists to prevent. So it goes
			// in the negative cache, not this one.
			t.unresolvedUntil[cwd] = t.now().Add(unresolvedTTL)
			return p
		}
		if resolved != "" {
			p = resolved
		}
	}
	t.resolveCache[cwd] = p
	return p
}

// now is time.Now unless a test replaced it, so the TTL above can be driven
// without sleeping.
func (t *ConcurrencyTracker) now() time.Time {
	if t.clock != nil {
		return t.clock()
	}
	return time.Now()
}

// AgentsSeries reconstructs a per-project concurrent-agents time series over
// [Start, End) bucketed into BucketSeconds-wide buckets, plus the exact
// peak/average/current total concurrency. One pass over every recording file.
// A missing recordings dir (the common case — --record is opt-in) yields an
// empty result, never an error.
func (t *ConcurrencyTracker) AgentsSeries(q outbound.SeriesQuery) (*outbound.ConcurrencyResult, error) {
	start, end, bucketSeconds := q.Start, q.End, q.BucketSeconds
	if bucketSeconds <= 0 || end <= start {
		return emptyConcurrencyResult(start, end, bucketSeconds), nil
	}
	// Coarsen the bucket if the span would otherwise blow past the ceiling,
	// keeping the allocation and payload bounded — same rule as CostSeries.
	if span := end - start; span/bucketSeconds+1 > maxSeriesBuckets {
		bucketSeconds = (span + maxSeriesBuckets - 1) / maxSeriesBuckets
	}
	n := int((end - start + bucketSeconds - 1) / bucketSeconds)
	out := &outbound.ConcurrencyResult{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  make([]int64, n),
		ByKey:         map[string][]float64{},
		PeakByKey:     map[string]float64{},
	}
	for i := range out.BucketStarts {
		out.BucketStarts[i] = start + int64(i)*bucketSeconds
	}

	timelines, err := t.loadTimelines()
	if err != nil {
		return nil, err
	}

	byProject, all, current := collectScopedIntervals(timelines, q, start, end)
	out.Current = current

	// Per-project per-bucket peak concurrency.
	for project, ivs := range byProject {
		dst, peak := bucketPeakSeries(ivs, start, bucketSeconds, n)
		out.ByKey[project] = dst
		out.PeakByKey[project] = peak
	}

	// Exact total peak (max simultaneous across all projects) and time-weighted
	// average over [start, end).
	out.Peak, out.Average = totalPeakAndAverage(all, start, end)
	return out, nil
}

// collectScopedIntervals gathers each in-scope session's active intervals,
// clamped to [start, end), grouped by project for the per-bucket peak series
// and flattened for the exact total peak/average. current counts sessions
// active strictly across end — their real, pre-clamp interval spans "now".
func collectScopedIntervals(timelines map[string]*sessionTimeline, q outbound.SeriesQuery, start, end int64) (byProject map[string][]interval, all []interval, current float64) {
	byProject = map[string][]interval{}
	for sid, tl := range timelines {
		if !concurrencyScopeMatches(q, sid, tl.project) {
			continue
		}
		// tl.project may be "" (no event ever carried a CWD) — left raw here,
		// same as CostSeriesResult, so history_response.go's share-based unknown-bucket
		// rule (resolveUnknownConcurrencyProject) is the sole place that
		// decides whether to surface or drop it (issue #1046).
		project := tl.project
		for _, iv := range tl.activeIntervals() {
			if iv.enter < end && iv.exit > end {
				current++ // spans the window end → still active "now"
			}
			cl, ok := clampInterval(iv, start, end)
			if !ok {
				continue
			}
			byProject[project] = append(byProject[project], cl)
			all = append(all, cl)
		}
	}
	return byProject, all, current
}

// StateSeries is AgentsSeries' per-state counterpart (issue #981): it keeps
// working/waiting separate instead of merging them into one "active" count,
// and adds ready as a per-bucket transition histogram. Same coarsening-by-span
// and empty-result conventions as AgentsSeries; one additional pass over the
// already-loaded timelines, no extra file I/O.
func (t *ConcurrencyTracker) StateSeries(q outbound.SeriesQuery) (*outbound.StateSeriesResult, error) {
	start, end, bucketSeconds := q.Start, q.End, q.BucketSeconds
	if bucketSeconds <= 0 || end <= start {
		return emptyStateSeriesResult(start, end, bucketSeconds), nil
	}
	if span := end - start; span/bucketSeconds+1 > maxSeriesBuckets {
		bucketSeconds = (span + maxSeriesBuckets - 1) / maxSeriesBuckets
	}
	n := int((end - start + bucketSeconds - 1) / bucketSeconds)
	out := &outbound.StateSeriesResult{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  make([]int64, n),
		ByState:       outbound.NewStateBuckets(),
	}
	for i := range out.BucketStarts {
		out.BucketStarts[i] = start + int64(i)*bucketSeconds
	}

	timelines, err := t.loadTimelines()
	if err != nil {
		return nil, err
	}

	byState, instants, current := collectScopedStateIntervals(timelines, q, start, end)
	out.Current = current

	var allActive []interval
	for state, byProject := range byState {
		for project, ivs := range byProject {
			dst, _ := bucketPeakSeries(ivs, start, bucketSeconds, n)
			out.ByState[state][project] = dst
			allActive = append(allActive, ivs...)
		}
	}
	out.Peak, out.Average = totalPeakAndAverage(allActive, start, end)

	for state, byProject := range instants {
		for project, events := range byProject {
			out.ByState[state][project] = bucketTransitionCounts(events, start, bucketSeconds, n)
		}
	}

	return out, nil
}

// bucketTransitionCounts histograms instantaneous transition timestamps into
// the series' buckets — the counterpart of bucketPeakSeries, which measures
// duration states instead. Timestamps outside [start, start+n*bucketSeconds)
// are dropped rather than clamped: a transition outside the window did not
// happen in any of its buckets, and folding it into the nearest one would
// invent activity at an edge.
func bucketTransitionCounts(events []int64, start, bucketSeconds int64, n int) []float64 {
	dst := make([]float64, n)
	for _, ts := range events {
		if idx := int((ts - start) / bucketSeconds); idx >= 0 && idx < n {
			dst[idx]++
		}
	}
	return dst
}

// collectScopedStateIntervals is collectScopedIntervals' per-state
// counterpart: it gathers each in-scope session's working/waiting intervals,
// clamped to [start, end) and grouped by state then project, plus every
// instantaneous transition landing in [start, end), grouped by state then
// project. current counts sessions active (in either duration state) strictly
// across end, matching collectScopedIntervals' "still active now" semantics
// exactly.
//
// The duration seeding is derived from the vocabulary filtered by
// concurrencyActive rather than typed out, so it and stateReconstruction's
// routing below cannot disagree about which states have a duration — a
// disagreement would be a nil-map write in appendClampedStateIntervals.
func collectScopedStateIntervals(timelines map[string]*sessionTimeline, q outbound.SeriesQuery, start, end int64) (byState map[string]map[string][]interval, instants map[string]map[string][]int64, current float64) {
	byState = newDurationBuckets()
	instants = map[string]map[string][]int64{}
	for sid, tl := range timelines {
		if !concurrencyScopeMatches(q, sid, tl.project) {
			continue
		}
		// See the matching comment in collectScopedIntervals: "" is left raw
		// for history_response.go's resolveUnknownStateProject to decide (issue #1046).
		project := tl.project
		ivs, instantAt := tl.stateReconstruction()
		current += appendClampedStateIntervals(byState, project, ivs, start, end)
		appendInstantsInWindow(instants, project, instantAt, start, end)
	}
	return byState, instants, current
}

// newDurationBuckets seeds one project map per state that HAS a duration —
// outbound.NewStateBuckets' counterpart for the interval side.
//
// Derived by filtering the vocabulary through concurrencyActive rather than
// listing working/waiting, so this and stateReconstruction's routing cannot
// disagree about which states get intervals. A disagreement would surface as a
// nil-map write in appendClampedStateIntervals rather than a wrong number,
// which is the failure mode worth engineering for here.
func newDurationBuckets() map[string]map[string][]interval {
	out := map[string]map[string][]interval{}
	for _, s := range session.CanonicalStates() {
		if concurrencyActive(s) {
			out[s] = map[string][]interval{}
		}
	}
	return out
}

// appendInstantsInWindow folds one session's transition timestamps into the
// shared state -> project -> timestamps index, keeping only those inside
// [start, end).
//
// A key is minted only when there is something to record. An unconditional
// append would create an entry for every in-scope project, which downstream
// turns "no transitions of this kind here" into an empty SERIES — a row of
// zeroes the dashboard draws, rather than an absence it skips.
func appendInstantsInWindow(dst map[string]map[string][]int64, project string, instantAt map[string][]int64, start, end int64) {
	for state, at := range instantAt {
		inWindow := instantsInWindow(at, start, end)
		if len(inWindow) == 0 {
			continue
		}
		if dst[state] == nil {
			dst[state] = map[string][]int64{}
		}
		dst[state][project] = append(dst[state][project], inWindow...)
	}
}

// appendClampedStateIntervals appends every interval in ivs — clamped to
// [start, end), dropping those that clamp to nothing — onto
// byState[<its state>][project], and reports how many of them span end and so
// count as still active "now".
func appendClampedStateIntervals(byState map[string]map[string][]interval, project string, ivs []stateInterval, start, end int64) (current float64) {
	for _, iv := range ivs {
		if iv.enter < end && iv.exit > end {
			current++ // spans the window end → still active "now"
		}
		cl, ok := clampInterval(interval{iv.enter, iv.exit}, start, end)
		if !ok {
			continue
		}
		byState[iv.state][project] = append(byState[iv.state][project], cl)
	}
	return current
}

// instantsInWindow returns the transition timestamps landing in [start, end).
func instantsInWindow(at []int64, start, end int64) []int64 {
	var out []int64
	for _, ts := range at {
		if ts >= start && ts < end {
			out = append(out, ts)
		}
	}
	return out
}

// emptyStateSeriesResult returns a valid zero-data result so the dashboard
// renders a clean empty state instead of erroring.
func emptyStateSeriesResult(start, end, bucketSeconds int64) *outbound.StateSeriesResult {
	return &outbound.StateSeriesResult{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  []int64{},
		ByState:       outbound.NewStateBuckets(),
	}
}

// clampInterval clips iv to [start, end), reporting ok=false when the
// clamped span is empty.
func clampInterval(iv interval, start, end int64) (interval, bool) {
	a, b := iv.enter, iv.exit
	if a < start {
		a = start
	}
	if b > end {
		b = end
	}
	if b <= a {
		return interval{}, false
	}
	return interval{a, b}, true
}

// bucketPeakSeries computes one project's per-bucket peak concurrency series
// (length n, starting at start and stepping by bucketSeconds) plus its exact
// peak across ivs.
func bucketPeakSeries(ivs []interval, start, bucketSeconds int64, n int) ([]float64, float64) {
	dst := make([]float64, n)
	peak := 0.0
	sweepIntervals(ivs, func(t0, t1 int64, v float64) {
		if v > peak {
			peak = v
		}
		lo := int((t0 - start) / bucketSeconds)
		hi := int((t1 - 1 - start) / bucketSeconds)
		if lo < 0 {
			lo = 0
		}
		if hi >= n {
			hi = n - 1
		}
		for i := lo; i <= hi; i++ {
			if v > dst[i] {
				dst[i] = v
			}
		}
	})
	return dst, peak
}

// totalPeakAndAverage computes the exact max-simultaneous count across all
// projects and the time-weighted average over [start, end).
func totalPeakAndAverage(all []interval, start, end int64) (peak, average float64) {
	integral := 0.0
	sweepIntervals(all, func(t0, t1 int64, v float64) {
		if v > peak {
			peak = v
		}
		integral += v * float64(t1-t0)
	})
	if end > start {
		average = integral / float64(end-start)
	}
	return peak, average
}

// emptyConcurrencyResult returns a valid zero-data result so the dashboard
// renders a clean empty state instead of erroring.
func emptyConcurrencyResult(start, end, bucketSeconds int64) *outbound.ConcurrencyResult {
	return &outbound.ConcurrencyResult{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  []int64{},
		ByKey:         map[string][]float64{},
		PeakByKey:     map[string]float64{},
	}
}

// concurrencyScopeMatches applies a drilldown scope to a session. Recordings
// carry only project and session id, so a scope on project/session filters
// directly; a scope on an axis recordings don't carry (branch/provider/model)
// matches nothing rather than silently returning everything.
func concurrencyScopeMatches(q outbound.SeriesQuery, sessionID, project string) bool {
	switch q.ScopeField {
	case "":
		return true
	case "project":
		return project == q.ScopeValue
	case "session":
		return sessionID == q.ScopeValue
	default:
		return false
	}
}

// stateInterval is a half-open [enter, exit) span together with the specific
// working/waiting state active during it — the per-state generalization of
// interval, which only tracks "active" (working or waiting, merged).
type stateInterval struct {
	enter, exit int64
	state       string // a concurrencyActive state: session.StateWorking | session.StateWaiting
}

// stateReconstruction rebuilds a session's full timeline: working/waiting
// spans as durations (stateInterval, tagged by which of the two states was
// active) and every transition into a NON-duration state as an instantaneous
// timestamp — ready has no duration to be concurrent in, so "how many agents
// went ready in bucket X" (issue #981) is a transition count, not a
// concurrency count.
//
// #1801 puts `error` on the transition-count side with ready, and the split is
// concurrencyActive rather than a second list, deliberately. An errored
// session is settled as NOT active (events.md; nothing clears an error until
// the next successful turn, so a dwell would inflate both the concurrency
// series and `current` for the rest of the session's life). Once it is not
// active it has no interval to contribute, and a transition count — "how many
// sessions went red in bucket X" — is the only honest thing left to record.
// Deriving the two sides from one predicate also means they cannot disagree:
// a state seeded as a duration but routed as an instant, or vice versa, would
// be a nil-map write rather than a wrong number.
//
// A session still working/waiting at its last
// recorded event (no terminator) is bounded at that last event — "last known
// alive" — so a daemon that died mid-session doesn't leave it counted as alive
// forever; same rule the merged reconstruction below always used. (lastEventTS
// >= last.ts always, since every transition is itself an event.) That bound is
// a synthetic sentinel, not a real transition — it must be read for
// interval-closing but excluded from readyAt, or every session still active
// "now" would spuriously count as having gone ready this instant.
//
// When lastEventTS == last.ts — the transition is itself the session's last
// recorded event, with no later heartbeat to push the bound forward — the
// synthetic bound is nudged one second past it instead of landing exactly on
// it. Without the nudge the closing interval is zero-width and the loop below
// (which requires next.ts > cur.ts) drops it entirely: a session whose only
// event is a single still-active transition would vanish from both
// AgentsSeries and StateSeries despite clearly having been active at that
// instant (issue #983). A one-second floor is the same granularity every
// timestamp here already uses (ev.Timestamp.Unix()).
func (tl *sessionTimeline) stateReconstruction() (ivs []stateInterval, instantAt map[string][]int64) {
	if len(tl.transitions) == 0 {
		return nil, nil
	}
	tr := append([]stateChange(nil), tl.transitions...)
	sort.SliceStable(tr, func(i, j int) bool { return tr[i].ts < tr[j].ts })

	for _, c := range tr {
		if concurrencyActive(c.state) {
			continue
		}
		if instantAt == nil {
			instantAt = map[string][]int64{}
		}
		instantAt[c.state] = append(instantAt[c.state], c.ts)
	}

	if last := tr[len(tr)-1]; concurrencyActive(last.state) {
		tr = append(tr, stateChange{max(tl.lastEventTS, last.ts+1), session.StateReady})
	}
	for i := 0; i < len(tr)-1; i++ {
		cur, next := tr[i], tr[i+1]
		if !concurrencyActive(cur.state) {
			continue
		}
		if next.ts > cur.ts {
			ivs = append(ivs, stateInterval{cur.ts, next.ts, cur.state})
		}
	}
	return ivs, instantAt
}

// activeIntervals reports the merged working-or-waiting spans a session was
// concurrently "active" for — the view AgentsSeries needs, which doesn't
// distinguish which of the two states was active. Built on
// stateReconstruction so the merged and per-state views can never drift
// apart: sweepIntervals already treats abutting intervals (one state's exit
// landing exactly on the next state's enter) as continuous rather than a gap
// (see its doc comment), so splitting the merged span into per-state
// sub-intervals here doesn't change AgentsSeries' peak/average/bucket output.
func (tl *sessionTimeline) activeIntervals() []interval {
	ivs, _ := tl.stateReconstruction()
	out := make([]interval, 0, len(ivs))
	for _, iv := range ivs {
		out = append(out, interval{iv.enter, iv.exit})
	}
	return out
}

// sweepIntervals walks a set of half-open intervals in time order and calls fn
// for each maximal [t0, t1) segment with the overlap count active during it.
// Zero-overlap gaps are skipped. At a shared timestamp, exits (-1) are applied
// before entries (+1) so abutting intervals ([a,T) then [T,b)) don't read as
// overlapping.
func sweepIntervals(ivs []interval, fn func(t0, t1 int64, value float64)) {
	type ev struct {
		ts int64
		d  int
	}
	evs := make([]ev, 0, len(ivs)*2)
	for _, iv := range ivs {
		if iv.exit <= iv.enter {
			continue
		}
		evs = append(evs, ev{iv.enter, +1}, ev{iv.exit, -1})
	}
	if len(evs) == 0 {
		return
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].ts != evs[j].ts {
			return evs[i].ts < evs[j].ts
		}
		return evs[i].d < evs[j].d // -1 before +1 at equal ts
	})
	cur := 0
	prev := evs[0].ts
	for _, e := range evs {
		if e.ts > prev {
			if cur > 0 {
				fn(prev, e.ts, float64(cur))
			}
			prev = e.ts
		}
		cur += e.d
	}
}

// loadTimelines scans every recording file once and groups events by session
// into reconstructed state timelines. The project label is sourced from
// whichever of a session's events carry a CWD ("last non-empty wins").
func (t *ConcurrencyTracker) loadTimelines() (map[string]*sessionTimeline, error) {
	timelines := map[string]*sessionTimeline{}
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return timelines, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(t.dir, e.Name())
		if err := scanRecordingFile(path, func(ev lifecycle.Event) {
			t.recordTimelineEvent(timelines, ev)
		}); err != nil {
			return nil, err
		}
	}
	return timelines, nil
}

// recordTimelineEvent folds one recording event into the session timeline it
// belongs to (creating the timeline on first sight), updating lastEventTS,
// the project label ("last non-empty wins"), and appending a state
// transition when the event is a canonical state change or a terminator
// (process exit / transcript removal, both treated as going ready — a
// terminated session is ready even if no state_transition to ready was
// recorded for it).
func (t *ConcurrencyTracker) recordTimelineEvent(timelines map[string]*sessionTimeline, ev lifecycle.Event) {
	tl := timelines[ev.SessionID]
	if tl == nil {
		tl = &sessionTimeline{}
		timelines[ev.SessionID] = tl
	}
	ts := ev.Timestamp.Unix()
	if ts > tl.lastEventTS {
		tl.lastEventTS = ts
	}
	if p := t.resolveProject(ev.CWD); p != "" {
		tl.project = p
	}
	switch ev.Kind {
	case lifecycle.KindStateTransition:
		if session.IsCanonicalState(ev.NewState) {
			tl.transitions = append(tl.transitions, stateChange{ts, ev.NewState})
		}
	case lifecycle.KindProcessExited, lifecycle.KindTranscriptRemoved:
		tl.transitions = append(tl.transitions, stateChange{ts, session.StateReady})
	}
}

// scanRecordingFile streams one recording file, invoking perEvent for each
// parsed lifecycle event. A missing file and malformed lines are skipped — a
// partial file shouldn't fail the whole query. Same skip policy as scanCostFile,
// but with an 8 MB max line like the replay reader (loadAllLifecycleEvents):
// recordings interleave every session, so lines and files run larger than the
// per-project cost files.
func scanRecordingFile(path string, perEvent func(lifecycle.Event)) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev lifecycle.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		perEvent(ev)
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return err
	}
	return nil
}
