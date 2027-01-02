package agent

import "irrlicht/core/domain/session"

// Agent is the registration record each inbound agent adapter exports.
// It collapses identity, process recognition, session source, write-back
// control, and consent-gated permissions into five orthogonal axes. Each
// adapter package's Agent() constructor returns one value; the daemon wires
// per-adapter behavior off it via the map projections in
// core/adapters/inbound/agents (Parsers, PIDDiscoverers, ProcessNames,
// SubagentCounters, MetricsProviders) and the Source-variant dispatch
// in core/cmd/irrlichd/wiring.go.
type Agent struct {
	Identity    Identity
	Process     Process
	Source      Source
	Permissions []Permission

	// Usage declares what the adapter's usage accounting covers — which
	// token types its parser reads from the agent's own usage record, and
	// whether a parent's counts exclude its child sessions (#2061). Optional:
	// nil is "not declared", which consumers read as every token count
	// unknown. Declared beside the adapter's parser, never inferred from the
	// adapter's name.
	Usage *session.UsageCoverage

	// ReadsAccess says that the adapter's parser reports what each tool call
	// touches (ParsedEvent.AccessCalls, #2375). Without it a session's record of
	// accesses answers that this agent is not read, never that it touched nothing.
	ReadsAccess bool
}

// Identity is the always-required adapter metadata served via
// GET /api/v1/agents. Frontends key off Name; DisplayName + icons are
// purely presentational.
type Identity struct {
	Name         string // adapter label on events, e.g. "claude-code"
	DisplayName  string // human-readable label, e.g. "Claude Code"
	IconSVGLight string // raw <svg>…</svg> markup, light theme
	IconSVGDark  string // raw <svg>…</svg> markup, dark theme
}

// SkipsPreSession reports whether the scanner mints no pre-session for a
// matched process with this argv: one ExcludeArgv rejects or SessionHostArgv
// recognizes.
func (p Process) SkipsPreSession(argv []string) bool {
	return (p.ExcludeArgv != nil && p.ExcludeArgv(argv)) ||
		(p.SessionHostArgv != nil && p.SessionHostArgv(argv))
}

// Process bundles the two universal process-related contracts every
// adapter must declare: how to recognize the agent's OS processes, and
// how to map a session (by cwd + transcript path) back to a single PID.
type Process struct {
	Match         ProcessMatcher
	PIDForSession PIDDiscoverFunc
	// SharedPIDOwner is optional. It keeps an existing same-adapter root only
	// when that root independently proves it still owns the shared PID.
	// Declaring it also makes the session detector admit a stale transcript
	// that reaches admission as a new session (the startup scan, or a backfill
	// after consent is granted) when PIDForSession names a live process holding
	// it open (#2081). So an adapter declaring it must have a PIDForSession that
	// is a per-session probe — a transcript-writer probe, or kiro-ide's session
	// lease, which names the one session's holder (#513) — never a cwd match:
	// a cwd match would admit every stale transcript in a directory one of its
	// processes runs in. Its
	// Source must also declare ParentSessionIDFromPath, because that admission
	// excludes subagents only through the event's ParentSessionID.
	//
	// Both requirements bind only an adapter whose transcripts can be stale.
	// A DB-backed key — a TranscriptPath carrying "?session=", which a
	// ProcessOwnedStore adapter's watcher emits (opencode, #2107) — never is:
	// the session detector's isStaleTranscript answers false for it, so its
	// admitStaleTranscript admits on its first line and never asks the
	// stale-transcript writer probe; and such a watcher's EventNewSession
	// carries the session's ParentSessionID itself (opencode: emitNewSession,
	// from session_v2.parent_id). Read in core/application/services
	// (helpers.go, session_detector_admission.go) and in opencode's watcher_sessions.go,
	// and pinned by TestAdmitStaleTranscript_DBBackedKeyNeverAsksTheWriterProbe.
	SharedPIDOwner SharedPIDOwnerFunc
	// ReleasedPID is optional. It ends a root session whose PID is still alive
	// but has provably released the session's transcript, for an agent whose
	// sessions are hosted by a process that outlives them, so no exit ever
	// arrives (#2080). Declaring it also makes the session detector follow a
	// session's transcript to a newer file the watcher maps to the same
	// session id, because the probe means something only for the file the
	// agent writes now.
	ReleasedPID ReleasedPIDFunc
	// LauncherPID is optional. For a session bound to a host process, it
	// names the process whose environment and tty feed the session's
	// launcher instead (#2083); see LauncherPIDFunc. The session's PID is
	// untouched.
	LauncherPID LauncherPIDFunc
	// ClientPIDs is optional. It lists the processes a user may be talking to
	// a hosted session through, so that closing the session's one ends the
	// session although its host process lives on (#2233). Needs
	// SessionHostArgv. The session's PID is untouched.
	ClientPIDs ClientPIDsFunc

	// ExcludeArgv, when non-nil, lets an adapter reject a matched process by
	// inspecting its argv. The process scanner consults it after a PID
	// matches Match: returning true means "this is the agent's binary but not
	// a session" (e.g. a background daemon / wrapper that runs the same
	// binary) and no pre-session is minted. The format-specific argv shapes
	// live in the adapter package; the scanner stays generic. A nil argv
	// (unreadable, e.g. hardened-runtime) is passed through, so an adapter's
	// predicate must default to *not* excluding when it can't tell.
	ExcludeArgv func(argv []string) bool

	// SessionHostArgv, when non-nil, recognizes a matched process that hosts
	// this agent's sessions on behalf of the processes a user talks to — the
	// shared codex app-server (#2077), opencode 2.x's service (#2105). The
	// scanner mints no pre-session for it, as for ExcludeArgv. Unlike
	// ExcludeArgv, a root session legitimately binds to it, so nothing reaps a
	// session for being bound to it as infrastructure. With a LauncherPID also
	// declared, a root bound to it retires the pre-session its client left
	// behind (#2082); with none declared, a root bound to it captures no
	// launcher, because the host's env is the spawning client's (#2107). With
	// no ReleasedPID declared, the host's being alive no longer keeps an idle
	// ready root from the ready-session TTL (#2107): the host outlives its
	// sessions and nothing else ends one. A nil argv must not match, as for
	// ExcludeArgv.
	SessionHostArgv func(argv []string) bool

	// RequireKnownHost, when true, gates session admission on the bound
	// process's OS-level ancestry: a candidate PID whose parent chain doesn't
	// resolve to a recognized terminal emulator or IDE is rejected, and no
	// session is created for it. Unlike ExcludeArgv (adapter-specific argv
	// shapes), the ancestry check itself is generic and shared — this is a
	// plain opt-in flag, not a predicate. Added for issue #784: a third-party
	// menu-bar app (CodexBar) kept an Antigravity `agy` CLI process running in
	// the background for quota polling, with no distinguishing argv or cwd
	// signal, so identity has to come from who launched the process instead.
	RequireKnownHost bool
	// HostGatePID is optional and read only with RequireKnownHost. It finds the
	// process that gate judges, in place of PIDForSession, for an agent whose
	// PIDForSession also finds processes the gate must leave alone: a session
	// for which HostGatePID names none is admitted unjudged, and PIDForSession
	// still binds it (#2330).
	HostGatePID PIDDiscoverFunc

	// MayClaimPID is optional. It is for an agent whose PIDForSession may name a
	// process that belongs to another session: one matched by working directory,
	// or one that has gone on to another session. With it declared, a root is
	// given a process only when MayClaimPID agrees, also when another root holds
	// it (#2330). Without it every root is given the process PIDForSession names,
	// and a root that held it is removed as the replaced one.
	MayClaimPID PIDClaimFunc
}
