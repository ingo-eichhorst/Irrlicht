package main

import (
	"fmt"
	"go/format"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #1503: the replay tree's headline figures — how many committed
// recordings reproduce NOTHING, how many FABRICATE, and how many DIVERGE — are
// quoted in doc comments, in tools/replay-fixtures.sh, and in every replay PR
// body, and until this file none of them was produced by anything. They were
// typed by hand and went stale twice in two PRs: #1478 had to correct copies in
// five places, and its own table was one low on every row because "divergent"
// had no single definition to count with.
//
// #1480 had already solved this shape once, for a different figure:
// knownFirstTransitionDrift is machine-generated, the test prints the exact map
// literal to paste, and it stayed correct across a change that reshaped the
// distribution it describes. This file extends that idiom to the counts.
//
// The general rule it instances is the quieter sibling of AGENTS.md's "a
// verification mechanism must fail loudly when it cannot run": a number that
// DOCUMENTS behaviour but is not PRODUCED by it drifts silently, and is then
// quoted with full confidence.

// catalogCensus is the census of the committed catalog's populations, plus the
// denominator they are quoted against ("N of <Recordings>").
//
// The denominator is a field rather than a constant because it is quoted just
// as often and rots the same way: it moves whenever a recording is promoted or
// retired, and a stale one silently rescales every ratio computed from it.
type catalogCensus struct {
	// Recordings is how many sidecar-driven recordings the walk reached — the
	// denominator every population here is quoted against.
	Recordings int
	// Zero counts extendedCheck.ReproducesNothing: the daemon logged
	// transitions, the replay reproduced none, so the golden asserts nothing.
	Zero int
	// Fabricated counts extendedCheck.Fabricates: the daemon logged nothing and
	// the replay invented transitions, so the golden asserts something false.
	Fabricated int
	// Divergent counts extendedCheck.Diverges: the replay disagreed about which
	// transitions happened or in what order. This is the figure #1503 was filed
	// about; see Diverges for the two near-miss spellings and which one cost
	// #1478 a one-low table.
	Divergent int
	// DivergentByCountsAndKinds counts the plausible NEAR-MISS spelling — "the
	// transition counts differ, or the kind sets do" — over the same
	// population.
	//
	// It is a census figure because the gap between it and Divergent IS #1503:
	// that spelling reads as a restatement of Diverges and is not one, and a
	// whole comparison table was computed with it one low. Carried here, the
	// claim "they differ by exactly one recording" is re-derived on every run
	// rather than being a sentence that was true once. The recording making up
	// the difference is pinned by name as divergenceWitness.
	DivergentByCountsAndKinds int
	// UnpairedSidecars counts recorded sidecars the walk cannot PAIR at all:
	// no name in transcriptNames sits beside them. It is 0, and the walk is
	// therefore not known to be blind to any recording on disk.
	//
	// A zero figure is kept in the census rather than deleted because it is
	// the one number that would report the blindness coming back. Until #1517
	// this field counted 31 — every aider recording, paired by
	// tools/replay-fixtures.sh and by no Go gate, so #1342's known-lists and
	// #1480's ratchets described the catalog that walk could see rather than
	// the catalog. A recording committed with its transcript in some third
	// format would be invisible to every gate here and would land in exactly
	// this figure. A zero that is measured every run is evidence; a zero that
	// is assumed is the shape #1503 was filed about.
	UnpairedSidecars int
	// PairedButUngraded counts recordings the walk DID pair and still could not
	// grade: resolveInputPaths declined the sidecar, or the replay produced no
	// extended check at all. Two populations dominate, both legitimate — the
	// process-owned-store adapters, which record no fswatcher fires and degrade
	// to transcript-only, and the 29 aider recordings whose sidecar names no
	// real session in a transcript_new event and is therefore not drivable
	// (the benign half of the pair TestReplayWithSidecar_CorruptSidecarIsFatal
	// separates).
	//
	// Derived as (all recorded sidecars) - UnpairedSidecars - Recordings, so
	// the three account for every sidecar on disk. That identity holds by
	// construction and is therefore not a guard; the VALUE is, because it moves
	// the moment the walk's skip conditions change and the committed literal
	// then stops matching. It exists because UnpairedSidecars alone was
	// described as everything the gates are blind to, and it is only part of
	// it — this is the rest.
	PairedButUngraded int
}

// censusOfTheCommittedCatalog is the census as measured against the catalog in
// this commit.
//
// It is MACHINE-GENERATED and must not be edited by hand:
// TestCatalogCensusMatchesTheCommittedFigures prints this exact literal on
// every run, and fails when it stops describing the catalog. Regenerate with
//
//	go test ./cmd/replay/ -run TestCatalogCensusMatchesTheCommittedFigures -v -count=1
//
// and paste the printed block over this one, with a reason per moved figure in
// the PR body — the same contract knownFirstTransitionDrift carries.
//
// A figure moving is not by itself a defect: Zero falling is #1342's and
// #1478's whole purpose, and Divergent falling is a replay-fidelity win. The
// point is that it cannot move UNNOTICED, and that no doc comment anywhere
// carries a second, hand-typed copy of it.
// #1799 moved two figures, both upward by three and both for one reason: the
// first adapters to produce a session error now replay `error` transitions
// against sidecars recorded before that state existed. Divergent rose from 145
// and DivergentByCountsAndKinds from 144 — the new values are the literal
// below, deliberately not restated here (see
// TestNoCommentRestatesALiveCensusFigure, which fails on a hand-typed copy).
//
// The three that joined are all claudecode: 2-14_turn-aborted-by-error
// (ordered_mismatches 0 -> 3) and both 2-9_token-quota-exhausted recordings
// (0 -> 1 each). The two copilot recordings whose goldens this change also
// touched were ALREADY divergent and stayed at their existing counts (2 and 4)
// — their mismatch changed content, not existence — which is why the figure
// moves by three and not five. Measured per file with
//
//	git show HEAD:<golden> | jq '(.extended_check.ordered_mismatches // []) | length'
//
// against the same expression over the working copy, not inferred from the
// number of goldens the change rewrote.
//
// This is the frozen-sidecar cost of the fourth state and not a replay-fidelity
// regression: the daemon that produced those sidecars had no `error` state to
// record, so the replay reproducing one is the intended new behaviour rather
// than a drift from the daemon. It resolves on re-record. #1800 will move these
// figures again on its own adapters.
//
// #1800 moved Divergent and DivergentByCountsAndKinds up by exactly TWO
// recordings each, and both divergences SHOULD exist. (The values are
// deliberately not restated here — the machine-generated literal below is the
// one copy, and TestNoCommentRestatesALiveCensusFigure enforces that.)
//
// Both are turn-aborted-by-error cells whose sidecar was recorded against a
// daemon that could not see the failure, and both are frozen:
//
//   - pi's 2-14. pi reports a failed turn as `stopReason:"error"`, which the
//     parser did not read: the event was emitted as a mid-turn "assistant", so
//     the session stuck in `working` for the rest of its life. The parser now
//     emits `turn_done` plus a SessionError, so the reconstruction settles
//     where the frozen recording did not.
//   - gemini-cli's 2-14. Its failure settles to `error` now rather than to
//     `ready`.
//
// Neither can come back into agreement without a re-record, which is exactly
// what `known_failing` means.
//
// Attribution measured rather than inferred, once per recording: disabling
// only pi's new `case "error"` arm accounts for the first, and disabling only
// gemini's terminal-info error for the second. Nothing else in the change
// moves either figure.
//
// #1836 moved exactly ONE figure — Recordings, up by one — and the figure it
// was expected to move, Divergent, did not move at all. The re-record of
// claudecode's 2-25_agent-process-crash-midturn on a daemon carrying
// lifecycle.KindProcessDiedMidTurn added a recording whose golden reproduces
// the daemon exactly (no ordered_mismatches), so it joins the denominator
// without joining Divergent. The superseded 2026-08-25 recording is retained
// beside it under #268's deletion guard and is still divergent, so nothing
// LEAVES Divergent either. Divergent counts divergent RECORDINGS, not
// divergent cells: a re-record that keeps its predecessor can only ever hold
// that figure still. It would fall only when the older recording is retired
// out of the catalog into regressions/, which is a separate, deliberate act.
// #1860 moved Divergent and DivergentByCountsAndKinds up by exactly ONE
// recording each, and it is the recording #1836 had just brought INTO
// agreement: claudecode's 2-25_agent-process-crash-midturn, 2026-08-26. (The
// values are deliberately not restated here — the machine-generated literal
// below is the one copy, and TestNoCommentRestatesALiveCensusFigure enforces
// that.)
//
// #1860 reverts #1800: a process exit deletes the row again, whatever state it
// was in, so the replay no longer reconstructs the `working→error` that
// recording's frozen sidecar holds. The 2026-08-25 recording beside it was
// already divergent and stays divergent, so the figure moves by one and not by
// two. This is the frozen-sidecar cost of REMOVING a behaviour, the mirror of
// the #1798/#1800 entries above, and it resolves the same way — a re-record on
// a post-#1860 daemon. The cell is marked known_failing in the meantime.
//
// #1960 (muse onboarding) moved four figures. Recordings, Divergent, and
// DivergentByCountsAndKinds each rose by eight: four new muse cells joined the
// catalog (token-accounting, model-context-display, user-blocking-question,
// long-idle-live-session), plus four muse cells from the prior onboarding batch
// on this same branch whose census bookkeeping had not yet been done — all
// eight recordings replay one MORE transition than the daemon's own capture
// recorded for their primary session. Fabricated rose by one: only
// user-blocking-question's recording has the daemon capturing ZERO transitions
// for its primary session (replay reconstructs `ready→working` AND
// `working→waiting`, both missing live) rather than the merely-divergent
// one-short pattern the other seven show. All eight trace to the SAME root
// cause, confirmed by reading the raw daemon capture (not just curated
// events.jsonl) on every one of the four new recordings: a `transcript_removed`
// fires for the muse primary session's own transcript path roughly 0.6-1.1s
// after its birth, on every single recording, followed by the daemon
// re-discovering the session as though new (no prev_state on the next
// transition it logs). In seven of the eight this only drops a prev_state
// field — the observable state sequence a user would see is still correct. In
// user-blocking-question's fast, tool-free recipe the whole exchange completed
// inside that churn window, so the daemon's own capture never saw `working` at
// all. Filed for investigation (issue payload prepared, not yet numbered — see
// this cell's metadata.json caveats and
// tools/onboarding-factory/cmd/replay/issue1342_debounce_test.go's
// knownFabricated entry for the full evidence trail); user-blocking-question is
// marked known_failing in the meantime and its golden is in knownFabricated.
//
// #1960 (root-cause fix + re-record) moves Recordings by six, Fabricated by
// one, Divergent and DivergentByCountsAndKinds by four each. Six recordings
// newly joined the catalog since the paragraph above's baseline — measured by
// walking forEachSidecarRecording filtered to the muse cells whose adding
// commit (`git log --diff-filter=A`) is NOT an ancestor of 19f68ce3, the
// commit that set that baseline:
//
//	1-2_session-end        (6da94206, e22b8c9 build)      diverges, not fabricated
//	2-14_turn-aborted-by-error, PRE-fix (5f97f7e8, a46599a build)  fabricated AND diverges
//	2-14_turn-aborted-by-error, POST-fix (990daf13, 9abf13d build) neither
//	2-17_user-blocking-question, POST-fix (c024a5eb, 990daf1 build) neither
//	4-1_multiple-sessions-same-cwd (f63f85d1, 0b3e2ad build) diverges, not fabricated
//	5-2_model-identification (cdef5d12, 51c1942 build)       diverges, not fabricated
//
// The one Fabricated is the pre-fix 2-14 recording: this is the SAME root
// cause as the already-committed 2-17 pre-fix entry in knownFabricated
// (assignPIDLocked deleting the real session for a late proc-* PID claim,
// core/application/services/pid_manager_claim.go, fixed in commit 9abf13d1) —
// deterministic here rather than merely racy, so the daemon's own log shows
// literally 0 transitions for the primary session's ~8s remaining life. See
// that file's knownFabricated entry for the raw-event citation.
//
// The four Divergent (all also DivergentByCountsAndKinds, one-recorded-short
// of what replay reconstructs): session-end, 4-1, and model-identification
// pre-date the fix build entirely (e22b8c9/0b3e2ad/51c1942, all ancestors of
// 9abf13d1) and are unrelated pre-existing muse onboarding recordings whose
// census bookkeeping had not been done yet, same shape as the prior
// paragraph's four unnamed ones. The fourth, the pre-fix 2-14 recording, is
// counted here too (Fabricates and Diverges are not mutually exclusive
// categories — extended_check.go's Diverges() is satisfied by the same
// recorded<replayed gap Fabricates() reports on). Neither of the two POST-fix
// re-recordings (2-14, 2-17) diverges at all: both now replay byte-identical
// to what the daemon logged live, which is the fix actually working, measured
// with a throwaway `t.Logf` walk over forEachSidecarRecording filtered to
// `name[:4] == "muse"`, printing each recording's Fabricates()/Diverges()/
// divergesByCountsAndKinds() (not committed — this paragraph is the record).
// The DeepSeek Harness sidecars added by #1985 account for the Recordings
// change. `go test ./tools/onboarding-factory/cmd/replay -run
// TestCatalogCensusMatchesTheCommittedFigures -count=1` measured the value.
// #1986 adds graded non-core DeepSeek Harness sidecars and a second task-list
// recording. The same census command measured only the Recordings field moving;
// the replay discrepancy populations and ungraded population held constant.
// #1980's final DSH fixture pass updates Recordings, Divergent, and
// DivergentByCountsAndKinds to their generator-measured values. The exact
// command below measured all three changes. The eight new sidecars are DSH
// 1-6, 2-12, 2-3, 3-1, 3-2, 3-3, 4-1, and 5-8. The three new divergent
// sidecars are the regraded 2-12 golden and the new 3-2 and 3-3 recordings:
// their committed extended checks respectively differ from their daemon logs.
// The remaining census fields did not move.
// `go test ./tools/onboarding-factory/cmd/replay -run
// TestCatalogCensusMatchesTheCommittedFigures -count=1` produced these
// literals on the final fixture tree.
// #2034 moves Zero 1 -> 2: codex/4-2_multiple-agents-same-workspace's only
// replayed transition was a ready→working decided on no transcript evidence,
// which the no-evidence guard now refuses (see knownZeroTransition). The same
// census command measured it; no other field moved.
// #2109 (phase P5-0) moves Divergent and DivergentByCountsAndKinds down by one
// each, the net of three recordings. The sidecar replay now mirrors the
// daemon's rule that the tail of a hook-ended turn is not new activity
// (services.IsHookTurnTail), which removes a force/ready pair from eight
// goldens. Two recordings leave both populations because their daemon never
// logged that pair: claudecode 2-13 (…2026-08-19-19-59-30…) and kiro-cli 2-2
// (…2026-08-22-03-52-01…) now replay the same two transitions their sidecars
// hold. One joins both: codex 2-13 (…2026-08-18-00-42-27…), whose daemon did
// log the bounce 2.02s after its Stop hook, before the rule existed, so the
// replay now disagrees with the frozen sidecar; it resolves on re-record, as
// #1799's did. Measured per golden from extended_check
// (recorded_transition_count, replayed_transition_count, ordered_mismatches)
// at origin/main against the working copy, and in total by `go test
// ./tools/onboarding-factory/cmd/replay -run
// TestCatalogCensusMatchesTheCommittedFigures -count=1`; no other field moved.
// #2109 adds three to PairedButUngraded: the opencode-v2 column's three
// first recordings are paired but, like every opencode recording, not
// sidecar-drivable (no file_size on the 2.x watcher's activity), so they are
// graded transcript-only. The same census command measured it on the tree
// merged with P5-0, beside P5-0's own Divergent move; no other field moved.
// #2109 P5b-1 adds its fifteen opencode-v2 recordings to PairedButUngraded for
// the same reason, measured by the same census command; no other field moved.
// #2109 P5b-2 adds its twelve the same way, measured by the same command; no
// other field moved.
// #2190 adds the mistral-vibe-v3 column's first recording (2-1): Recordings,
// Divergent and DivergentByCountsAndKinds each +1, measured by the same
// command. It is sidecar-drivable — Vibe 3.x's journal segments carry
// file_size — and divergent because the replay adds a second
// ready → working → ready the live events do not have (the cell's caveats say
// where); no other field moved.
//
// #2190 phase 2 adds 9 mistral-vibe-v3 recordings (1-1, 1-3, 2-2, 2-4, 2-13,
// 2-16, 2-19, 2-21, 5-1): Recordings +9 and Divergent and
// DivergentByCountsAndKinds +6 each, measured by the same command. All nine
// are sidecar-drivable, and 1-1, 2-4 and 2-19 do not diverge. The six divergent
// ones split three ways. In 2-16 the live session was born working while the
// replay starts ready, so the ordered comparison shifts by one. In 2-2 and
// 2-21 the replay misses a live ready → working → ready that the daemon logged
// ~2-3 s after a segment roll. In 1-3, 2-13 and 5-1 the replay adds the 2-1
// cell's debounce-coalesced ready → working → ready after a turn (after every
// turn in 5-1, where the first one matches a live flip). Each cell's notes and
// caveats name its own case. No other field moved.
//
// #2190 phase 2, second part, adds 4 mistral-vibe-v3 recordings made on Vibe
// 3.2.9 (2-5, 2-10, 2-11, 5-8): Recordings +4 and Divergent and
// DivergentByCountsAndKinds +2 each. 2-11 and 5-8 do not diverge. In 2-5 the
// replay adds the debounce-coalesced ready → working → ready described above.
// In 2-10 it misses the queued turn: see the Stop census for why. No other
// field moved.
//
// 2-12, a /compact on Vibe 3.2.9, adds one to each of the same three fields.
// The replay places the compaction within 3 ms of the daemon's own log and
// diverges only by that same ready → working → ready after each of the two
// turns.
//
// #2192 adds the first kiro-ide recording (2-1), one to each of the same three
// fields. It diverges the way mistral-vibe-v3's 2-16 does: Kiro creates the
// transcript with the prompt in it, so the live session is born working, while
// the replay starts every session ready.
//
// #2190's lifetimes, 1-2, 1-4 and 4-1 on Vibe 3.2.9, add three to each of the
// same three fields. Two of those recordings hold several sessions, and the
// comparison is of the first one, the one the replay follows. All three have
// the same ready → working → ready after a turn (in 1-4 only after the second,
// in 4-1 after both), and a session the daemon admitted as working where the
// replay starts it from ready: the first in 1-2 and 4-1, and in 1-4 the resumed
// one, whose row returns in working. No other field moved.
//
// #2190's rewind and loop, 1-6 and 2-7 on Vibe 3.2.9, add two to each of the
// same three fields. In 1-6 the replay has the extra ready → working → ready
// after each of the three turns, as in 1-4. In 2-7 it has six transitions and
// the daemon twelve: at the first and third turn-end hook the replay's last
// 2 s window is older than the end of the turn's shell command, so it still
// sees an open tool and stays in working (issue1695_stop_hook_test.go), and
// it has none of the settle and re-open the daemon logged at the /goal.
//
// #2190's retried cells, 2-6, 2-15 and 2-17 on Vibe 3.2.9 with the daemon of
// #2336, add three to Recordings and two to each of the other two fields. 2-17
// does not diverge: the replay shows its waiting 3.6 s late, but in order. In
// 2-6 the replay has the extra ready → working → ready, after the fourth turn
// only. In 2-15 it has one after the second turn, misses the one the daemon
// logged 2.0 s after the ! command's records, and starts from ready where the
// daemon admitted the session as working. No other field moved.
//
// #2192's first half of the core scenarios, 1-1, 1-3, 1-8, 2-13, 2-17 and 5-2 on
// Kiro IDE 1.7.76, adds six to each of the same three fields. All six diverge
// for the reason 2-1 does: each golden has one transition more than the
// daemon's log, that first ready → working. No other field moved.
//
// #2192's second half, 1-2, 2-2, 2-14 and 4-1, adds four to each of the same
// three fields. All four have that first ready → working; in 1-2 and 4-1, which
// hold several sessions, the comparison is of the first. 2-14 also ends in ready
// where the daemon logged error: the replay of the recorded events reads the
// transcript without its session.json, and only that file says failed. (The
// replay of a transcript alone puts it there, and ends in error.) No other field
// moved.
var censusOfTheCommittedCatalog = catalogCensus{
	Recordings:                467,
	Zero:                      2,
	Fabricated:                3,
	Divergent:                 218,
	DivergentByCountsAndKinds: 217,
	UnpairedSidecars:          0,
	PairedButUngraded:         118,
}

// literal renders the census as the Go source to paste over the declaration
// above. Rendering it from the measured value — rather than reporting the
// numbers in prose and leaving a human to transcribe them — is the entire
// mechanism: a transcription step is where #1478's error entered.
func (c catalogCensus) literal() string {
	var b strings.Builder
	b.WriteString("var censusOfTheCommittedCatalog = catalogCensus{\n")
	// gofmt aligns a struct literal's values one space past the longest
	// "Name:", so the width is derived rather than hardcoded. A fixed width
	// would silently stop being gofmt-clean the moment a field is added, and
	// the printed block would then no longer be what the file must contain —
	// which is the one property the whole idiom rests on.
	width := 0
	for _, f := range c.fields() {
		if n := len(f.name) + 1; n > width {
			width = n
		}
	}
	for _, f := range c.fields() {
		fmt.Fprintf(&b, "\t%-*s %d,\n", width, f.name+":", f.value)
	}
	b.WriteString("}\n")
	return b.String()
}

// alignedFieldLine renders the one line literal() must contain for a field:
// its name and ITS OWN value, bound together in one string.
//
// Bound rather than checked apart, because that is the property the pasted
// block rests on and the one an independent pair of Contains calls cannot see.
// #1517 replaced a hand-typed verbatim list here with two separate
// substring checks — "the name appears" and "the value appears somewhere" — and
// a literal() that paired every field with its NEIGHBOUR's value satisfied
// both, stayed gofmt-canonical, kept the right line count, and shipped a census
// of garbage past the whole package (measured, on review).
//
// The width is re-derived by the same rule literal() uses. Do NOT "simplify"
// that by having literal() call this function: the moment the renderer and the
// expectation share one implementation, every assertion below is comparing a
// string to itself and passes for any pairing whatsoever. The duplication IS
// the test. It is not tautological as written, because the round-trip through
// go/format in TestCensusLiteralIsValidPasteableSource is an independent
// authority on the width, and this function pins the pairing that round-trip
// cannot see.
func (c catalogCensus) alignedFieldLine(f censusField) string {
	width := 0
	for _, other := range c.fields() {
		if n := len(other.name) + 1; n > width {
			width = n
		}
	}
	return fmt.Sprintf("\t%-*s %d,\n", width, f.name+":", f.value)
}

// censusField pairs a figure with the name it is declared and reported under,
// so the literal, the diff and the failure message cannot drift apart in naming
// or in order.
type censusField struct {
	name  string
	value int
}

// fields is the one enumeration of the census. Every renderer below ranges over
// it, for the reason driftPercentiles is ranged over by both its computation
// and its rendering: a figure added to one side only either never prints or
// prints a zero from nowhere.
func (c catalogCensus) fields() []censusField {
	return []censusField{
		{"Recordings", c.Recordings},
		{"Zero", c.Zero},
		{"Fabricated", c.Fabricated},
		{"Divergent", c.Divergent},
		{"DivergentByCountsAndKinds", c.DivergentByCountsAndKinds},
		{"UnpairedSidecars", c.UnpairedSidecars},
		{"PairedButUngraded", c.PairedButUngraded},
	}
}

// diff names every figure on which two censuses disagree, in declaration order,
// or returns nil when they agree exactly.
//
// It names the figures rather than reporting a bare "stale" boolean because
// WHICH figure moved is the whole diagnosis: Zero falling by one is a
// zero-transition recording rescued, Divergent rising by one is a
// replay-fidelity regression, and Recordings moving at all means the catalog or
// the walk changed underneath both.
func (c catalogCensus) diff(other catalogCensus) []string {
	var moved []string
	mine, theirs := c.fields(), other.fields()
	for i := range mine {
		if mine[i].value == theirs[i].value {
			continue
		}
		moved = append(moved, fmt.Sprintf("%s: committed %d, measured %d",
			mine[i].name, mine[i].value, theirs[i].value))
	}
	return moved
}

// divergesByCountsAndKinds is the NEAR-MISS spelling: "the transition counts
// differ, or the kind sets do". It is the one that reads as a restatement of
// Diverges and is not one — it misses an equal-length replay whose transitions
// are the same set in the wrong ORDER, which is how a whole comparison table
// came out one low.
//
// It is named, and named HERE rather than in extended_check.go, on purpose:
// the point of #1503 is that a counting rule with no name gets re-spelled
// slightly differently at each site, so the wrong spelling earns a name too —
// but it is test-only, and giving it a method beside Diverges in production
// would invite a caller.
func divergesByCountsAndKinds(ec *extendedCheck) bool {
	return ec.RecordedCount != ec.ReplayedCount || kindSetsDiffer(ec)
}

// divergesByOrderOrKinds is main.go's FORMER exit-code spelling, kept only so
// the census can measure that collapsing it onto Diverges changed nothing.
func divergesByOrderOrKinds(ec *extendedCheck) bool {
	return ec.Diverges() || kindSetsDiffer(ec)
}

// kindSetsDiffer is the disjunct both near-misses share.
func kindSetsDiffer(ec *extendedCheck) bool {
	return len(ec.MissingKinds) > 0 || len(ec.ExtraKinds) > 0
}

// TestCatalogCensusMatchesTheCommittedFigures is #1503's deliverable: it walks
// the catalog, counts each population with the named predicates, prints the
// pasteable literal whether or not anything moved, and fails when the committed
// literal has gone stale.
//
// It runs its own walk rather than folding into
// TestSidecarReplayAgreesWithTheDaemonsOwnLog, matching the trade
// forEachSidecarRecording's doc comment already records for #1480's gate: the
// re-replay costs a couple of seconds and buys full independence between gates.
// What is NOT duplicated is the classification — every count comes from the
// predicates on extendedCheck, so the two gates cannot disagree about what they
// are counting even though they count separately.
func TestCatalogCensusMatchesTheCommittedFigures(t *testing.T) {
	var measured catalogCensus
	// main.go's former exit-code spelling, kept here as a MEASUREMENT rather
	// than a claim. Diverges' doc comment argues the extra disjuncts are
	// structurally unreachable; this counts them over the whole catalog so the
	// refactor that collapsed them is evidenced instead of reasoned.
	var wideSpelling int
	// Both directions. Collecting only one of them reports "disagree on 0
	// recording(s)" whenever the other spelling is a strict SUBSET, which is
	// the commonest way for two predicates to differ and reads as a message bug
	// rather than as the finding it is.
	var disagreed []string

	measured.Recordings = forEachSidecarRecording(t, func(name string, ec *extendedCheck) {
		measured.count(ec)
		wide := divergesByOrderOrKinds(ec)
		if wide {
			wideSpelling++
		}
		if wide != ec.Diverges() {
			disagreed = append(disagreed, fmt.Sprintf("%s (Diverges=%t, ordered-or-kinds=%t)",
				name, ec.Diverges(), wide))
		}
	})

	sidecars, unpaired := countSidecars(t)
	measured.UnpairedSidecars = unpaired
	measured.PairedButUngraded = sidecars - unpaired - measured.Recordings

	t.Logf("#1503 catalog census, measured over %d sidecar-driven recordings "+
		"(of %d recorded sidecars on disk):\n\n%s",
		measured.Recordings, sidecars, measured.literal())

	// The count check is strictly redundant — every disagreeing recording is
	// already in `disagreed`, so an empty slice implies equal counts. It stays
	// as a cross-check on the COLLECTION rather than on the predicates: a bug
	// in the append above would otherwise make this arm silently unfalsifiable,
	// which is the failure mode this whole file is about. Noted rather than
	// deleted, because the same diff removes a genuinely redundant disjunction
	// from main.go and the two calls deserve to be distinguishable.
	if wideSpelling != measured.Divergent || len(disagreed) > 0 {
		t.Errorf("the two divergence spellings disagree (Diverges %d, ordered-or-kinds %d) on "+
			"%d recording(s):\n  %s\nmain.go's exit code was collapsed onto Diverges on the "+
			"grounds that they cannot differ, so this is that grounds failing, not a cosmetic "+
			"difference",
			measured.Divergent, wideSpelling, len(disagreed), firstFew(disagreed, 5))
	}

	// Computed BEFORE the guards below, so their messages can name what moved.
	// A guard that fatals on a shrinking population while suppressing the
	// per-figure diff invites the developer to confirm the shrink is genuine
	// and bulk-paste the literal — blessing any other regression that landed in
	// the same window, which is exactly the transcription step this file exists
	// to remove.
	moved := censusOfTheCommittedCatalog.diff(measured)

	// Fail-loudly guards, ahead of the equality check, because the equality
	// check's advice is "paste the measured literal" — which is the wrong move
	// when the measurement itself broke. Both are ways for the census to come
	// back smaller while every count in it is honest about what it saw.
	if measured.Recordings < censusOfTheCommittedCatalog.Recordings {
		t.Fatalf("the walk reached %d sidecar-driven recordings but the committed census was "+
			"taken over %d — the population SHRANK. Do not paste the new literal until you "+
			"know a recording was genuinely retired: a walk that stopped pairing recordings "+
			"with their sidecars reports exactly this, with every other figure quietly scaled "+
			"down to match. Everything that moved: %s",
			measured.Recordings, censusOfTheCommittedCatalog.Recordings, strings.Join(moved, "; "))
	}
	if measured.Divergent == 0 && censusOfTheCommittedCatalog.Divergent > 0 {
		t.Fatalf("no recording diverges at all, where the committed census counts %d — the "+
			"comparison has stopped comparing. This is the shape #1326 and #1342 were both "+
			"about, and it reads as an improvement from the inside. Everything that moved: %s",
			censusOfTheCommittedCatalog.Divergent, strings.Join(moved, "; "))
	}

	if len(moved) == 0 {
		return
	}
	t.Errorf("the committed catalog census is STALE — %s.\n\n"+
		"These figures are quoted in doc comments and in every replay PR body, so a stale "+
		"one is restated downstream with full confidence; that is the failure #1503 exists "+
		"to close. Paste this over censusOfTheCommittedCatalog, with a reason per moved "+
		"figure in the PR body:\n\n%s",
		strings.Join(moved, "; "), measured.literal())
}

// count adds one recording to every population whose predicate it satisfies.
func (c *catalogCensus) count(ec *extendedCheck) {
	if ec.ReproducesNothing() {
		c.Zero++
	}
	if ec.Fabricates() {
		c.Fabricated++
	}
	if ec.Diverges() {
		c.Divergent++
	}
	if divergesByCountsAndKinds(ec) {
		c.DivergentByCountsAndKinds++
	}
}

// countSidecars returns how many recorded sidecars exist under the catalog and
// how many of them the walk cannot pair, because no name in transcriptNames
// sits beside them.
//
// It stats rather than replays, so it costs milliseconds and, more to the
// point, it cannot be fooled by the very pairing it is measuring: asking the
// walk how much the walk missed would always answer zero.
func countSidecars(t *testing.T) (total, unpaired int) {
	t.Helper()
	root := replaydataRoot(t)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Base(path) != eventsSidecarName {
			return nil
		}
		total++
		if _, ok := pairedTranscript(filepath.Dir(path)); !ok {
			unpaired++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk replaydata/agents: %v", err)
	}
	// The vacuity guard this file's own subject matter demands: a walk that
	// found no sidecar at all reports zero unpaired ones, which reads as
	// "nothing is being missed" — the most reassuring possible spelling of a
	// broken measurement.
	if total == 0 {
		t.Fatal("no events.jsonl sidecar found under replaydata/agents — the accounting is vacuous")
	}
	return total, unpaired
}

// firstFew renders at most n items with a count of the remainder. A predicate
// disagreement can involve a third of the catalog, and a failure that prints a
// hundred paths buries the one fact the reader needs; five names are enough to
// see the shape and the count carries the scale.
func firstFew(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, "\n  ")
	}
	return fmt.Sprintf("%s\n  ... and %d more", strings.Join(items[:n], "\n  "), len(items)-n)
}

// divergenceWitness is the ONE recording in the committed catalog whose replay
// diverges while its transition COUNTS and its kind SETS both agree with the
// daemon's: four recorded, four replayed, the same two kinds on both sides, and
// pair 0 swapped (daemon working→ready, replay ready→working).
//
// It is the recording that separates Diverges from the most plausible near-miss
// spelling of it, so it is pinned by name — the trap #1503 is about is a
// counting rule that looks like a restatement and silently omits one recording.
const divergenceWitness = "copilot/scenarios/1-4_session-resume/recordings/2026-08-05-19-02-01_irrlichd-0.5.9+4b58365/transcript.jsonl"

// TestDivergesCatchesTheOrderSwapThatCountsAndKindsMiss is a LOCK, not a defect
// test: it passes on main by construction, because Diverges is already the
// established definition. What it pins is that the near-miss remains a near
// MISS — that the catalog still contains a witness distinguishing the two, so
// the distinction cannot quietly become academic and then be "simplified" away
// by a future reader who cannot see why the spelling matters.
//
// The SIZE of the difference is not asserted here; it is
// censusOfTheCommittedCatalog's Divergent minus DivergentByCountsAndKinds, both
// machine-generated. This test names the recording that difference is made of.
func TestDivergesCatchesTheOrderSwapThatCountsAndKindsMiss(t *testing.T) {
	ec := extendedCheckOf(t, divergenceWitness)

	// The vacuity guards. Each of these failing means the witness has been
	// replaced by a re-recording and no longer witnesses anything, so the
	// assertion below would still pass while proving nothing.
	if ec.RecordedCount != ec.ReplayedCount {
		t.Fatalf("%s: daemon recorded %d transitions and replay reproduced %d — the witness is "+
			"a witness BECAUSE the counts agree; it has been re-recorded and this test no "+
			"longer means what it says", divergenceWitness, ec.RecordedCount, ec.ReplayedCount)
	}
	if len(ec.MissingKinds) > 0 || len(ec.ExtraKinds) > 0 {
		t.Fatalf("%s: kind sets no longer agree (missing %v, extra %v) — the witness is a "+
			"witness BECAUSE they do", divergenceWitness, ec.MissingKinds, ec.ExtraKinds)
	}

	if !ec.Diverges() {
		t.Fatalf("%s no longer diverges — the catalog has lost its only recording where an "+
			"ORDER-only divergence is visible, so nothing distinguishes Diverges from the "+
			"counts-and-kinds spelling any more. Find a replacement witness rather than "+
			"deleting this test", divergenceWitness)
	}
	t.Logf("%s: %d recorded / %d replayed, kinds agree, %d ordered mismatch(es) — %+v",
		divergenceWitness, ec.RecordedCount, ec.ReplayedCount, len(ec.OrderedMismatches),
		ec.OrderedMismatches)
}

// TestCensusDiffNamesEveryStaleShape is the mutation evidence #1503's
// acceptance criterion asks for, committed as a corpus rather than described in
// the PR body: a generator that nobody has watched fail has bought nothing.
//
// Each row is a deliberately-stale committed literal paired with the verdict
// the comparison MUST return for it. The want:nil row is the vacuity guard —
// without it, a diff that reported every census as stale would satisfy every
// other row here and be indistinguishable from one that works.
//
// This is the unit half. The catalog half — the real gate going red against a
// hand-staled censusOfTheCommittedCatalog — is pasted verbatim in the PR body,
// because it cannot be committed without leaving the suite permanently red.
func TestCensusDiffNamesEveryStaleShape(t *testing.T) {
	// The rows below perturb the committed census, and read it from the
	// declaration rather than restating it — a fixture labelled "as of this
	// commit" is the same hand-typed copy this file exists to remove, one
	// layer down.
	current := censusOfTheCommittedCatalog
	with := func(f func(*catalogCensus)) catalogCensus {
		c := current
		f(&c)
		return c
	}
	// moved renders the verdict for one perturbed field, taking the MEASURED
	// half from the live census rather than restating it.
	//
	// The rows below used to spell their expectations out in full — "Divergent:
	// committed 139, measured 140" — which put a hand-typed copy of every
	// census figure in the corpus that exists to remove hand-typed copies. It
	// held only while the census stood still: #1517 widened the walk, the
	// census legitimately moved, and seven of these rows failed for a reason
	// none of them is about. What each row pins is the SHAPE of the verdict and
	// the perturbation that provokes it; the figure is the census's business.
	moved := func(field string, committed int) string {
		for _, f := range current.fields() {
			if f.name == field {
				return fmt.Sprintf("%s: committed %d, measured %d", field, committed, f.value)
			}
		}
		t.Fatalf("no census field named %q — the corpus names a figure that no longer exists", field)
		return ""
	}

	for _, tc := range []struct {
		name      string
		committed catalogCensus
		want      []string
	}{
		{
			name:      "a census that still describes the catalog is not stale",
			committed: current,
			want:      nil,
		},
		{
			// #1478's exact error, reproduced as data: a divergence count one
			// low, internally consistent, and invisible without re-measuring.
			name:      "divergent one low — #1478's error",
			committed: with(func(c *catalogCensus) { c.Divergent-- }),
			want:      []string{moved("Divergent", current.Divergent-1)},
		},
		{
			// The other direction. A count that only ever fails when it is too
			// LOW blesses a regression that raises it.
			name:      "divergent one high — a fidelity regression left uncounted",
			committed: with(func(c *catalogCensus) { c.Divergent++ }),
			want:      []string{moved("Divergent", current.Divergent+1)},
		},
		{
			// The near-miss converging on Diverges means the catalog lost its
			// only order-only witness — a coverage loss that looks like
			// agreement.
			name:      "the near-miss spelling stopped being a near miss",
			committed: with(func(c *catalogCensus) { c.DivergentByCountsAndKinds = current.Divergent }),
			want:      []string{moved("DivergentByCountsAndKinds", current.Divergent)},
		},
		{
			// The shape #1342 and #1478 both moved: a zero-transition recording
			// rescued, with the doc comments still claiming the old figure.
			name:      "zero stale at its pre-#1478 value",
			committed: with(func(c *catalogCensus) { c.Zero = 4 }),
			want:      []string{moved("Zero", 4)},
		},
		{
			// #1960 bumped the live Fabricated to 3, which is what this row's
			// prior hardcoded literal (3) had been using to mean "one more than
			// current" — the two collided and the row silently stopped testing
			// anything (diff() = [] instead of a reported staleness), caught
			// only because this table's own vacuity guard forced a real
			// measurement rather than a repeated literal. Derived from current
			// like the Divergent rows above, so a future legitimate Fabricated
			// move can't repeat the collision.
			name:      "fabricated stale — the count that must never rise unnoticed",
			committed: with(func(c *catalogCensus) { c.Fabricated = current.Fabricated + 1 }),
			want:      []string{moved("Fabricated", current.Fabricated+1)},
		},
		{
			// This population is what the Go walk cannot pair at all. It is 0,
			// and a committed non-zero value would be claiming the gates are
			// blind to recordings they now read — the state #1517 closed.
			name:      "the unpaired-sidecar population moved",
			committed: with(func(c *catalogCensus) { c.UnpairedSidecars = 29 }),
			want:      []string{moved("UnpairedSidecars", 29)},
		},
		{
			// Moves when the walk's skip conditions change — a store adapter
			// gaining an fswatcher trace, or a pairing rule quietly widening.
			name:      "the ungraded population moved",
			committed: with(func(c *catalogCensus) { c.PairedButUngraded = 54 }),
			want:      []string{moved("PairedButUngraded", 54)},
		},
		{
			// The denominator rots on its own schedule: every promotion or
			// retirement moves it, and nothing else in the census need change.
			name:      "the denominator alone went stale",
			committed: with(func(c *catalogCensus) { c.Recordings = 300 }),
			want:      []string{moved("Recordings", 300)},
		},
		{
			// Everything at once, in declaration order — a census pasted from a
			// different branch names every figure rather than the first one.
			name: "every figure moved, and every one is named",
			// Every field is perturbed by a distinct non-zero delta rather than
			// set to fixed values: a constant that happens to equal the live
			// figure silently drops its line from the expected verdict, which
			// is how this row would stop testing "every one is named" without
			// failing. UnpairedSidecars reached exactly that state at 0.
			committed: with(func(c *catalogCensus) {
				c.Recordings -= 9
				c.Zero += 3
				c.Fabricated += 2
				c.Divergent += 5
				c.DivergentByCountsAndKinds += 5
				c.UnpairedSidecars += 7
				c.PairedButUngraded -= 4
			}),
			want: []string{
				moved("Recordings", current.Recordings-9),
				moved("Zero", current.Zero+3),
				moved("Fabricated", current.Fabricated+2),
				moved("Divergent", current.Divergent+5),
				moved("DivergentByCountsAndKinds", current.DivergentByCountsAndKinds+5),
				moved("UnpairedSidecars", current.UnpairedSidecars+7),
				moved("PairedButUngraded", current.PairedButUngraded-4),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.committed.diff(current)
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("diff() = %v, want %v", got, tc.want)
			}
			// The literal is what a developer pastes in response, so a row that
			// reports staleness must also render the CORRECTED figures. A
			// generator whose message is right and whose literal is stale is
			// the same defect one layer down.
			if len(tc.want) == 0 {
				return
			}
			assertLiteralCarriesEveryField(t, current)
		})
	}
}

// assertLiteralCarriesEveryField requires c's pasteable literal to hold every
// field's line, name and value together.
func assertLiteralCarriesEveryField(t *testing.T, c catalogCensus) {
	t.Helper()
	lit := c.literal()
	for _, f := range c.fields() {
		if want := c.alignedFieldLine(f); !strings.Contains(lit, want) {
			t.Errorf("literal() does not carry %s beside its measured value; "+
				"want the line %q:\n%s", f.name, want, lit)
		}
	}
}

// TestCensusLiteralIsValidPasteableSource pins the property that makes the whole
// idiom work: the printed block is the declaration's own source text, so pasting
// it is a mechanical substitution rather than a transcription. A literal that
// merely REPORTS the numbers puts a human retyping step back in the exact place
// #1478's error entered.
func TestCensusLiteralIsValidPasteableSource(t *testing.T) {
	lit := censusOfTheCommittedCatalog.literal()
	const wantPrefix = "var censusOfTheCommittedCatalog = catalogCensus{\n"
	if !strings.HasPrefix(lit, wantPrefix) {
		t.Errorf("literal() does not open with the declaration it replaces:\n%s", lit)
	}
	if !strings.HasSuffix(lit, "}\n") {
		t.Errorf("literal() is not a closed composite literal:\n%s", lit)
	}
	// One line per field plus the two braces. Without this a field added to
	// fields() and forgotten in the expectations below would still satisfy
	// every Contains check, and the pinned alignment would silently describe a
	// literal the file no longer contains.
	if got, want := strings.Count(lit, "\n"), len(censusOfTheCommittedCatalog.fields())+2; got != want {
		t.Errorf("literal() has %d lines, want %d (one per field plus both braces):\n%s",
			got, want, lit)
	}
	// The alignment is checked by running the block through gofmt itself and
	// requiring it back unchanged, which IS the property the idiom rests on: a
	// literal that is correct but misaligned is reformatted on the next gofmt
	// run and stops being byte-identical to what this test prints.
	//
	// It used to be pinned as seven verbatim lines carrying the committed
	// figures. That spelling asserted the alignment and the CENSUS at once, so
	// it failed whenever a figure legitimately moved — #1517 widened the walk
	// and it broke, having caught nothing about alignment. Round-tripping is
	// also strictly stronger: the verbatim list could only confirm the widths
	// someone typed, while gofmt is the authority those widths were guessing
	// at. It is not tautological, because literal() derives the column itself
	// rather than deferring to go/format.
	if formatted, err := format.Source([]byte(lit)); err != nil {
		t.Errorf("literal() is not valid Go source (%v):\n%s", err, lit)
	} else if string(formatted) != lit {
		t.Errorf("literal() is not gofmt-canonical, so the pasted block would be reformatted "+
			"and stop matching what this test prints.\n got:\n%s\nwant:\n%s", lit, formatted)
	}
	// Each field still has to appear beside ITS OWN value. Checking the name
	// and the value as two independent substrings is satisfied by a literal
	// that pairs every field with the wrong figure, which is worse than an
	// omission: the pasted block would be gofmt-clean and wrong.
	for _, f := range censusOfTheCommittedCatalog.fields() {
		if want := censusOfTheCommittedCatalog.alignedFieldLine(f); !strings.Contains(lit, want) {
			t.Errorf("literal() is missing the gofmt-aligned line %q for %s:\n%s",
				want, f.name, lit)
		}
	}
}
