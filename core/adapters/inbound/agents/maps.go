// Package agents provides per-adapter map projections of an []agent.Agent
// slice. Callers that consume per-adapter behavior as adapter-name → function
// maps (metrics.Adapter, NewSessionDetector, NewPIDManager, the replay CLI)
// use these helpers; callers that consume per-adapter behavior structurally
// dispatch on agent.Source variants directly.
package agents

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// ParserFactory returns a fresh TranscriptParser instance. Parsers are
// stateful (Claude Code tracks pending turns; Codex tracks a cumulative
// usage cursor), so every TranscriptTailer needs its own instance.
type ParserFactory func() tailer.TranscriptParser

// SubagentCounter reports how many in-process child agents a live session
// currently has open. Adapters that model subagents as separate transcripts
// (codex, pi) don't register a counter — the domain-level summary walks
// file-based children. Claude Code, which tracks subagents inline in the
// parent transcript's metrics, provides a non-nil counter.
type SubagentCounter func(m *tailer.SessionMetrics) int

// MetricsProvider is an optional adapter-supplied function that computes
// session metrics directly from the agent's native storage format, bypassing
// the JSONL-tailer path. Used by adapters (like OpenCode) that store state
// in a database rather than append-only JSONL transcript files.
//
// transcriptPath is whatever the adapter set in agent.Event.TranscriptPath
// (e.g. the SQLite database path). sessionID is the session UUID.
// Returns nil, nil when the session has no data yet.
type MetricsProvider func(transcriptPath, sessionID string) (*session.SessionMetrics, error)

// Parsers produces the adapter-name → parser-factory map consumed by
// metrics.Adapter and the replay CLI's parserFor().
//
// JSONLineParser-shape adapters (claudecode, codex, pi) are produced
// uniformly. FilesUnderCWD (aider) and ProcessOwnedStore (opencode)
// adapters are intentionally omitted — main.go and the replay CLI
// register those entries explicitly via adapter-package imports, since
// the new RawLineParser/ProcessOwnedStore variants don't carry a parser
// factory that's compatible with ParserFactory.
func Parsers(agents []agent.Agent) map[string]ParserFactory {
	m := make(map[string]ParserFactory, len(agents))
	for _, a := range agents {
		if jp, ok := jsonLineParserOf(a); ok {
			np := jp.NewParser
			m[a.Identity.Name] = func() tailer.TranscriptParser {
				return np().(tailer.TranscriptParser)
			}
		}
	}
	return m
}

// PIDDiscoverers produces the adapter-name → PIDDiscoverFunc map consumed
// by NewSessionDetector / NewPIDManager.
func PIDDiscoverers(agents []agent.Agent) map[string]agent.PIDDiscoverFunc {
	m := make(map[string]agent.PIDDiscoverFunc, len(agents))
	for _, a := range agents {
		m[a.Identity.Name] = a.Process.PIDForSession
	}
	return m
}

// SharedPIDOwners projects opt-in per-session ownership probes. Other adapters
// keep the exclusive-root PID policy.
func SharedPIDOwners(agents []agent.Agent) map[string]agent.SharedPIDOwnerFunc {
	m := make(map[string]agent.SharedPIDOwnerFunc)
	for _, a := range agents {
		if a.Process.SharedPIDOwner != nil {
			m[a.Identity.Name] = a.Process.SharedPIDOwner
		}
	}
	return m
}

// ReleasedPIDs projects opt-in released-transcript probes (#2080). Other
// adapters keep ending a session only on process exit or idle expiry.
func ReleasedPIDs(agents []agent.Agent) map[string]agent.ReleasedPIDFunc {
	m := make(map[string]agent.ReleasedPIDFunc)
	for _, a := range agents {
		if a.Process.ReleasedPID != nil {
			m[a.Identity.Name] = a.Process.ReleasedPID
		}
	}
	return m
}

// PIDClaims produces the adapter-name → Process.MayClaimPID map that decides
// whether a root gets the process its discovery named (#2330). Only adapters that
// declare one appear (today: antigravity); every root of the rest gets it.
func PIDClaims(agents []agent.Agent) map[string]agent.PIDClaimFunc {
	m := make(map[string]agent.PIDClaimFunc)
	for _, a := range agents {
		if a.Process.MayClaimPID != nil {
			m[a.Identity.Name] = a.Process.MayClaimPID
		}
	}
	return m
}

// CurrentTranscripts projects opt-in rolling-segment resolvers (#2187): the
// FilesUnderRoot adapters whose session transcript continues in newer sibling
// files. Other adapters keep ending a session when its transcript is removed.
func CurrentTranscripts(agents []agent.Agent) map[string]agent.CurrentTranscriptFunc {
	m := make(map[string]agent.CurrentTranscriptFunc)
	for _, a := range agents {
		if s, ok := a.Source.(agent.FilesUnderRoot); ok && s.CurrentTranscript != nil {
			m[a.Identity.Name] = s.CurrentTranscript
		}
	}
	return m
}

// ProcessNames produces the adapter-name → OS-process-name map used by
// the startup zombie sweep. For ExactName matchers the OS process name
// IS the matcher name. For CommandPattern matchers no reliable OS
// process name exists (e.g. aider runs under python), so we fall back
// to Identity.Name and the zombie sweep does pgrep -x against that. For
// an interpreter-launched agent that finds nothing. For one whose binary
// carries the adapter's name it finds processes by that name alone, which
// need not be the set the adapter's own pattern and argv exclude select:
// for opencode it counts the 2.x service and misses an `opencode2` client
// (#2106).
func ProcessNames(agents []agent.Agent) map[string]string {
	m := make(map[string]string, len(agents))
	for _, a := range agents {
		if e, ok := a.Process.Match.(agent.ExactName); ok {
			m[a.Identity.Name] = e.Name
			continue
		}
		// CommandPattern: fall back to the adapter's Identity.Name.
		m[a.Identity.Name] = a.Identity.Name
	}
	return m
}

// ArgvExcluders produces the adapter-name → Process.ExcludeArgv map consumed by
// the liveness sweep's infra re-validation: a session bound to a still-alive PID
// whose argv the adapter rejects (e.g. Claude Code's --bg-spare pool helper) is a
// ghost and must be reaped (#727). Only adapters that declare a non-nil
// Process.ExcludeArgv appear; the rest get no entry, so the sweep leaves their
// sessions untouched.
func ArgvExcluders(agents []agent.Agent) map[string]func([]string) bool {
	m := make(map[string]func([]string) bool)
	for _, a := range agents {
		if a.Process.ExcludeArgv != nil {
			m[a.Identity.Name] = a.Process.ExcludeArgv
		}
	}
	return m
}

// SessionHosts produces the adapter-name → Process.SessionHostArgv map the
// PID manager uses to retire the pre-session a hosted root's client left
// behind (#2082). Only adapters that declare one appear (today: codex and
// opencode, pinned by TestSessionHosts_OptInSet).
func SessionHosts(agents []agent.Agent) map[string]func([]string) bool {
	m := make(map[string]func([]string) bool)
	for _, a := range agents {
		if a.Process.SessionHostArgv != nil {
			m[a.Identity.Name] = a.Process.SessionHostArgv
		}
	}
	return m
}

// LauncherPIDs produces the adapter-name → Process.LauncherPID map the PID
// manager uses to read a hosted session's launcher from the process the user
// talks to rather than from its host (#2083). Only adapters that declare one
// appear (today: codex).
func LauncherPIDs(agents []agent.Agent) map[string]agent.LauncherPIDFunc {
	m := make(map[string]agent.LauncherPIDFunc)
	for _, a := range agents {
		if a.Process.LauncherPID != nil {
			m[a.Identity.Name] = a.Process.LauncherPID
		}
	}
	return m
}

// ClientPIDs produces the adapter-name → Process.ClientPIDs map the PID manager
// uses to end a hosted session when the process the user talked to it through
// exits (#2233). Only adapters that declare one appear (today: codex).
func ClientPIDs(agents []agent.Agent) map[string]agent.ClientPIDsFunc {
	m := make(map[string]agent.ClientPIDsFunc)
	for _, a := range agents {
		if a.Process.ClientPIDs != nil {
			m[a.Identity.Name] = a.Process.ClientPIDs
		}
	}
	return m
}

// RequireKnownHost produces the adapter-name → Process.RequireKnownHost map
// consumed by session admission's host-ancestry gate: a candidate PID
// launched by something other than a known terminal or IDE is rejected before
// a session is ever created (#784). Only adapters that opt in (today:
// antigravity) appear; the rest get no entry, so admission is unaffected.
func RequireKnownHost(agents []agent.Agent) map[string]bool {
	m := make(map[string]bool)
	for _, a := range agents {
		if a.Process.RequireKnownHost {
			m[a.Identity.Name] = true
		}
	}
	return m
}

// HostGatePIDs produces the adapter-name → Process.HostGatePID map: the
// adapters whose host gate judges another process than the one binding finds
// (#2330). Only adapters that declare one appear (today: antigravity).
func HostGatePIDs(agents []agent.Agent) map[string]agent.PIDDiscoverFunc {
	m := make(map[string]agent.PIDDiscoverFunc)
	for _, a := range agents {
		if a.Process.HostGatePID != nil {
			m[a.Identity.Name] = a.Process.HostGatePID
		}
	}
	return m
}

// SubagentCounters produces the adapter-name → SubagentCounter map
// consumed by metrics.Adapter. Only adapters whose LineParser implements
// agent.SubagentCounter (currently: claudecode) appear in the map.
func SubagentCounters(agents []agent.Agent) map[string]SubagentCounter {
	m := make(map[string]SubagentCounter)
	for _, a := range agents {
		jp, ok := jsonLineParserOf(a)
		if !ok {
			continue
		}
		p := jp.NewParser()
		sc, ok := p.(agent.SubagentCounter)
		if !ok {
			continue
		}
		m[a.Identity.Name] = func(metrics *tailer.SessionMetrics) int {
			return sc.OpenSubagents(metrics)
		}
	}
	return m
}

// MetricsProviders produces the adapter-name → MetricsProvider map
// consumed by metrics.Adapter. Only ProcessOwnedStore adapters with a
// non-nil Reader appear in the map.
func MetricsProviders(agents []agent.Agent) map[string]MetricsProvider {
	m := make(map[string]MetricsProvider)
	for _, a := range agents {
		s, ok := a.Source.(agent.ProcessOwnedStore)
		if !ok || s.Reader == nil {
			continue
		}
		r := s.Reader
		m[a.Identity.Name] = func(transcriptPath, sessionID string) (*session.SessionMetrics, error) {
			return r.ComputeMetrics(transcriptPath, sessionID)
		}
	}
	return m
}

// UsageCoverages produces the adapter-name → usage-coverage map consumed by
// metrics.Adapter (#2061). Only adapters that declare agent.Agent.Usage
// appear; every other adapter's sessions carry no coverage, which consumers
// read as "nothing declared".
func UsageCoverages(agents []agent.Agent) map[string]*session.UsageCoverage {
	m := make(map[string]*session.UsageCoverage)
	for _, a := range agents {
		if a.Usage != nil {
			m[a.Identity.Name] = a.Usage
		}
	}
	return m
}

// AccessReaders is the set of adapters that declare agent.Agent.ReadsAccess
// (#2375).
func AccessReaders(agents []agent.Agent) map[string]bool {
	m := map[string]bool{}
	for _, a := range agents {
		if a.ReadsAccess {
			m[a.Identity.Name] = true
		}
	}
	return m
}

// jsonLineParserOf returns the JSONLineParser carried inside an Agent's
// FilesUnderRoot source (if any). Returns the parser and ok=true when
// the Agent declares a FilesUnderRoot source with a JSONLineParser.
func jsonLineParserOf(a agent.Agent) (agent.JSONLineParser, bool) {
	s, ok := a.Source.(agent.FilesUnderRoot)
	if !ok {
		return agent.JSONLineParser{}, false
	}
	jp, ok := s.Parser.(agent.JSONLineParser)
	return jp, ok
}
