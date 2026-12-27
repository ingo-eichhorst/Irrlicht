package agent

// Source is a sealed sum describing where session data lives and how
// the runtime discovers it. Each adapter picks exactly one variant; the
// daemon constructs the appropriate watcher from the variant.
//
// Deliberately not renamed for godre:S8196 ("-er" suffix convention for
// single-method interfaces): isSource is a sealing marker method, not a
// behavior contract, and Source is the exported domain noun referenced
// throughout adapters/ and application/ — renaming it would be an
// architectural change to the domain vocabulary, not a mechanical lint fix.
type Source interface {
	isSource()
}

// FilesUnderRoot — transcripts live one-file-per-session under a fixed
// directory under $HOME. The runtime fswatches Dir and emits
// new/activity/removed events.
//
// Four fields now answer "where is the root" — Dir, DirByOS, DirFunc, and
// ExtraDirs — resolved together by AllRootsFor, with a documented precedence
// between the first three. That is the ceiling: if a fifth is ever wanted,
// collapse the lot into one resolver (`Roots func(goos string) []string`, with
// constructors for the static cases) rather than extending the ladder.
type FilesUnderRoot struct {
	// Dir is the root, either absolute or relative to $HOME (e.g.
	// ".claude/projects"). Resolving that choice is a runtime concern, so it
	// lives outside the domain: adapters/inbound/agents/agentpaths.AbsRoot is
	// the single implementation, shared by the fswatcher that watches the tree
	// and the hook receiver that confines caller-supplied paths to it.
	Dir    string
	Parser FileParser

	// DirFunc optionally replaces Dir with a resolver, for an adapter whose
	// root cannot be derived from constants and env vars alone and so must be
	// resolved by reading something. Nil (the common case) means "use Dir".
	//
	// It is the seam for a root whose resolution must be CONSENT-GATED: the
	// daemon calls it when it builds the adapter's watchers, which happens
	// only once that adapter's observe permission is granted, whereas Dir is
	// evaluated when the adapter declares itself — before any permission state
	// exists. An adapter that reads a file to find its root belongs here.
	//
	// Two consequences: the resolver runs on every grant, so a re-grant
	// re-resolves rather than reusing a declaration-time snapshot; and it must
	// stay cheap and side-effect-free, since tests and tooling call RootDirFor
	// too. See the vibe adapter's sessionsDir for the worked example.
	DirFunc func() string

	// DirByOS optionally overrides Dir on specific platforms, keyed by
	// runtime.GOOS ("windows", "linux", ...). A value follows the same rule
	// as Dir — absolute is used as-is, otherwise it resolves under $HOME.
	// This is the Windows seam: an adapter whose data lives under %APPDATA%
	// on Windows points DirByOS["windows"] there while darwin and linux keep
	// the $HOME-relative Dir. Empty (the common case) means "use Dir
	// everywhere." Resolved by the daemon in RootDirFor.
	DirByOS map[string]string

	// ExtraDirs lists ADDITIONAL root directories to watch beyond Dir, each
	// resolved the same way as Dir (absolute used as-is, otherwise under
	// $HOME). The daemon builds one fswatcher per root. Used by adapters whose
	// sessions are split across sibling stores that must not be unified under a
	// shared parent: Antigravity writes the CLI's transcripts under
	// ~/.gemini/antigravity-cli/brain and the IDE's under ~/.gemini/antigravity/
	// brain, and rooting at the common ~/.gemini parent would collide with the
	// Gemini CLI adapter's ~/.gemini/tmp. Empty (the common case) means "watch
	// only Dir". Collected by AllRootsFor.
	ExtraDirs []string

	// SessionIDFromPath optionally overrides how the watcher derives a
	// session's ID from a transcript file path. The default (nil) uses the
	// filename stem (`<uuid>.jsonl` → `<uuid>`). Adapters whose transcript
	// filename is a constant supply this to source the ID from a path
	// component and to skip sibling files: Antigravity writes
	// brain/<conv-id>/.system_generated/logs/transcript.jsonl, so the ID is the
	// <conv-id> directory and transcript_full.jsonl must be ignored. The
	// function receives the absolute file path and returns "" for any file the
	// adapter does not own (skipping it entirely).
	SessionIDFromPath func(path string) string

	// ParentSessionIDFromPath optionally derives a session's parent from its
	// transcript before the watcher emits the event. It is used by flat
	// transcript stores whose child relationship lives in a metadata header
	// rather than their directory layout. Returning "" leaves the session
	// top-level.
	ParentSessionIDFromPath func(path string) string

	// CurrentTranscript optionally declares that a session's transcript
	// continues in newer sibling files — rolling segments — rather than living
	// in one file for the session's whole life (#2187). Nil (the common case)
	// keeps the one-file-per-session rule: a Remove of the transcript ends the
	// session.
	//
	// See CurrentTranscriptFunc for the contract.
	CurrentTranscript CurrentTranscriptFunc
}

// CurrentTranscriptFunc resolves a session's current transcript segment for
// an adapter that rolls its transcript into newer sibling files (#2187).
// Given any segment path of a session — including one that has just been
// removed — it returns that session's newest segment that exists on disk, or
// "" when none is left. It reads the disk rather than trusting the order of
// watcher events, so it answers the same whether the agent creates the new
// segment before or after it unlinks the old one.
//
// A session's segments lie in one folder, and their names sort in the order
// the agent opened them: when a session rolled more than once before the
// detector followed it, the detector reads the segments in between in that
// order.
//
// The session detector asks it in two places. On a Remove, a non-empty answer
// means the session continues there: the detector re-points the session and
// keeps its state, PID and the metrics it holds instead of ending it. On a
// create or activity event from a different file of a known session, the
// detector follows that file only when this resolver names it, so a late event
// from an older segment never moves the session back. Declaring it also opts
// the adapter into the detector's segment handling: a late event from an older
// segment is processed against the current one, and a zero-byte segment gets
// no metrics pass.
//
// Metrics are kept through the rotation, not merged across segments. Each
// segment gets a tailer of its own, and once the new segment yields values
// they replace the session's (session.MergeMetrics keeps an old value only
// where the new one is zero; measured by the services test
// TestSessionDetector_SegmentRotation_CumulativeTokensFollowTheCurrentSegment).
// So a declaring adapter's parser must report SESSION totals from each
// segment on its own — for a cumulative usage counter, a fresh parser starts
// its high-water mark at zero, so its first delta is the whole session's use.
// A parser that seeds that mark from the segment's start reports only the
// segment's own use, and the session then shows only that. What a fresh
// tailer cannot recover from one segment's lines is reset per segment: the
// elapsed time (measured from the earliest timestamp in the segment), open
// tool calls and background processes.
//
// It must stay cheap and side-effect-free: it runs on the watcher event loop.
type CurrentTranscriptFunc func(path string) string

func (FilesUnderRoot) isSource() {
	// sealing marker — deliberately empty
}

// RootDirFor returns the directory the runtime should watch for this source
// on the given OS (pass runtime.GOOS): the DirByOS override when one is set
// for that OS, otherwise DirFunc's result when one is supplied, otherwise Dir.
// Keeping the lookup here means the daemon wiring and any tests resolve the
// path the same way.
//
// DirByOS outranks DirFunc so a per-OS override stays authoritative: DirFunc
// is "Dir, computed lazily", and DirByOS overrides Dir.
func (s FilesUnderRoot) RootDirFor(goos string) string {
	if d, ok := s.DirByOS[goos]; ok && d != "" {
		return d
	}
	if s.DirFunc != nil {
		return s.DirFunc()
	}
	return s.Dir
}

// AllRootsFor returns every directory the runtime should watch for this source
// on the given OS: RootDirFor(goos) followed by ExtraDirs in order. The daemon
// builds one fswatcher per returned root.
func (s FilesUnderRoot) AllRootsFor(goos string) []string {
	roots := make([]string, 0, 1+len(s.ExtraDirs))
	roots = append(roots, s.RootDirFor(goos))
	return append(roots, s.ExtraDirs...)
}

// FilesUnderCWD — each running process writes a known filename inside
// its own working directory. The runtime polls each matching process's
// CWD for the file.
type FilesUnderCWD struct {
	Filename string // basename only, e.g. ".aider.chat.history.md"
	Parser   RawLineParser
}

func (FilesUnderCWD) isSource() {
	// sealing marker — deliberately empty
}

// ProcessOwnedStore — session state lives in a structured store (SQLite,
// typically) whose path is derivable from the process PID or a stable
// app-data directory.
type ProcessOwnedStore struct {
	// PathForPID resolves the store path for a given session PID.
	// Adapters with a constant app-data dir ignore the pid argument;
	// adapters whose store is per-instance use it.
	PathForPID func(pid int) string
	Reader     MetricsReader
}

func (ProcessOwnedStore) isSource() {
	// sealing marker — deliberately empty
}
