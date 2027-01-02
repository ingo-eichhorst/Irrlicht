package agent

import (
	"time"

	"irrlicht/core/pkg/tailer"
)

// FileParser is the sub-sum carried by FilesUnderRoot. It describes how
// to interpret transcript content: JSONL lines or raw text lines.
//
// FilesUnderCWD pairs with RawLineParser directly (no sub-sum) because
// every cwd-resident transcript format we currently support is non-JSONL.
type FileParser interface {
	isFileParser()
}

// JSONLineParser is the default file-parser variant — append-only JSONL.
// NewParser returns a fresh stateful LineParser per file; the runtime
// invokes ParseLine for each transcript line and accumulates state inside
// the LineParser instance.
type JSONLineParser struct {
	NewParser func() LineParser
}

func (JSONLineParser) isFileParser() {
	// sealing marker — deliberately empty
}

// RawLineParser is used by adapters whose source format is not JSONL
// (aider's .aider.chat.history.md is markdown). NewParser returns a
// fresh stateful RawParser instance per transcript file — same factory
// pattern as JSONLineParser. ParseLineRaw is called for each raw line;
// IdleFlush synthesizes a turn_done event after the transcript has been
// quiet for `idleFor` because raw formats typically don't write an
// explicit end-of-turn marker.
//
// FilesUnderCWD always pairs with this type, and each running agent
// process gets its own RawParser instance (idle tracking and similar
// state must not collide across concurrent processes).
//
// FilesUnderRoot could in principle carry one, though no currently-
// supported adapter does so.
type RawLineParser struct {
	NewParser func() RawParser
}

func (RawLineParser) isFileParser() {
	// sealing marker — deliberately empty
}

// LineParser parses a single JSONL line into a normalized ParsedEvent.
// Adapter packages provide stateful implementations (Claude Code tracks
// pending turns; Codex tracks a cumulative usage cursor). Returns nil for
// lines that should be silently ignored.
type LineParser interface {
	ParseLine(raw map[string]any) *tailer.ParsedEvent
}

// RawParser extends LineParser with the raw-text methods used by
// FilesUnderCWD adapters. ParseLine on a RawParser is expected to be a
// no-op returning nil — the runtime calls ParseLineRaw instead. IdleFlush
// synthesizes a turn_done event when the transcript has been quiet for
// `idleFor`; raw formats typically have no end-of-turn marker.
type RawParser interface {
	LineParser
	ParseLineRaw(line string) *tailer.ParsedEvent
	IdleFlush(idleFor time.Duration) *tailer.ParsedEvent
}

// PendingContributor is an optional refinement on LineParser. Stateful
// parsers (currently Claude Code) implement this to expose the in-progress
// turn's cost contribution. The metrics collector queries via type
// assertion: `if p, ok := lineParser.(PendingContributor); ok { … }`.
//
// Mirrors tailer.pendingContributor (unexported) — the public name lives
// here so consumers can take a dependency on the contract without
// importing the implementation package.
type PendingContributor interface {
	PendingContribution() *tailer.PerTurnContribution
}

// SubagentCounter is an optional refinement on LineParser. Adapters that
// model subagents inline in the parent transcript (Claude Code) implement
// this to report open child agents. Adapters that model subagents as
// separate transcript files (codex, pi) do not implement it; the daemon's
// subagent-summary walks file-based children instead.
//
// Replaces the legacy free-function `agents.SubagentCounter` typedef.
type SubagentCounter interface {
	OpenSubagents(m *tailer.SessionMetrics) int
}

// BillingEvidencer is an optional refinement on LineParser. An adapter that can
// see who is charged for the session's current model implements it (GitHub
// Copilot, issue #2011; Claude Code, issue #2369). The answer is one of the
// session.BillingArrangement* constants, or "" when nothing shows it. It lands
// on SessionMetrics.BillingArrangement and on no other signal: state and tokens
// never read it, and the API token cost does not either.
type BillingEvidencer interface {
	BillingArrangement() string
}

// ProviderEvidencer is an optional refinement on LineParser. An adapter whose
// transcript names the provider of the session's current model implements it
// (Pi, issue #2396). The answer is a session.Provider* constant,
// session.ProviderOther, or "" when nothing names one. It lands on
// SessionMetrics.TranscriptProvider and on no other signal.
type ProviderEvidencer interface {
	TranscriptProvider() string
}

// QuotaAbsenceObserver is an optional refinement on LineParser for an agent
// that reports its quota outside the transcript (Claude Code's statusline).
// ObserveNoQuota is called for a report that came without one.
type QuotaAbsenceObserver interface {
	ObserveNoQuota()
}
