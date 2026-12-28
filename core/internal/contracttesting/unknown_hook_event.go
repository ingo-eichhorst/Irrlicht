// unknown_hook_event.go holds the issue #1364 contract every hook-RECEIVING
// agent adapter must satisfy: an event name the receiver does not recognize is
// counted per (adapter, name), reported once per distinct name, and still
// answered 2xx.
//
// It is the third receiving-side contract in this package, and it exists for
// the reason the other two do — the obligation is a runtime choice, invisible
// to a static check. What makes this one worth pinning is that the failure it
// guards against is silent on BOTH sides. Before #1364 the default branch of
// both receivers logged at Info and returned 200, so an upstream event rename
// produced: no error, no counter, a permission still reading `granted`, a config
// still holding our entries, and state detection quietly degrading. Nothing in
// the daemon, and nothing a user would look at, said anything at all.
//
// The obligation that is easiest to get subtly wrong is "once per distinct
// name". A receiver that logs every unrecognized event satisfies "it is
// reported" and fails this contract on purpose: a rename fires on every tool
// call, and a log line per tool call is how the evidence gets buried rather
// than surfaced. The counter carries volume, the log carries the name.
package contracttesting

import (
	"fmt"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/ports/outbound"
)

// UnknownEventReceiverUnderTest is one freshly built hook receiver plus the one
// thing the contract must see from outside it: whether the payload reached
// anything downstream.
type UnknownEventReceiverUnderTest struct {
	// Handler is the adapter's hook HTTP handler.
	Handler http.Handler

	// Observed reports whether the receiver dispatched anything downstream. An
	// unrecognized event must dispatch NOTHING — a receiver that guesses a
	// handler for an unfamiliar name is worse than one that ignores it — while a
	// recognized event must still dispatch, which is what keeps the negative
	// assertions from passing vacuously.
	Observed func() bool
}

// UnknownEventReceiver wires one adapter's hook receiver into
// AssertUnknownHookEventObserved. Every field is required.
type UnknownEventReceiver struct {
	// Adapter is the adapter name the counter is keyed by — the same string the
	// receiver passes to hookjson.IgnoreUnknownEvent. Asserted, not assumed: a
	// receiver that counts under the wrong name makes every count in the
	// diagnostics bundle attribute to the wrong CLI.
	Adapter string

	// Root relocates the adapter's declared transcript root to a
	// test-controlled directory — by t.Setenv of whatever env var moves it
	// ($HOME, $CODEX_HOME) — creates it, and returns its absolute path. Called
	// FIRST in every sub-test, before New.
	Root func(t *testing.T) string

	// WriteTranscript writes a transcript the adapter will resolve a session id
	// from into dir, and returns its absolute path. The path must survive
	// confinement, so every refusal the contract sees is about the EVENT NAME
	// and never about the path.
	WriteTranscript func(t *testing.T, dir string) string

	// New builds a fresh receiver logging into log. Fresh per sub-test so
	// Observed cannot carry over between obligations.
	New func(t *testing.T, log outbound.Logger) UnknownEventReceiverUnderTest

	// PayloadFor renders the adapter's hook JSON body carrying transcriptPath
	// and event.
	PayloadFor func(transcriptPath, event string) string

	// KnownEvent is an event name this adapter DOES recognize and dispatch on —
	// the vacuity guard's input.
	KnownEvent string

	// EndpointPath is the adapter's hook route, used to build the request.
	EndpointPath string
}

// AssertUnknownHookEventObserved runs the issue #1364 contract against r. Four
// obligations, each independently failable:
//
//  1. a RECOGNIZED event still dispatches, and is counted as unknown by nobody
//     — the vacuity guard. Without it a receiver that treats every event as
//     unrecognized passes 2–4 for entirely the wrong reason, and a receiver
//     that counts everything looks identical to one that counts correctly;
//  2. an unrecognized event is answered 2xx and dispatches nothing. The 2xx is
//     asserted rather than tolerated, for the reason RejectPath's doc comment
//     records: Claude Code documents that a non-2xx from a `type: http` hook
//     "can't block actions" but not whether it surfaces an error to the user,
//     and gemini-cli's pre-tool hooks and Copilot's preToolUse are known to
//     fail CLOSED on an error result. A receiver added for one of those must
//     not answer 4xx here (#1361, #1364);
//  3. it is counted per (adapter, event name) — repeats accumulate on their own
//     key and a second name gets its own. A single scalar cannot distinguish an
//     upstream rename, which fires on every tool call forever, from one stray
//     event, and distinguishing them is the whole diagnostic value;
//  4. it is reported exactly ONCE per distinct name, however many times that
//     name arrives. A rename would otherwise write a log line per tool call.
//
// The counters it reads are process-global, so every obligation measures a
// DELTA around its own uniquely-named events rather than an absolute — two
// adapters, or two invocations, can share a test binary without interfering.
func AssertUnknownHookEventObserved(t *testing.T, r UnknownEventReceiver) {
	t.Helper()
	// Root, WriteTranscript and New are called HERE, on the sub-test's real
	// *testing.T, rather than inside an arm — the split
	// AssertHookEndpointFollowsBindAddr draws and AssertHookPathConfined
	// repeats. So is unknownEventName, which reads t.Name(). All four are
	// fixture machinery that reports its own failures, and a fixture that
	// cannot be BUILT has to fail the run loudly instead of being recorded as
	// the obligation firing (#1479). The arms take resolved values and only
	// grade them, so a negative self-test can drive one against a deliberately
	// wrong receiver (#1497).
	t.Run("known_event_still_dispatched", func(t *testing.T) {
		transcript := unknownEventTranscript(t, r)
		log := &recordingLogger{}
		assertKnownEventUncounted(realT(t), r, r.New(t, log), log, transcript)
	})
	t.Run("unknown_event_answered_2xx_not_dispatched", func(t *testing.T) {
		transcript := unknownEventTranscript(t, r)
		assertUnknownIgnored(realT(t), r, r.New(t, &recordingLogger{}), transcript, reusableEventName(r.Adapter))
	})
	t.Run("counted_per_adapter_and_name", func(t *testing.T) {
		transcript := unknownEventTranscript(t, r)
		renamed, stray := reusableEventName(r.Adapter)+"Renamed", reusableEventName(r.Adapter)+"Stray"
		assertUnknownCounted(realT(t), r, r.New(t, &recordingLogger{}), transcript, renamed, stray)
	})
	t.Run("reported_once_per_distinct_name", func(t *testing.T) {
		transcript := unknownEventTranscript(t, r)
		log := &recordingLogger{}
		flooding, second := unknownEventName(t)+"Flood", unknownEventName(t)+"Second"
		assertUnknownReportedOnce(realT(t), r, r.New(t, log), log, transcript, flooding, second)
	})
}

// assertKnownEventUncounted is obligation 1.
func assertKnownEventUncounted(t reporter, r UnknownEventReceiver, rut UnknownEventReceiverUnderTest, log *recordingLogger, transcript string) {
	t.Helper()
	before := unknownTotalFor(r.Adapter)
	rec := postUnknownEvent(t, r, rut, transcript, r.KnownEvent)

	assertHookStatus2xx(t, rec, fmt.Sprintf("recognized event %q", r.KnownEvent))
	if !rut.Observed() {
		t.Fatalf("recognized event %q was not dispatched — every obligation below it would pass vacuously", r.KnownEvent)
	}
	if got := unknownTotalFor(r.Adapter) - before; got != 0 {
		t.Errorf("recognized event %q added %d to the unrecognized-event counters, want 0 — a receiver that counts everything reports a rename that never happened", r.KnownEvent, got)
	}
	if line, ok := log.FirstMentioning(r.KnownEvent, "unrecognized"); ok {
		t.Errorf("recognized event %q was reported as unrecognized: %s", r.KnownEvent, line)
	}
}

// assertUnknownIgnored is obligation 2.
func assertUnknownIgnored(t reporter, r UnknownEventReceiver, rut UnknownEventReceiverUnderTest, transcript, event string) {
	t.Helper()
	rec := postUnknownEvent(t, r, rut, transcript, event)

	assertHookStatus2xx(t, rec, fmt.Sprintf("unrecognized event %q", event))
	if rut.Observed() {
		t.Errorf("unrecognized event %q was dispatched downstream — an unfamiliar name must not be guessed into a handler", event)
	}
}

// assertUnknownCounted is obligation 3: the count is keyed by adapter AND name.
func assertUnknownCounted(t reporter, r UnknownEventReceiver, rut UnknownEventReceiverUnderTest, transcript, renamed, stray string) {
	t.Helper()
	beforeRenamed, beforeStray := unknownCountFor(r.Adapter, renamed), unknownCountFor(r.Adapter, stray)
	beforeDropped := unknownNamesDroppedFor(r.Adapter)

	for i := 0; i < 3; i++ {
		postUnknownEvent(t, r, rut, transcript, renamed)
	}
	postUnknownEvent(t, r, rut, transcript, stray)
	assertNameTableHadRoom(t, r.Adapter, beforeDropped)

	if got := unknownCountFor(r.Adapter, renamed) - beforeRenamed; got != 3 {
		t.Errorf("event %q arrived 3 times, counted %d for adapter %q — an event that keeps arriving is the signature of an upstream rename and has to be countable as such",
			renamed, got, r.Adapter)
	}
	if got := unknownCountFor(r.Adapter, stray) - beforeStray; got != 1 {
		t.Errorf("event %q arrived once, counted %d for adapter %q — a second name must get its own key, or a rename is indistinguishable from a stray event",
			stray, got, r.Adapter)
	}
}

// assertUnknownReportedOnce is obligation 4.
func assertUnknownReportedOnce(t reporter, r UnknownEventReceiver, rut UnknownEventReceiverUnderTest, log *recordingLogger, transcript, flooding, second string) {
	t.Helper()
	beforeDropped := unknownNamesDroppedFor(r.Adapter)
	for i := 0; i < 5; i++ {
		postUnknownEvent(t, r, rut, transcript, flooding)
	}
	postUnknownEvent(t, r, rut, transcript, second)
	assertNameTableHadRoom(t, r.Adapter, beforeDropped)

	if n := log.CountMentioning(flooding); n != 1 {
		t.Errorf("event %q arrived 5 times and produced %d log line(s), want exactly 1 — a renamed event fires on every tool call, and one line per call buries the evidence it is meant to surface\nlines:\n%s",
			flooding, n, strings.Join(log.Lines(), "\n"))
	}
	if n := log.CountMentioning(second); n != 1 {
		t.Errorf("event %q arrived once and produced %d log line(s), want exactly 1 — every distinct name is reported, not only the first one ever seen\nlines:\n%s",
			second, n, strings.Join(log.Lines(), "\n"))
	}
}

// --- helpers ---

// unknownEventTranscript relocates the adapter's root and writes a transcript
// inside it, so confinement accepts the path and the only thing under test is
// the event name.
func unknownEventTranscript(t *testing.T, r UnknownEventReceiver) string {
	t.Helper()
	return r.WriteTranscript(t, mkSubdir(t, r.Root(t), inTreeDir))
}

// reusableEventName derives a name that is stable for one adapter, for the
// obligations that measure a DELTA rather than a first sighting.
//
// hookjson retains at most 64 distinct (adapter, name) pairs for the life of
// the process and NEVER resets, so every distinct name a contract mints is a
// slot spent forever and every globally-FRESH one is a slot spent per run.
// Obligations 2 and 3 need neither: they read a before/after difference, which
// is correct however many times that name has been seen before. Only obligation
// 4 depends on first-sighting state, and it is the only caller of
// unknownEventName left.
//
// Keyed by ADAPTER rather than by sub-test on purpose. Per sub-test was the
// first draft, for traceability, and it spent one permanent slot per sub-test
// path — about twenty across this package. Per adapter keeps the failure
// traceable to the CLI it is about, which is the axis that matters when reading
// one, and costs three slots per adapter forever (review of PR #1512).
func reusableEventName(adapter string) string {
	return "IrrUnk" + hash8(adapter)
}

// unknownEventName derives a name unique to the running sub-test AND to this
// invocation of it. The counters
// are process-global and never reset, so a fixed literal would make two
// invocations in one test binary — two adapters, or a receiver wired twice —
// silently share a key and a first-sighting.
//
// It hashes t.Name() rather than embedding it. Retained names are bounded
// (hookjson bounds a retained name in bytes), and a Go sub-test path is long
// enough to cross that bound — which would make the contract assert against a
// truncated key and fail for a reason that has nothing to do with the adapter.
// Real event names are short identifiers, so a short name is also the honest
// input.
//
// The sequence number is what makes the DELTA claim above true rather than
// nearly true. "First sighting" is process-global state that no reset clears,
// so a name derived from t.Name() alone repeats whenever the same test function
// runs twice in one binary — `-count=2`, or one adapter wiring the contract
// twice — and the second run sees zero log lines and blames the adapter. The
// hash keeps failures traceable to a test; the counter keeps them independent.
func unknownEventName(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("IrrUnk%s%02d", unknownEventHash(t), unknownEventSeq.Add(1))
}

// unknownEventHash is the sub-test-derived half both name functions share, so
// they cannot drift onto different derivations.
func unknownEventHash(t *testing.T) string {
	t.Helper()
	return hash8(t.Name())
}

// hash8 is the derivation every event name in this file goes through, so the
// two name functions cannot drift onto different ones — which they had, since
// reusableEventName takes an adapter name and unknownEventHash a *testing.T, so
// a shared helper over *testing.T could not serve both (review of PR #1512).
func hash8(s string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return fmt.Sprintf("%08x", h.Sum32())
}

// unknownEventSeq makes every unknownEventName call unique within the process.
var unknownEventSeq atomic.Uint64

// assertNameTableHadRoom stops a saturated process-global name table from being
// reported as a receiver defect.
//
// hookjson retains at most 64 distinct (adapter, name) pairs for the life of the
// process. Past that, a genuinely-new name is counted only in a per-adapter drop
// total and never gets a row — so unknownCountFor returns 0 and the arms above
// say "arrived 3 times, counted 0", which is a FALSE ACCUSATION against a
// receiver doing exactly the right thing. That is precisely the failure shape
// this package exists to remove, so it is refused loudly here instead: "a
// verification mechanism must fail loudly when it cannot run" (AGENTS.md,
// #1423). It is a Fatalf rather than an Errorf because every assertion below it
// is graded on the state this guard just declared unreadable.
func assertNameTableHadRoom(t reporter, adapter string, before uint64) {
	t.Helper()
	if got := unknownNamesDroppedFor(adapter) - before; got > 0 {
		t.Fatalf("hookjson's process-global distinct-name table saturated during this obligation (%d name(s) dropped for adapter %q) — "+
			"this is a limit of the TEST BINARY, not a defect in the receiver: past %d distinct (adapter, name) pairs a new name is never given a row, "+
			"so every count below reads 0. Run with a lower -count, or spend fewer globally-fresh names (see reusableEventName)",
			got, adapter, hookjson.MaxUnknownEventNames)
	}
}

// unknownNamesDroppedFor reads one adapter's dropped-name total.
func unknownNamesDroppedFor(adapter string) uint64 {
	return hookjson.UnknownEventNamesDropped()[adapter]
}

// unknownCountFor reads one (adapter, event) counter out of the snapshot.
func unknownCountFor(adapter, event string) uint64 {
	for _, row := range hookjson.UnknownEvents() {
		if row.Adapter == adapter && row.Event == event {
			return row.Count
		}
	}
	return 0
}

// unknownTotalFor sums every counter belonging to one adapter, so the vacuity
// guard can assert "nothing at all was counted" without knowing which name a
// miscounting receiver would have used.
func unknownTotalFor(adapter string) uint64 {
	var total uint64
	for _, row := range hookjson.UnknownEvents() {
		if row.Adapter == adapter {
			total += row.Count
		}
	}
	return total
}

// postUnknownEvent POSTs the adapter's hook body for event and returns the
// response.
func postUnknownEvent(t reporter, r UnknownEventReceiver, rut UnknownEventReceiverUnderTest, transcriptPath, event string) *httptest.ResponseRecorder {
	t.Helper()
	return postHookBody(t, rut.Handler, r.EndpointPath, r.PayloadFor(transcriptPath, event))
}

// recordingLogger is an outbound.Logger that keeps every line, so a contract can
// assert on what was reported rather than only on what was returned. Safe for
// concurrent use: hook receivers are HTTP handlers.
type recordingLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *recordingLogger) LogInfo(eventType, sessionID, message string) {
	l.append("info", eventType, sessionID, message)
}

func (l *recordingLogger) LogError(eventType, sessionID, errorMsg string) {
	l.append("error", eventType, sessionID, errorMsg)
}

func (l *recordingLogger) LogProcessingTime(string, string, int64, int, string) {
	// Not recorded: lines holds the log messages an obligation searches.
}

func (l *recordingLogger) Close() error { return nil }

func (l *recordingLogger) append(level, eventType, sessionID, message string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf("[%s] %s %s: %s", level, eventType, sessionID, message))
}

// Lines returns a copy of everything logged so far.
func (l *recordingLogger) Lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// CountMentioning counts the lines containing substr.
func (l *recordingLogger) CountMentioning(substr string) int {
	var n int
	for _, line := range l.Lines() {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

// FirstMentioning returns the first line containing every one of substrs.
func (l *recordingLogger) FirstMentioning(substrs ...string) (string, bool) {
	for _, line := range l.Lines() {
		all := true
		for _, s := range substrs {
			if !strings.Contains(line, s) {
				all = false
				break
			}
		}
		if all {
			return line, true
		}
	}
	return "", false
}
