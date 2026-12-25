// Spec-derived expectation validation. expected.jsonl is per-scenario
// — written BEFORE the recording, anchored to the spec's Expected:
// bullets. Re-records do NOT rewrite it. Its purpose is to encode
// "these are the spec-grounded assertions the daemon must satisfy."
//
// A daemon change that drifts from the spec must FAIL expected.jsonl
// validation. The committed assertions are the regression contract.
//
// File shape (one meta line + N phase lines):
//
//   {"schema_version":1,"scenario_id":"...","source":"...","notes":"..."}
//   {"phase":"session_birth","expected_state":"ready","relative_to":"start","max_delay_ms":1000,"text":"..."}
//   {"phase":"pid_bind","kind":"pid_discovered","relative_to":"session_birth","max_delay_ms":1000,"text":"..."}
//   ...
//
// See .claude/skills/ir:onboarding-factory/assess/SKILL.md for the
// spec-authoring workflow.
//
// # Relationship to tools/onboarding-factory/cmd/replay's extended check
//
// There are two validators in this repo and they are orthogonal — neither
// overrides the other, because they answer different questions:
//
//   - THIS validator (spec-intent): "does the daemon's recorded behaviour
//     satisfy the spec-grounded assertions?" It compares events.jsonl
//     against the hand-authored expected.jsonl. A failure here means the
//     daemon drifted from the spec — a behaviour regression.
//   - tools/onboarding-factory/cmd/replay/extended_check.go (recording-fidelity): "does the
//     deterministic replay reproduce the same state transitions the live
//     daemon recorded in the sidecar?" It compares replayed transitions
//     against the recorded ones. A failure here means the replay engine
//     drifted from the daemon — a replay-fidelity bug, not necessarily a
//     behaviour regression.
//
// When they disagree: this validator is authoritative for "is the
// behaviour correct" (spec is the contract); extended_check is
// authoritative for "is replay faithful to the recording." A spec failure
// is fixed in the daemon (or, if intended, by updating the spec); an
// extended-check-only failure is fixed in the replay engine.

package validate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"irrlicht/tools/onboarding-factory/internal/matrix"

	"irrlicht/core/domain/lifecycle"
)

// ExpectedMeta is the first line of expected.jsonl — file-wide
// metadata. The validator carries this through into the report so
// downstream tooling can show source/notes alongside per-phase
// verdicts.
//
// KnownFailing marks a scenario whose validation is currently
// expected to fail because of a known daemon-side gap (cite the
// issue number in Notes). The validator still RUNS and surfaces the
// failure detail per phase; what changes is that the test wrapper
// (expected_test.go) and the CI path (replay-fixtures.sh) DON'T
// turn red. The phase-by-phase output stays visible so the
// maintainer can see when the gap closes. Remove this flag once the
// daemon issue is fixed and the recording re-records cleanly.
type ExpectedMeta struct {
	SchemaVersion int    `json:"schema_version"`
	ScenarioID    string `json:"scenario_id"`
	Source        string `json:"source"`
	Notes         string `json:"notes,omitempty"`
	KnownFailing  bool   `json:"known_failing,omitempty"`
	// Observations carries the go-test-style assertions over the recording's
	// metric vector (model / cost / tokens), beyond the lifecycle-state phases.
	// Absent → no hard metric assertions (the soft-diff vs the prior recording
	// still runs in ValidateObservations).
	Observations *ObservationSpec `json:"observations,omitempty"`
	// TranscriptAssertions verify durable record content that lifecycle phases
	// and replay-summary metrics cannot express, such as exact tool rounds.
	TranscriptAssertions []RecordAssertion `json:"transcript_assertions,omitempty"`
	// EventAssertions verify relationships between captured daemon events that
	// lifecycle phases cannot express, such as distinct PIDs and path ownership.
	EventAssertions []RecordAssertion `json:"event_assertions,omitempty"`
	// SessionUpdateAssertions verify captured API session-update frames.
	SessionUpdateAssertions []RecordAssertion `json:"session_update_assertions,omitempty"`
}

// ObservationSpec is the optional metric-assertion block of an expected.jsonl
// meta line. Model asserts exact equality; ModelNonempty asserts only that a real
// name was reported, for a cell whose model depends on the account it runs under
// (#440). Numeric fields assert nonzero. The full vector is additionally soft-diffed against the prior
// recording within TolerancePct — see ValidateObservations.
type ObservationSpec struct {
	Model         string  `json:"model,omitempty"`          // exact-match assertion (categorical)
	ModelNonempty bool    `json:"model_nonempty,omitempty"` // any real model name: not empty, not "unknown"
	CostNonzero   bool    `json:"cost_nonzero,omitempty"`   // estimated_cost_usd > 0
	TokensNonzero bool    `json:"tokens_nonzero,omitempty"` // cum_input+output > 0
	TolerancePct  float64 `json:"tolerance_pct,omitempty"`  // soft-diff band vs prior (default 50)

	// Direct context/token assertions (#766) for adapters whose parser exposes a
	// complete context vector. This vector is distinct from the cumulative input
	// and output token fields that TokensNonzero covers.
	TotalTokensNonzero        bool `json:"total_tokens_nonzero,omitempty"`        // summary.total_tokens > 0
	ContextWindowNonzero      bool `json:"context_window_nonzero,omitempty"`      // summary.context_window > 0
	ContextUtilizationNonzero bool `json:"context_utilization_nonzero,omitempty"` // summary.context_utilization_percentage > 0
	// CumulativeTokensEquals asserts the replay's cumulative input plus output
	// total. A pointer distinguishes an omitted assertion from an explicit zero.
	CumulativeTokensEquals *int64 `json:"cumulative_tokens_equals,omitempty"`
}

// ExpectedPhase is one line of expected.jsonl after the meta line.
// Exactly one of ExpectedState / Kind must be set:
//   - ExpectedState ("ready"|"working"|"waiting") matches a state_transition.
//   - Kind matches an event whose .kind field equals it (e.g. "pid_discovered").
//
// Phases form a DAG via RelativeTo. "start" refers to the recording's
// first event timestamp. All other RelativeTo values must reference
// a phase declared EARLIER in the file (no forward refs).
//
// Session-identity predicates (optional, mutually exclusive):
//   - SameSessionAs: <phase name> — the matched event's session_id
//     must equal the session_id matched by an earlier-named phase.
//     Use this to pin a phase to a specific session row (e.g. assert
//     v2_turn_start fires on the SAME session as v2_session_birth,
//     not on a leftover transition from v1). When that session is a
//     placeholder ("proc-<pid>"), the session Irrlicht replaced it with
//     counts as the same one: see placeholderReplacements.
//   - NewSession: true — the matched event's session_id must NOT
//     equal any previously-matched phase's session_id. Use this to
//     assert "this phase happens on a brand-new session" (e.g. the
//     post-/clear UUID after session-reset).
//
// SessionIDPrefix (optional, combinable with NewSession) additionally
// requires the matched event's session_id to start with this string.
// events.jsonl carries no adapter field on state_transition/pid_discovered
// events, so a concurrent multi-adapter recording can't be disambiguated by
// adapter identity directly; session_id shape is often adapter-specific
// (e.g. mistral-vibe's reconciled real sessions are "session_<ts>_<hash>",
// distinct from presession "proc-<pid>" rows and from other adapters' own
// session-id formats), so a prefix filter is a lightweight way to pin
// new_session matching to the intended adapter's session in a shared,
// multi-agent-workspace recording (see #988 item 5).
type ExpectedPhase struct {
	Phase         string `json:"phase"`
	ExpectedState string `json:"expected_state,omitempty"`
	Kind          string `json:"kind,omitempty"`
	RelativeTo    string `json:"relative_to,omitempty"`
	MaxDelayMs    int64  `json:"max_delay_ms,omitempty"`
	// MinDelayMs is a FLOOR on the match, not a post-hoc assertion: candidates
	// closer to the anchor than this are skipped, so a terminal-hold phase can
	// bind past a variable number of intermediate cycles instead of latching
	// onto the first match (#1333 / B5). Without it, a hold phase anchored at
	// the start of an autonomous loop binds to the first `ready` and fails its
	// hold on the next iteration — the copilot 2-8 cell worked around this by
	// enumerating intermediate cycles purely as matcher anchors, which pins a
	// count that is itself debounce-dependent. Composes with MaxDelayMs as a
	// window: min filters candidates, max rejects the one that matched.
	MinDelayMs        int64  `json:"min_delay_ms,omitempty"`
	DurationAtLeastMs int64  `json:"duration_at_least_ms,omitempty"`
	SameSessionAs     string `json:"same_session_as,omitempty"`
	// ParentSessionSameAs requires a lifecycle event's parent_session_id to
	// equal the session ID matched by an earlier phase. It pins ownership,
	// rather than merely proving that a child linked to some parent.
	ParentSessionSameAs string   `json:"parent_session_same_as,omitempty"`
	NewSession          bool     `json:"new_session,omitempty"`
	SessionIDPrefix     string   `json:"session_id_prefix,omitempty"`
	Invariants          []string `json:"invariants,omitempty"`
	Trigger             string   `json:"trigger,omitempty"` // documentation-only this iteration
	Text                string   `json:"text,omitempty"`

	// Profiles refines this phase for one execution profile, keyed by the
	// profile name ("cli-local", "desktop-local"). A profile with no entry
	// uses the phase as written, so adding an override cannot change how any
	// other profile is graded.
	Profiles map[string]PhaseProfileOverride `json:"profiles,omitempty"`

	// acceptStates is the resolved state set for the profile currently under
	// validation, filled in by resolvePhasesForProfile. Unexported on purpose:
	// the report serializes Definitions verbatim, and a resolved copy of the
	// spec must not leak into it as though the author had written it.
	acceptStates []string
}

// PhaseProfileOverride adjusts one phase for one execution profile.
//
// It exists because the same spec sentence can describe different observable
// event shapes depending on how the profile launches the agent. The motivating
// case is session birth: `claude` launches and idles, so a CLI session is born
// `ready`; under Claude Desktop, submitting the prompt is the act that CREATES
// the session, so the row appears already `working` and only reaches `ready`
// when the first turn ends. One phase asserting `ready` within 1s therefore
// measured birth latency under cli-local and first-turn DURATION under
// desktop-local.
//
// An override narrows or widens the accepted STATES only. It cannot move an
// anchor, relax a delay budget, or skip a phase — a spec that needs those is
// describing a different assertion and should say so as its own phase.
type PhaseProfileOverride struct {
	// ExpectedStates lists every state that satisfies the phase under this
	// profile. More than one entry is legitimate where the daemon's own
	// bookkeeping decides which appears: under desktop-local a session is
	// born `working` when transcript activity reaches the daemon first, and
	// `ready` when PID discovery wins that race (measured: 10 of 11
	// recordings the first way, 1 the second). Both are the same
	// user-observable fact — the session exists.
	ExpectedStates []string `json:"expected_states,omitempty"`
}

// expectedStateVocabulary mirrors core's session.CanonicalStates(). The
// factory is a separate Go module and cannot import the daemon's domain
// package, so this is the one place the vocabulary is restated; it names ALL
// four states deliberately, both because a partial list is what
// tools/state-vocabulary-lint.sh exists to catch and because a validator that
// silently accepted an unknown state would report the author's typo as a
// scenario failure.
var expectedStateVocabulary = []string{"working", "waiting", "ready", "error"}

// ExpectedResult is the per-phase verdict for an expected.jsonl file
// validated against an events.jsonl recording.
type ExpectedResult struct {
	Phase     string    `json:"phase"`
	Pass      bool      `json:"pass"`
	MatchedTs time.Time `json:"matched_ts,omitempty"`
	// DeltaMs is matched_ts - anchor_ts. Serialized even when 0 because
	// 0 is a meaningful value: it means the phase matched exactly at the
	// anchor event (common when one phase's match is also the next
	// phase's anchor, e.g. idle_window matching ready at first_turn_end).
	// With omitempty here the frontend reads `undefined` and renders
	// "+undefined ms" in the delta column.
	DeltaMs int64    `json:"delta_ms"`
	Reason  string   `json:"reason,omitempty"` // pass/fail explanation
	Notes   []string `json:"notes,omitempty"`  // invariant-check trace
}

// ExpectedReport is the full validation result — meta + the original
// phase definitions + per-phase verdicts. Definitions and Phases are
// the same length and indexed identically, so callers can pair them
// up by position. Including the definitions lets viewer UIs render
// target/anchor/window context next to the result without an extra
// fetch. RecordingStart is events[0].Ts — viewer UIs use it to
// convert matched_ts into an offset for timeline positioning.
type ExpectedReport struct {
	Meta           ExpectedMeta     `json:"meta"`
	Pass           bool             `json:"pass"`
	RecordingStart time.Time        `json:"recording_start"`
	Definitions    []ExpectedPhase  `json:"definitions"`
	Phases         []ExpectedResult `json:"phases"`
	Summary        string           `json:"summary"`

	// skippedEventLines is how many events.jsonl lines loadEvents could not
	// use. Unexported, so reports and goldens do not change.
	skippedEventLines int
}

// recordedEvent is the subset of fields we care about from
// events.jsonl. Mirrors the daemon's lifecycle.Event JSON shape; we
// don't pull in lifecycle to keep this package's deps thin.
type recordedEvent struct {
	Ts              time.Time `json:"ts"`
	Kind            string    `json:"kind"`
	SessionID       string    `json:"session_id"`
	ParentSessionID string    `json:"parent_session_id,omitempty"`
	NewState        string    `json:"new_state,omitempty"`
	PID             int       `json:"pid,omitempty"`
}

// hasParentTraversal reports whether p contains a literal ".." — the same
// check viewer.NewSafeArchiveName uses to reject path traversal on a single
// path segment, generalized here to the already-assembled scenario/
// recording/events paths this package's exported functions receive.
// Defense-in-depth: every real caller builds these paths via filepath.Join
// from an HTTP-validated agent/subtree/id or archive name (see the
// viewer's slugRE and SafeArchiveName) or from shard.AgentCellDir's own
// sanitized components, so a legitimate value here never contains ".." —
// but CodeQL's go/path-injection query doesn't connect that validation
// across the several function hops between the HTTP handler and this
// package, so each sink below gets its own local guard instead (same
// rationale as shard.sanitizePathComponent for single-segment values). A
// rejected value makes the caller fall through to the same "nothing to
// validate" result it already returns for an absent file, never a panic
// or a new error shape.
func hasParentTraversal(p string) bool {
	return strings.Contains(p, "..")
}

// openTaintGuarded is os.Open with the hasParentTraversal check folded in
// as a synthesized os.ErrNotExist — collapsing what would otherwise be two
// separate early-return branches (traversal check, then the os.Open error
// check) in every caller into one.
func openTaintGuarded(path string) (*os.File, error) {
	if hasParentTraversal(path) {
		return nil, fmt.Errorf("open %s: %w", path, os.ErrNotExist)
	}
	return os.Open(path)
}

// NewestRecordingDir returns the newest recording across all profiles. Viewer
// history keeps this legacy behavior; verification uses the profile-aware API.
func NewestRecordingDir(scenarioDir string) (string, bool) {
	if hasParentTraversal(scenarioDir) {
		return "", false
	}
	dirs := matrix.RecordingDirs(scenarioDir)
	if len(dirs) == 0 {
		return "", false
	}
	return dirs[0], true
}

// RecordingComplete reports problems with a single recording directory as a
// list of human-readable findings (nil when the recording is complete). The
// on-disk recordings/<name>/ tree is the single source of truth for a cell, so
// a complete recording must carry the daemon events, a manifest, exactly one
// transcript, and — for a jsonl transcript — the replay byte-identity golden.
// An incomplete recording is a hard validation error, never silently tolerated.
func RecordingComplete(recDir string) []string {
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(recDir, name))
		return err == nil
	}
	var findings []string
	if !exists("events.jsonl") {
		findings = append(findings, "missing events.jsonl")
	}
	if !exists("manifest.json") {
		findings = append(findings, "missing manifest.json")
	}
	hasJSONL := exists("transcript.jsonl")
	hasZstd := exists("transcript.jsonl.zstd")
	hasMD := exists("transcript.md")
	transcriptCount := 0
	for _, present := range []bool{hasJSONL, hasZstd, hasMD} {
		if present {
			transcriptCount++
		}
	}
	switch {
	case transcriptCount > 1:
		findings = append(findings, "ambiguous transcript: multiple transcript formats present")
	case transcriptCount == 0:
		findings = append(findings, "missing transcript (need transcript.jsonl, transcript.jsonl.zstd, or transcript.md)")
	}
	// The replay byte-identity golden is required for jsonl transcripts (the
	// replay test pins them); markdown-transcript adapters (aider) have none.
	if hasJSONL && !exists("transcript.jsonl.replay.json.golden") {
		findings = append(findings, "missing transcript.jsonl.replay.json.golden (required for a jsonl transcript)")
	}
	if hasZstd && !exists("transcript.jsonl.zstd.replay.json.golden") {
		findings = append(findings, "missing transcript.jsonl.zstd.replay.json.golden (required for a jsonl.zstd transcript)")
	}
	findings = append(findings, desktopEvidenceCompleteness(recDir, exists)...)
	return findings
}

func desktopEvidenceCompleteness(recDir string, exists func(string) bool) []string {
	manifest, err := matrix.LoadRecordingManifest(filepath.Join(recDir, "manifest.json"))
	if err != nil || manifest.ExecutionProfile != matrix.ProfileDesktopLocal {
		return nil
	}
	var findings []string
	for _, name := range matrix.DesktopEvidenceFiles() {
		if !exists(name) {
			findings = append(findings, "missing "+name+" (required for desktop-local evidence)")
		}
	}
	return findings
}

// ValidateExpected validates the cell's NEWEST recording against the
// spec-grounded expectations in scenarioDir/expected.jsonl. Returns nil + nil
// when there is nothing to validate: either expected.jsonl is missing (no
// expectations declared yet) OR no recording is present (not yet captured —
// typical for applicable:false cells). It returns an ERROR for a half-recorded
// cell — a transcript present in the newest recording but no events.jsonl — so
// a partial recording can't masquerade as a pass (#496 RC6).
//
// Every recording lives under recordings/<name>/; the spec (expected.jsonl)
// stays at the cell root and is validated against the newest recording.
func ValidateExpected(scenarioDir string) (*ExpectedReport, error) {
	return ValidateExpectedForProfile(scenarioDir, matrix.ProfileCLILocal)
}

// ValidateExpectedForProfile validates the newest recording within profile.
// Profile selection happens before newest-recording selection.
func ValidateExpectedForProfile(scenarioDir string, profile matrix.ExecutionProfile) (*ExpectedReport, error) {
	if hasParentTraversal(scenarioDir) {
		return nil, nil
	}
	expectedPath := filepath.Join(scenarioDir, "expected.jsonl")
	recording, ok, err := matrix.NewestRecording(scenarioDir, profile)
	if err != nil {
		return nil, err
	}
	if !ok {
		// No recording captured — nothing to validate (same shape as no spec).
		return nil, nil
	}
	recDir := recording.Dir
	eventsPath := filepath.Join(recDir, "events.jsonl")
	// HALF-recorded guard (#496 RC6) — scoped to the CELL path here, NOT to
	// ValidateExpectedAgainst. A cell with expected.jsonl + a transcript but no
	// events.jsonl in its newest recording is a partial recording; returning
	// (nil,nil) made replay-fixtures report a vacuous PASS (opencode/task-list).
	if _, err := os.Stat(expectedPath); err == nil {
		if _, err := os.Stat(eventsPath); err != nil {
			for _, t := range []string{"transcript.jsonl", "transcript.jsonl.zstd", "transcript.md"} {
				if _, terr := os.Stat(filepath.Join(recDir, t)); terr == nil {
					return nil, fmt.Errorf(
						"incomplete recording: %s present but events.jsonl missing in %s — "+
							"the cell has a spec and a transcript but no captured events; "+
							"re-record it (run-cell.sh) so validation isn't silently skipped",
						t, filepath.Base(recDir))
				}
			}
		}
	}
	return ValidateExpectedAgainstForProfile(expectedPath, eventsPath, profile)
}

// ValidateExpectedAgainst runs the validator with explicitly named
// expected.jsonl and events.jsonl paths. Lets the viewer evaluate
// an archived recording (in recordings/<name>/events.jsonl) against
// the CURRENT spec (top-level expected.jsonl) — that's the "did the
// daemon drift?" signal: an archive that PASSED at promote-time but
// FAILS the current spec means either the spec moved or the daemon
// went backward (the maintainer disambiguates).
func ValidateExpectedAgainst(expectedPath, eventsPath string) (*ExpectedReport, error) {
	return ValidateExpectedAgainstForProfile(expectedPath, eventsPath, matrix.ProfileCLILocal)
}

// ValidateExpectedAgainstForProfile is ValidateExpectedAgainst scoped to one
// execution profile, so a phase's per-profile overrides resolve against the
// profile that actually produced the recording.
func ValidateExpectedAgainstForProfile(
	expectedPath, eventsPath string, profile matrix.ExecutionProfile,
) (*ExpectedReport, error) {
	if hasParentTraversal(expectedPath) || hasParentTraversal(eventsPath) {
		return nil, nil
	}
	if _, err := os.Stat(expectedPath); err != nil {
		return nil, nil // not configured for this scenario
	}
	if _, err := os.Stat(eventsPath); err != nil {
		// events.jsonl not captured yet — same shape as no expected.jsonl. The
		// half-recorded (transcript-but-no-events) guard lives in ValidateExpected
		// (the cell path); this archive-drift evaluator keeps the silent skip so a
		// missing-events archive isn't reported as a spurious error (#496 RC6).
		return nil, nil
	}
	meta, phases, err := loadExpected(expectedPath)
	if err != nil {
		return nil, fmt.Errorf("load expected.jsonl: %w", err)
	}
	return ValidatePhasesForProfile(meta, phases, eventsPath, profile)
}

// ValidatePhases validates already-parsed spec phases against the recording at
// eventsPath. It is the shared core of two callers that differ only in WHERE
// the spec comes from: ValidateExpectedAgainst loads it from an on-disk
// expected.jsonl; the shard readers parse it out of a scenario shard via
// ParseShardSpec. Returns (nil, nil) when eventsPath is absent — the recording
// hasn't been captured yet (the half-recorded guard lives in ValidateExpected,
// the cell path).
func ValidatePhases(meta ExpectedMeta, phases []ExpectedPhase, eventsPath string) (*ExpectedReport, error) {
	return ValidatePhasesForProfile(meta, phases, eventsPath, matrix.ProfileCLILocal)
}

// ValidatePhasesForProfile is ValidatePhases scoped to one execution profile.
// Phases resolve their per-profile overrides against it before matching; the
// report's Definitions still carry the spec AS AUTHORED, so a reader sees the
// override rather than a pre-resolved copy that hides it.
func ValidatePhasesForProfile(
	meta ExpectedMeta, phases []ExpectedPhase, eventsPath string, profile matrix.ExecutionProfile,
) (*ExpectedReport, error) {
	if hasParentTraversal(eventsPath) {
		return nil, nil
	}
	if _, err := os.Stat(eventsPath); err != nil {
		return nil, nil
	}
	events, skipped, err := loadEvents(eventsPath)
	if err != nil {
		return nil, fmt.Errorf("load events.jsonl: %w", err)
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("events.jsonl has no entries — cannot validate")
	}

	anchorTs := map[string]time.Time{"start": events[0].Ts}
	matchedSid := map[string]string{} // phase → session_id of the event we matched
	replacedBy := placeholderReplacements(events)
	results := make([]ExpectedResult, 0, len(phases))
	allPass := true

	for _, p := range resolvePhasesForProfile(phases, profile) {
		r := matchPhase(p, events, anchorTs, matchedSid, replacedBy)
		results = append(results, r)
		if !r.Pass {
			allPass = false
		}
		if r.Pass {
			anchorTs[p.Phase] = r.MatchedTs
		}
	}

	return &ExpectedReport{
		Meta:           meta,
		Pass:           allPass,
		RecordingStart: events[0].Ts,
		Definitions:    phases,
		Phases:         results,
		Summary:        summarize(results),

		skippedEventLines: skipped,
	}, nil
}

// ParseShardSpec parses a scenario shard's spec blocks — the per-adapter
// details.expected_meta object and details.expected[] phase array — into the
// same ExpectedMeta + []ExpectedPhase shapes loadExpected produces from an
// on-disk expected.jsonl. The per-phase validation rules are identical to
// loadExpected's (phase name required; exactly one of expected_state/kind;
// same_session_as and new_session mutually exclusive) so a shard spec and an
// expected.jsonl spec are accepted or rejected on the same terms. ok is false
// when there are no phase lines — nothing to validate, not an error.
func ParseShardSpec(metaLine json.RawMessage, phaseLines []json.RawMessage) (ExpectedMeta, []ExpectedPhase, bool, error) {
	var meta ExpectedMeta
	if len(metaLine) > 0 {
		if err := json.Unmarshal(metaLine, &meta); err != nil {
			return meta, nil, false, fmt.Errorf("parse expected_meta: %w", err)
		}
	}
	if len(phaseLines) == 0 {
		return meta, nil, false, nil
	}
	phases := make([]ExpectedPhase, 0, len(phaseLines))
	for i, line := range phaseLines {
		var p ExpectedPhase
		if err := json.Unmarshal(line, &p); err != nil {
			return meta, nil, false, fmt.Errorf("expected phase %d: %w", i, err)
		}
		if msg := phaseShapeViolation(p); msg != "" {
			if p.Phase == "" {
				return meta, nil, false, fmt.Errorf("expected phase %d: %s", i, msg)
			}
			return meta, nil, false, fmt.Errorf("expected phase %d (%q): %s", i, p.Phase, msg)
		}
		phases = append(phases, p)
	}
	return meta, phases, true, nil
}

// phaseShapeViolation checks the structural rules shared by every
// expected-phase source (on-disk expected.jsonl lines and shard-embedded
// spec entries): phase name required, exactly one of expected_state/kind,
// and same_session_as/new_session mutually exclusive. Returns "" when p is
// well-formed.
func phaseShapeViolation(p ExpectedPhase) string {
	switch {
	case p.Phase == "":
		return "phase name is required"
	case p.ExpectedState == "" && p.Kind == "":
		return "exactly one of expected_state or kind required"
	case p.ExpectedState != "" && p.Kind != "":
		return "expected_state and kind are mutually exclusive"
	case p.SameSessionAs != "" && p.NewSession:
		return "same_session_as and new_session are mutually exclusive"
	case p.MinDelayMs < 0:
		return "min_delay_ms must not be negative"
	case p.MaxDelayMs > 0 && p.MinDelayMs > p.MaxDelayMs:
		// An inverted window matches nothing, ever. Catching it at parse time
		// makes it an authoring error rather than a phase that silently never
		// binds — the same class of trap min_delay_ms exists to remove.
		return "min_delay_ms must not exceed max_delay_ms (the window would be empty)"
	default:
		return profilesViolation(p)
	}
}

// profilesViolation checks a phase's per-profile overrides. Every fault here
// is an AUTHORING error that would otherwise be invisible: a misspelled
// profile key, an unknown state, or an empty override all parse cleanly, apply
// to nothing, and leave the cell failing for a reason that looks like a
// scenario defect rather than a typo. Returns "" when the overrides are sound.
func profilesViolation(p ExpectedPhase) string {
	names := make([]string, 0, len(p.Profiles))
	for name := range p.Profiles {
		names = append(names, name)
	}
	slices.Sort(names) // deterministic message when several keys are wrong
	for _, name := range names {
		if _, err := matrix.ParseExecutionProfile(name); err != nil {
			return fmt.Sprintf("profiles key %q is not a known execution profile: %v", name, err)
		}
		if msg := overrideViolation(p, name, p.Profiles[name]); msg != "" {
			return msg
		}
	}
	return ""
}

// overrideViolation checks one profile's override against the phase it refines.
func overrideViolation(p ExpectedPhase, name string, override PhaseProfileOverride) string {
	if len(override.ExpectedStates) == 0 {
		return fmt.Sprintf("profiles[%q] declares no expected_states — an override that overrides nothing", name)
	}
	if p.ExpectedState == "" {
		return fmt.Sprintf(
			"profiles[%q] sets expected_states on a phase that matches by kind %q — a kind phase has no state to override",
			name, p.Kind)
	}
	for _, state := range override.ExpectedStates {
		if !slices.Contains(expectedStateVocabulary, state) {
			return fmt.Sprintf(
				"profiles[%q] expected_states contains %q, which is not a session state (%s)",
				name, state, strings.Join(expectedStateVocabulary, ", "))
		}
	}
	return ""
}

// resolvePhasesForProfile returns phases with each one's accepted state set
// resolved against profile. A phase with no override for this profile keeps
// exactly the single state it declares, so an override is inert everywhere it
// is not named.
func resolvePhasesForProfile(phases []ExpectedPhase, profile matrix.ExecutionProfile) []ExpectedPhase {
	resolved := make([]ExpectedPhase, len(phases))
	copy(resolved, phases)
	for i := range resolved {
		resolved[i].acceptStates = resolvedStatesFor(resolved[i], profile)
	}
	return resolved
}

// resolvedStatesFor picks the states that satisfy p under profile: the
// profile's override when it names one, else the phase's own expected_state.
// A kind-matching phase resolves to no states at all.
func resolvedStatesFor(p ExpectedPhase, profile matrix.ExecutionProfile) []string {
	if override, ok := p.Profiles[string(profile)]; ok && len(override.ExpectedStates) > 0 {
		return override.ExpectedStates
	}
	if p.ExpectedState == "" {
		return nil
	}
	return []string{p.ExpectedState}
}

func loadExpected(path string) (ExpectedMeta, []ExpectedPhase, error) {
	var meta ExpectedMeta
	var phases []ExpectedPhase
	f, err := openTaintGuarded(path)
	if err != nil {
		return meta, nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if lineNum == 1 {
			if err := json.Unmarshal([]byte(line), &meta); err != nil {
				return meta, nil, fmt.Errorf("line %d: meta: %w", lineNum, err)
			}
			continue
		}
		p, err := parseExpectedPhaseLine(line, lineNum)
		if err != nil {
			return meta, nil, err
		}
		phases = append(phases, p)
	}
	return meta, phases, scanner.Err()
}

// parseExpectedPhaseLine unmarshals and structurally validates one non-meta
// line of expected.jsonl, using the same shared rules phaseShapeViolation
// enforces for shard-embedded specs.
func parseExpectedPhaseLine(line string, lineNum int) (ExpectedPhase, error) {
	var p ExpectedPhase
	if err := json.Unmarshal([]byte(line), &p); err != nil {
		return p, fmt.Errorf("line %d: phase: %w", lineNum, err)
	}
	if msg := phaseShapeViolation(p); msg != "" {
		if p.Phase == "" {
			return p, fmt.Errorf("line %d: %s", lineNum, msg)
		}
		return p, fmt.Errorf("line %d (%q): %s", lineNum, p.Phase, msg)
	}
	return p, nil
}

// loadEvents reads events.jsonl, skipping blank lines and lines it cannot use
// (undecodable, or no ts). skipped counts the latter: `of record verify`
// ignores it, and the staged state axis refuses a run where it is nonzero.
func loadEvents(path string) (out []recordedEvent, skipped int, err error) {
	f, err := openTaintGuarded(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e recordedEvent
		if err := json.Unmarshal(line, &e); err != nil || e.Ts.IsZero() {
			skipped++
			continue
		}
		out = append(out, e)
	}
	return out, skipped, scanner.Err()
}

// matchPhase runs one phase's validation against the event stream.
// Returns an ExpectedResult; doesn't mutate the inputs.
func matchPhase(p ExpectedPhase, events []recordedEvent, anchorTs map[string]time.Time, matchedSid map[string]string, replacedBy map[string]replacement) ExpectedResult {
	r := ExpectedResult{Phase: p.Phase}

	anchorName, anchor, ok := resolvePhaseAnchor(p, anchorTs)
	if !ok {
		r.Reason = fmt.Sprintf("unknown anchor %q (must be declared in an earlier phase or 'start')", anchorName)
		return r
	}

	sc, errMsg := resolveSessionConstraint(p, matchedSid, replacedBy)
	if errMsg != "" {
		r.Reason = errMsg
		return r
	}

	matched := findMatchingEvent(p, events, anchor, sc)
	if matched == nil {
		r.Reason = noMatchReason(p, anchorName, sc)
		return r
	}
	r.MatchedTs = matched.Ts
	r.DeltaMs = matched.Ts.Sub(anchor).Milliseconds()
	matchedSid[p.Phase] = matched.SessionID

	if reason, fail := checkMaxDelay(p, r.DeltaMs); fail {
		r.Reason = reason
		return r
	}
	if reason, fail := checkDurationAtLeast(p, events, matched); fail {
		r.Reason = reason
		return r
	}
	if reason, fail := checkPhaseInvariants(p, events, matched, &r); fail {
		r.Reason = reason
		return r
	}

	r.Pass = true
	r.Reason = passReason(p, r.DeltaMs, anchorName)
	return r
}

// resolvePhaseAnchor resolves the phase's RelativeTo (defaulting to
// "start") against the anchor timestamps recorded by earlier phases. ok is
// false when the named anchor hasn't been recorded yet.
func resolvePhaseAnchor(p ExpectedPhase, anchorTs map[string]time.Time) (name string, ts time.Time, ok bool) {
	name = p.RelativeTo
	if name == "" {
		name = "start"
	}
	ts, ok = anchorTs[name]
	return name, ts, ok
}

// sessionConstraint is the session-id filter for matching an event to a
// phase, computed once per phase by resolveSessionConstraint and passed as a
// unit into findMatchingEvent (go:S107 excess args) instead of its two
// fields individually. RequireSID pins the match to a specific session_id
// (from SameSessionAs), and Replacement is the session that took that one's
// place, if one did; SeenSIDs holds every session_id matched so far (from
// NewSession) — at most one of the two is populated per phase, since
// SameSessionAs and NewSession are mutually exclusive.
type sessionConstraint struct {
	RequireSID       string
	Replacement      replacement
	RequireParentSID string
	SeenSIDs         map[string]struct{}
}

// replacement is the session that took a placeholder's place, and when.
type replacement struct {
	SID string
	At  time.Time
}

// placeholderReplacements maps each placeholder session to the session that took
// its place. Irrlicht shows a process as "proc-<pid>" until the agent's own
// session appears, and then removes that row (presession_removed), so to a user
// the two are one session (#2233).
//
// The removal event does not name the replacement. It is the one session that
// was there when the placeholder went and that Irrlicht bound to the same PID;
// with no such session, or more than one, there is no entry.
func placeholderReplacements(events []recordedEvent) map[string]replacement {
	born := map[string]int{}
	byPID := map[string][]string{}
	for i, ev := range events {
		if _, seen := born[ev.SessionID]; !seen {
			born[ev.SessionID] = i
		}
		placeholder := fmt.Sprintf("proc-%d", ev.PID)
		if ev.Kind == string(lifecycle.KindPIDDiscovered) && ev.SessionID != placeholder &&
			!slices.Contains(byPID[placeholder], ev.SessionID) {
			byPID[placeholder] = append(byPID[placeholder], ev.SessionID)
		}
	}
	replacedBy := map[string]replacement{}
	for i, ev := range events {
		if ev.Kind != string(lifecycle.KindPreSessionRemoved) {
			continue
		}
		there := slices.DeleteFunc(slices.Clone(byPID[ev.SessionID]), func(sid string) bool { return born[sid] > i })
		if len(there) == 1 {
			replacedBy[ev.SessionID] = replacement{SID: there[0], At: ev.Ts}
		}
	}
	return replacedBy
}

// resolveSessionConstraint computes the session-id filter for matching, up
// front, so candidate filtering is cheap inside the search loop.
// SameSessionAs pins the matched session_id to a specific earlier phase's
// match; NewSession requires a session_id no earlier phase has matched yet.
// errMsg is non-empty only when SameSessionAs references an unknown phase.
func resolveSessionConstraint(p ExpectedPhase, matchedSid map[string]string, replacedBy map[string]replacement) (sc sessionConstraint, errMsg string) {
	if p.SameSessionAs != "" {
		sid, ok := matchedSid[p.SameSessionAs]
		if !ok {
			return sessionConstraint{}, fmt.Sprintf("same_session_as references unknown phase %q", p.SameSessionAs)
		}
		sc.RequireSID, sc.Replacement = sid, replacedBy[sid]
	}
	if p.ParentSessionSameAs != "" {
		sid, ok := matchedSid[p.ParentSessionSameAs]
		if !ok {
			return sessionConstraint{}, fmt.Sprintf("parent_session_same_as references unknown phase %q", p.ParentSessionSameAs)
		}
		sc.RequireParentSID = sid
	}
	if p.NewSession {
		sc.SeenSIDs = make(map[string]struct{}, len(matchedSid))
		for _, sid := range matchedSid {
			sc.SeenSIDs[sid] = struct{}{}
		}
	}
	return sc, ""
}

// eventMatchesPhaseKind reports whether ev satisfies the phase's match
// predicate: exactly one of ExpectedState (a state_transition landing in
// that state) or Kind (an event of that kind) is set on a well-formed
// phase.
func eventMatchesPhaseKind(p ExpectedPhase, ev *recordedEvent) bool {
	if states := phaseStates(p); len(states) > 0 {
		return ev.Kind == "state_transition" && slices.Contains(states, ev.NewState)
	}
	return p.Kind != "" && ev.Kind == p.Kind
}

// phaseStates returns the states that satisfy p. It prefers the set resolved
// for the profile under validation and falls back to the phase's own
// expected_state, so a phase reaching the matcher WITHOUT having been resolved
// (a directly-constructed phase in a test, a shard-parsed spec) still grades
// exactly as it did before per-profile overrides existed.
func phaseStates(p ExpectedPhase) []string {
	if len(p.acceptStates) > 0 {
		return p.acceptStates
	}
	if p.ExpectedState == "" {
		return nil
	}
	return []string{p.ExpectedState}
}

// findMatchingEvent scans events in order for the first one at or after
// anchor that satisfies the phase's kind predicate and session-id
// constraints. Events strictly before anchor are skipped — earlier matches
// belong to an earlier phase. min_delay_ms moves that floor forward, skipping
// candidates that are too close to the anchor (see ExpectedPhase.MinDelayMs);
// it is applied here rather than as a post-match check precisely so the scan
// CONTINUES past a too-early candidate instead of failing on it.
// Returns nil when no candidate qualifies.
func findMatchingEvent(p ExpectedPhase, events []recordedEvent, anchor time.Time, sc sessionConstraint) *recordedEvent {
	floor := anchor
	if p.MinDelayMs > 0 {
		floor = anchor.Add(time.Duration(p.MinDelayMs) * time.Millisecond)
	}
	for i := range events {
		ev := &events[i]
		if ev.Ts.Before(floor) {
			continue
		}
		if eventSatisfiesPhase(p, ev, sc) {
			return ev
		}
	}
	return nil
}

// isRequiredSession reports whether ev is on the session SameSessionAs asks for.
// Once a placeholder is replaced, only the replacement counts: the daemon still
// records the process exit on the retired row, and can show that row again.
func (sc sessionConstraint) isRequiredSession(ev *recordedEvent) bool {
	if sc.Replacement.SID == "" {
		return ev.SessionID == sc.RequireSID
	}
	return ev.SessionID == sc.Replacement.SID ||
		ev.SessionID == sc.RequireSID && !ev.Ts.After(sc.Replacement.At)
}

// eventSatisfiesPhase reports whether ev clears the phase's kind predicate and
// every session-id constraint it carries: a required session id, "must be a
// session id not seen before", and a required id prefix.
func eventSatisfiesPhase(p ExpectedPhase, ev *recordedEvent, sc sessionConstraint) bool {
	if !eventMatchesPhaseKind(p, ev) {
		return false
	}
	if sc.RequireSID != "" && !sc.isRequiredSession(ev) {
		return false
	}
	if sc.RequireParentSID != "" && ev.ParentSessionID != sc.RequireParentSID {
		return false
	}
	if p.NewSession {
		if _, seen := sc.SeenSIDs[ev.SessionID]; seen {
			return false
		}
	}
	return p.SessionIDPrefix == "" || strings.HasPrefix(ev.SessionID, p.SessionIDPrefix)
}

// noMatchReason builds the "no matching event" failure explanation,
// tailored to whichever session-id constraint (if any) narrowed the
// search.
func noMatchReason(p ExpectedPhase, anchorName string, sc sessionConstraint) string {
	// Name every state the phase would have accepted. With a per-profile
	// override the phase can accept more than one, and reporting only the
	// first would send a reader looking for a constraint the spec never had.
	want := strings.Join(phaseStates(p), "\" or \"")
	if want == "" {
		want = p.Kind
	}
	// A min_delay_ms floor is a likely reason a phase that "obviously" has a
	// match found none, so it is always mentioned — but APPENDED rather than
	// returned early, because a phase can carry both a floor and a session
	// constraint and the session detail is usually the more useful half.
	// Returning on the floor alone would report "candidates were skipped" for a
	// phase that actually failed because its pinned session never emitted the
	// event at all.
	var floor string
	if p.MinDelayMs > 0 {
		floor = fmt.Sprintf(" (candidates closer than min_delay_ms=%d to the anchor were skipped)", p.MinDelayMs)
	}
	switch {
	case sc.RequireSID != "":
		var orReplacement string
		if sc.Replacement.SID != "" {
			orReplacement = fmt.Sprintf(" or its replacement %q", sc.Replacement.SID)
		}
		return fmt.Sprintf("no event matching %q found for session %q%s at or after anchor %q%s", want, sc.RequireSID, orReplacement, anchorName, floor)
	case p.NewSession:
		return fmt.Sprintf("no event matching %q on a NEW session found at or after anchor %q (all candidates were already-seen session ids)%s", want, anchorName, floor)
	default:
		return fmt.Sprintf("no event matching %q found at or after anchor %q%s", want, anchorName, floor)
	}
}

// checkMaxDelay enforces max_delay_ms when set. fail is true when the
// matched event arrived too late; reason then explains why.
func checkMaxDelay(p ExpectedPhase, deltaMs int64) (reason string, fail bool) {
	if p.MaxDelayMs > 0 && deltaMs > p.MaxDelayMs {
		return fmt.Sprintf("event arrived %d ms after anchor, exceeds max_delay_ms=%d", deltaMs, p.MaxDelayMs), true
	}
	return "", false
}

// checkDurationAtLeast enforces duration_at_least_ms: the matched state
// must persist that long. Scans forward for the next state_transition that
// leaves ExpectedState; fail is true if it arrives too soon.
func checkDurationAtLeast(p ExpectedPhase, events []recordedEvent, matched *recordedEvent) (reason string, fail bool) {
	if p.DurationAtLeastMs <= 0 || p.ExpectedState == "" {
		return "", false
	}
	endWindow := matched.Ts.Add(time.Duration(p.DurationAtLeastMs) * time.Millisecond)
	for i := range events {
		ev := &events[i]
		if !ev.Ts.After(matched.Ts) {
			continue
		}
		if ev.Ts.After(endWindow) {
			break
		}
		if ev.Kind == "state_transition" && ev.NewState != p.ExpectedState && ev.SessionID == matched.SessionID {
			early := ev.Ts.Sub(matched.Ts).Milliseconds()
			return fmt.Sprintf("state changed to %q after only %d ms (expected to hold %q for %d ms)", ev.NewState, early, p.ExpectedState, p.DurationAtLeastMs), true
		}
	}
	return "", false
}

// checkPhaseInvariants runs the phase's Invariants DSL checks over its time
// window: matched.Ts .. matched.Ts+DurationAtLeastMs if set, else forever.
// For this iteration the simple interpretation applies: window =
// matched.Ts ... matched.Ts + DurationAtLeastMs (or unbounded with no
// duration). Appends a pass note to r for each satisfied invariant; fail is
// true on the first violation, with reason set to the violation detail.
func checkPhaseInvariants(p ExpectedPhase, events []recordedEvent, matched *recordedEvent, r *ExpectedResult) (reason string, fail bool) {
	var windowEnd time.Time
	if p.DurationAtLeastMs > 0 {
		windowEnd = matched.Ts.Add(time.Duration(p.DurationAtLeastMs) * time.Millisecond)
	}
	for _, inv := range p.Invariants {
		ok, why, known := checkInvariant(inv, events, matched, windowEnd)
		if !known {
			// An invariant the DSL cannot parse is not evidence, so it must
			// not read as a pass. It does not fail the phase either — see
			// TestNoCellCarriesAnUnevaluableInvariant, which ratchets the
			// repo-wide count instead, and the DSL doc block for why
			// activating these strings today would be worse than skipping
			// them.
			r.Notes = append(r.Notes, fmt.Sprintf("invariant SKIPPED (not checked): %s — %s", inv, why))
			continue
		}
		if !ok {
			return fmt.Sprintf("invariant violated: %s — %s", inv, why), true
		}
		r.Notes = append(r.Notes, fmt.Sprintf("invariant ok: %s", inv))
	}
	return "", false
}

// passReason formats the success reason for a matched phase.
func passReason(p ExpectedPhase, deltaMs int64, anchorName string) string {
	// Report the floor too. When min_delay_ms is set it is load-bearing — the
	// phase deliberately skipped earlier candidates — so a reason that named
	// only the ceiling would hide the half of the window that did the work.
	switch {
	case p.MinDelayMs > 0 && p.MaxDelayMs > 0:
		return fmt.Sprintf("matched at +%d ms (inside the %d–%d ms window)", deltaMs, p.MinDelayMs, p.MaxDelayMs)
	case p.MinDelayMs > 0:
		return fmt.Sprintf("matched at +%d ms (at least %d ms after anchor %q)", deltaMs, p.MinDelayMs, anchorName)
	case p.MaxDelayMs > 0:
		return fmt.Sprintf("matched at +%d ms (under %d ms max)", deltaMs, p.MaxDelayMs)
	default:
		return fmt.Sprintf("matched at +%d ms after anchor %q", deltaMs, anchorName)
	}
}

// Invariant DSL — two forms:
//
//	"no <kind> for <session-noun>"      — "no transcript_removed for primary session"
//	"no state_transition to <state>"    — "no state_transition to working"
//
// An invariant this DSL cannot parse is recorded as SKIPPED and is NOT counted
// as satisfied. It previously was: checkInvariant returned ok=true for an
// unparseable string and checkPhaseInvariants discarded the reason on the
// success path, so a skip and a pass wrote the identical "invariant ok: …"
// note. The comment here claimed a "skipped" note was recorded; none ever was.
// Measured when that was found, by running these regexes over every committed
// cell: 68 of 632 invariants (10%), across 10 of the 13 adapters, were never
// checked and all of them reported as passing.
//
// # Why a skip does not (yet) fail the phase
//
// The obvious next step — parse more of them — was tried and reverted, because
// it makes the report worse rather than better. Two DSL limitations sit under
// these strings:
//
//   - The trailing session-noun is DECORATIVE. Both forms scope to
//     matched.SessionID, i.e. whichever session the PHASE matched, not the
//     session the noun names. Measured on claudecode's own
//     3-1_foreground-subagent recording
//     (2026-09-06-23-53-54_irrlichd-0.6.2+388aba0.dirty): its
//     intermediate_working phase matches the CHILD's transition, so
//     "no state_transition to ready for parent" would check the CHILD.
//   - The window is UNBOUNDED when a phase sets no duration_at_least_ms. It
//     runs to the end of the recording, so "no state_transition to ready"
//     catches the session's own legitimate turn-end ready. All nine cells that
//     lit up when the grammar was widened set no duration.
//
// Together those make a widened grammar assert something the check does not
// measure. The same claudecode recording shows the daemon behaving correctly —
// parent working 23:53:54.752, child linked 23:54:01.287, child ready
// 23:54:13.469, parent ready 23:54:14.856, a full 1.4s AFTER the child
// finished — so the nine failures were the assertions being wrong, not the
// daemon. Activating them would have converted a silent no-op into a
// misleading red.
//
// Closing this properly needs real session-set scoping and a phase-bounded
// window, which is a DSL change, not a regex change. Until then the count is
// ratcheted by TestNoCellCarriesAnUnevaluableInvariant so it cannot grow
// quietly, and invariant_test.go pins that a skip never reads as a pass.
var (
	invariantNoKindRE  = regexp.MustCompile(`^no\s+([a-z_]+)\s+for\s+(.+)$`)
	invariantNoStateRE = regexp.MustCompile(`^no\s+state_transition\s+to\s+([a-z]+)$`)
)

func checkInvariant(inv string, events []recordedEvent, matched *recordedEvent, windowEnd time.Time) (ok bool, why string, known bool) {
	inv = strings.TrimSpace(inv)
	if m := invariantNoStateRE.FindStringSubmatch(inv); m != nil {
		forbiddenState := m[1]
		offsetMs, found := scanWindowForViolation(events, matched, windowEnd, func(ev *recordedEvent) bool {
			return ev.Kind == "state_transition" && ev.NewState == forbiddenState && ev.SessionID == matched.SessionID
		})
		if found {
			return false, fmt.Sprintf("found state_transition to %q at +%d ms", forbiddenState, offsetMs), true
		}
		return true, "", true
	}
	if m := invariantNoKindRE.FindStringSubmatch(inv); m != nil {
		forbiddenKind := m[1]
		// A kind the daemon never records makes this invariant trivially
		// satisfied: nothing can match it, so it can never fail, so it reads
		// as an assertion while asserting nothing. That is the same silent
		// coverage an unparseable string produces, so it gets the same
		// treatment. lifecycle.CanonicalKinds() is the vocabulary; deriving
		// from it means this check cannot drift from what the daemon emits.
		if !lifecycle.IsCanonicalKind(forbiddenKind) {
			return false, fmt.Sprintf("%q is not a recordable lifecycle event kind, so this invariant can never fail", forbiddenKind), false
		}
		// session-noun in m[2] is informational for now.
		offsetMs, found := scanWindowForViolation(events, matched, windowEnd, func(ev *recordedEvent) bool {
			return ev.Kind == forbiddenKind && ev.SessionID == matched.SessionID
		})
		if found {
			return false, fmt.Sprintf("found %s at +%d ms", forbiddenKind, offsetMs), true
		}
		return true, "", true
	}
	// Unknown DSL form. Not evidence, so not a pass.
	return false, `unknown invariant DSL form; accepted forms are "no <kind> for <noun>" and "no state_transition to <state> [for <noun>]"`, false
}

// scanWindowForViolation walks events after matched.Ts up to windowEnd (or
// forever if windowEnd is zero), returning the offset (ms, from
// matched.Ts) of the first event for which violates reports true. found is
// false when no violation occurs in the window.
func scanWindowForViolation(events []recordedEvent, matched *recordedEvent, windowEnd time.Time, violates func(ev *recordedEvent) bool) (offsetMs int64, found bool) {
	for i := range events {
		ev := &events[i]
		if !ev.Ts.After(matched.Ts) {
			continue
		}
		if !windowEnd.IsZero() && ev.Ts.After(windowEnd) {
			break
		}
		if violates(ev) {
			return ev.Ts.Sub(matched.Ts).Milliseconds(), true
		}
	}
	return 0, false
}

func summarize(results []ExpectedResult) string {
	pass := 0
	for _, r := range results {
		if r.Pass {
			pass++
		}
	}
	return fmt.Sprintf("%d/%d phases passed", pass, len(results))
}
