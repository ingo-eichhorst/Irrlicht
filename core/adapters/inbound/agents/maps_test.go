package agents_test

import (
	"maps"
	"reflect"
	"slices"
	"sort"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/aider"
	"irrlicht/core/adapters/inbound/agents/antigravity"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/inbound/agents/copilot"
	"irrlicht/core/adapters/inbound/agents/dsh"
	"irrlicht/core/adapters/inbound/agents/geminicli"
	"irrlicht/core/adapters/inbound/agents/hermes"
	"irrlicht/core/adapters/inbound/agents/junie"
	"irrlicht/core/adapters/inbound/agents/kirocli"
	"irrlicht/core/adapters/inbound/agents/kiroide"
	"irrlicht/core/adapters/inbound/agents/muse"
	"irrlicht/core/adapters/inbound/agents/opencode"
	"irrlicht/core/adapters/inbound/agents/pi"
	"irrlicht/core/adapters/inbound/agents/vibe"
	"irrlicht/core/domain/agent"
	"irrlicht/core/pkg/tailer"
)

// testAgents mirrors the production agents slice used by main.go and replay.
func testAgents() []agent.Agent {
	return []agent.Agent{
		claudecode.Agent(),
		codex.Agent(),
		pi.Agent(),
		aider.Agent(),
		opencode.Agent(),
	}
}

func TestParsers_includesJSONLineParserAdapters(t *testing.T) {
	m := agents.Parsers(testAgents())
	for _, name := range []string{claudecode.AdapterName, codex.AdapterName, pi.AdapterName} {
		if _, ok := m[name]; !ok {
			t.Errorf("Parsers missing %q", name)
		}
	}
}

func TestParsers_omitsRawAndStoreAdapters(t *testing.T) {
	m := agents.Parsers(testAgents())
	// aider (FilesUnderCWD/RawLineParser) and opencode (ProcessOwnedStore)
	// are intentionally absent — main.go and replay register them
	// explicitly via adapter-package imports.
	if _, ok := m[aider.AdapterName]; ok {
		t.Error("Parsers should not include aider (FilesUnderCWD)")
	}
	if _, ok := m[opencode.AdapterName]; ok {
		t.Error("Parsers should not include opencode (ProcessOwnedStore)")
	}
}

func TestPIDDiscoverers_coversAllAdapters(t *testing.T) {
	m := agents.PIDDiscoverers(testAgents())
	for _, name := range []string{
		claudecode.AdapterName, codex.AdapterName, pi.AdapterName,
		aider.AdapterName, opencode.AdapterName,
	} {
		if _, ok := m[name]; !ok {
			t.Errorf("PIDDiscoverers missing %q", name)
		}
	}
}

// Codex opted in for #2077: its managed app-server daemon writes every TUI's
// rollout, so concurrent codex roots share one PID. Muse opted in for #2084:
// one `muse serve` host holds every hosted session's lock, so concurrent muse
// roots share one PID. OpenCode opted in for #2107: the one 2.x
// `serve --service` process hosts every session no client runs, so concurrent
// client-less opencode roots share its PID. Kiro IDE opted in for #513: one
// extension host per Kiro window holds the lease of every chat in it, so
// that window's kiro-ide roots share its PID. Projected from agents.All(), the
// slice the daemon wires at boot, so an adapter opting in anywhere changes
// this set.
func TestSharedPIDOwners_OptInSet(t *testing.T) {
	m := agents.SharedPIDOwners(agents.All())
	var got []string
	for name, owns := range m {
		if owns != nil {
			got = append(got, name)
		}
	}
	sort.Strings(got)
	want := []string{codex.AdapterName, dsh.AdapterName, kiroide.AdapterName, muse.AdapterName, opencode.AdapterName}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shared PID owners = %v, want %v", got, want)
	}
}

// TestReleasedPIDs_OptInSet pins which adapters end a root whose live PID
// released its transcript (#2080): only codex. Opting in also turns on
// followRolledTranscript's release-probe rule, which muse's shadow file must
// not get.
func TestReleasedPIDs_OptInSet(t *testing.T) {
	got := slices.Sorted(maps.Keys(agents.ReleasedPIDs(agents.All())))
	if want := []string{codex.AdapterName}; !reflect.DeepEqual(got, want) {
		t.Fatalf("released-transcript probes = %v, want %v", got, want)
	}
}

// TestCurrentTranscripts_OptInSet pins which adapters declare a
// rolling-segment resolver (#2187): only mistral-vibe, whose 3.x journal rolls
// into a new segment at every turn end, and mid-turn too (#2188). Opting in turns on
// followRolledTranscript's resolver rule and stops a segment's Remove from
// ending the session, so muse's shadow file must never get it.
func TestCurrentTranscripts_OptInSet(t *testing.T) {
	got := slices.Sorted(maps.Keys(agents.CurrentTranscripts(agents.All())))
	if want := []string{vibe.AdapterName}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rolling-segment resolvers = %v, want %v", got, want)
	}
}

// TestCurrentTranscripts_ProjectsFilesUnderRootResolver pins the projection
// itself, which the empty production set above cannot: a FilesUnderRoot
// adapter's resolver is keyed by its name, and an adapter without one, or with
// another Source variant, is left out.
func TestCurrentTranscripts_ProjectsFilesUnderRootResolver(t *testing.T) {
	resolve := func(path string) string { return path + ".next" }
	segmented := agent.Agent{
		Identity: agent.Identity{Name: "segmented"},
		Source:   agent.FilesUnderRoot{Dir: ".segmented", CurrentTranscript: resolve},
	}
	got := agents.CurrentTranscripts([]agent.Agent{segmented, claudecode.Agent(), opencode.Agent()})
	if keys := slices.Sorted(maps.Keys(got)); !reflect.DeepEqual(keys, []string{"segmented"}) {
		t.Fatalf("projected adapters = %v, want [segmented]", keys)
	}
	if out := got["segmented"]("a.jsonl"); out != "a.jsonl.next" {
		t.Fatalf("projected resolver answered %q, want the declared one's %q", out, "a.jsonl.next")
	}
}

// TestSessionHosts_OptInSet pins which adapters declare a session host
// (#2082): codex, whose app-server hosts every TUI's threads, and opencode,
// whose 2.x background service (`serve --service`) hosts its sessions (#2105),
// and kiro-ide, whose main Kiro.app process hosts the chats (#513).
// Startup projects this set into SetSessionHosts, so an adapter dropping out of
// it turns the hosted-placeholder pairing off for that adapter.
func TestSessionHosts_OptInSet(t *testing.T) {
	got := slices.Sorted(maps.Keys(agents.SessionHosts(agents.All())))
	if want := []string{codex.AdapterName, kiroide.AdapterName, opencode.AdapterName}; !reflect.DeepEqual(got, want) {
		t.Fatalf("session hosts = %v, want %v", got, want)
	}
}

// TestLauncherPIDs_OptInSet pins which adapters attribute a hosted session's
// launcher to another process (#2083): only codex. Startup projects this set
// into SetLauncherPIDs, so an adapter dropping out of it returns every one of
// its hosted roots to the host's launcher.
func TestLauncherPIDs_OptInSet(t *testing.T) {
	got := slices.Sorted(maps.Keys(agents.LauncherPIDs(agents.All())))
	if want := []string{codex.AdapterName}; !reflect.DeepEqual(got, want) {
		t.Fatalf("launcher PIDs = %v, want %v", got, want)
	}
}

// TestClientPIDs_OptInSet pins which adapters end a hosted session with the
// process the user talked to it through (#2233): only codex. Startup projects
// this set into SetClientPIDs, so an adapter dropping out of it keeps every
// hosted root until its host releases it.
func TestClientPIDs_OptInSet(t *testing.T) {
	got := slices.Sorted(maps.Keys(agents.ClientPIDs(agents.All())))
	if want := []string{codex.AdapterName}; !reflect.DeepEqual(got, want) {
		t.Fatalf("client PIDs = %v, want %v", got, want)
	}
}

// TestAntigravityOnlyOptIns pins the two opt-ins of #2330 to antigravity. It is
// the lock for every other agent: without an entry here the host gate judges the
// process binding finds, and a root whose lookup names a held PID takes it over,
// as before the two existed (the LOCK rows of services' takeover tests).
func TestAntigravityOnlyOptIns(t *testing.T) {
	want := []string{antigravity.AdapterName}
	if got := slices.Sorted(maps.Keys(agents.HostGatePIDs(agents.All()))); !reflect.DeepEqual(got, want) {
		t.Errorf("host gate PIDs = %v, want %v", got, want)
	}
	if got := slices.Sorted(maps.Keys(agents.PIDClaims(agents.All()))); !reflect.DeepEqual(got, want) {
		t.Errorf("PID claims = %v, want %v", got, want)
	}
}

func TestProcessNames_matchesConfigShape(t *testing.T) {
	got := agents.ProcessNames(testAgents())
	want := map[string]string{
		claudecode.AdapterName: "claude",
		codex.AdapterName:      "codex",
		pi.AdapterName:         "pi",
		aider.AdapterName:      "aider", // CommandPattern fallback to Identity.Name
		opencode.AdapterName:   "opencode",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ProcessNames: got %v, want %v", got, want)
	}
}

func TestSubagentCounters_onlyClaudecode(t *testing.T) {
	m := agents.SubagentCounters(testAgents())
	if _, ok := m[claudecode.AdapterName]; !ok {
		t.Errorf("SubagentCounters missing %q", claudecode.AdapterName)
	}
	for _, name := range []string{codex.AdapterName, pi.AdapterName, aider.AdapterName, opencode.AdapterName} {
		if _, ok := m[name]; ok {
			t.Errorf("SubagentCounters should not include %q", name)
		}
	}
}

func TestMetricsProviders_onlyOpencode(t *testing.T) {
	m := agents.MetricsProviders(testAgents())
	if _, ok := m[opencode.AdapterName]; !ok {
		t.Errorf("MetricsProviders missing %q", opencode.AdapterName)
	}
	for _, name := range []string{claudecode.AdapterName, codex.AdapterName, pi.AdapterName, aider.AdapterName} {
		if _, ok := m[name]; ok {
			t.Errorf("MetricsProviders should not include %q", name)
		}
	}
}

// --- Census tests over the REAL agents.All() ---
//
// The tests above deliberately use the hand-rolled testAgents() to exercise
// the maps.go builders against a fixed, minimal input. The censuses below
// instead run over agents.All() — the production adapter slice — because
// their whole purpose is to notice when a NEW adapter (or a new seam
// implementation) changes the shape of the monitoring surface.
//
// They exist because .claude/skills/ir:agent-releases/references/
// monitoring-surface.md used to assert these facts in prose ("opencode is
// the only ProcessOwnedStore adapter", the 9-row parser-seam table). Prose
// drifts silently; issue #1096 converted the mechanically-checkable claims
// into invariants. When one of these fails, the fix is usually to update the
// literal below AND the doc — the failure is the reminder to do both.

// TestSourceCensus pins which adapters use each agent.Source variant.
// agent.Source is a sealed sum (unexported isSource marker), so this
// type-switch is exhaustive by construction: a brand-new variant lands in
// the default arm and fails, mirroring the panic in
// core/cmd/irrlichd/wiring.go's buildAgentWatchers.
func TestSourceCensus(t *testing.T) {
	want := map[string][]string{
		"FilesUnderRoot": {
			claudecode.AdapterName, codex.AdapterName, pi.AdapterName,
			kirocli.AdapterName, geminicli.AdapterName,
			antigravity.AdapterName, vibe.AdapterName,
			copilot.AdapterName, junie.AdapterName, muse.AdapterName,
			dsh.AdapterName, kiroide.AdapterName,
		},
		"FilesUnderCWD":     {aider.AdapterName},
		"ProcessOwnedStore": {opencode.AdapterName, hermes.AdapterName},
	}

	got := map[string][]string{}
	for _, a := range agents.All() {
		name := a.Identity.Name
		switch a.Source.(type) {
		case agent.FilesUnderRoot:
			got["FilesUnderRoot"] = append(got["FilesUnderRoot"], name)
		case agent.FilesUnderCWD:
			got["FilesUnderCWD"] = append(got["FilesUnderCWD"], name)
		case agent.ProcessOwnedStore:
			got["ProcessOwnedStore"] = append(got["ProcessOwnedStore"], name)
		default:
			t.Errorf("adapter %q has unhandled agent.Source variant %T — add a case here, "+
				"wire its watcher in buildAgentWatchers, and document it in monitoring-surface.md",
				name, a.Source)
		}
	}

	assertNameSets(t, "agent.Source variant", want, got)
}

// TestParserSeamCensus pins which adapters implement each optional parser
// seam — the "Optional parser seams — who implements what" table in
// monitoring-surface.md. Each seam is consumed by the tailer (or the replay
// engine) via a type assertion, so implementing one silently changes
// runtime behavior; this test makes that visible.
//
// Four of the seams are unexported in package tailer and cannot be named
// from this external test package. They are mirrored below as structurally
// identical local interfaces — Go satisfies interfaces structurally, so a
// mirror matches exactly what the tailer asserts. The mirrors must be kept
// in sync with core/pkg/tailer/parser.go by hand: if a seam's method
// signature changes there, update the mirror here too (a stale mirror makes
// this test assert the wrong contract rather than fail loudly).
func TestParserSeamCensus(t *testing.T) {
	type (
		// mirrors tailer.idleFlusher (parser.go)
		idleFlusher interface {
			IdleFlush(idleFor time.Duration) *tailer.ParsedEvent
		}
		// mirrors tailer.queuedTurnSplitter (parser.go)
		queuedTurnSplitter interface{ SplitsQueuedFollowUpTurns() bool }
		// mirrors tailer.rotationResetter (parser.go)
		rotationResetter interface{ ResetForRotation() }
	)

	seams := []struct {
		seam       string
		implements func(any) bool
		want       []string
	}{
		// tailer.RawLineParser (exported) — the interface, not the
		// agent.RawLineParser FileParser struct of the same name.
		{"RawLineParser", func(p any) bool { _, ok := p.(tailer.RawLineParser); return ok },
			[]string{aider.AdapterName}},
		{"idleFlusher", func(p any) bool { _, ok := p.(idleFlusher); return ok },
			[]string{aider.AdapterName, kiroide.AdapterName}},
		{"queuedTurnSplitter", func(p any) bool { _, ok := p.(queuedTurnSplitter); return ok },
			[]string{vibe.AdapterName}},
		{"rotationResetter (ResetForRotation)", func(p any) bool { _, ok := p.(rotationResetter); return ok },
			[]string{vibe.AdapterName, pi.AdapterName}},
		// agent.PendingContributor is the exported public twin of
		// tailer.pendingContributor, kept in sync at file_parser.go.
		{"pendingContributor", func(p any) bool { _, ok := p.(agent.PendingContributor); return ok },
			[]string{claudecode.AdapterName}},
		{"ParserStateProvider", func(p any) bool { _, ok := p.(tailer.ParserStateProvider); return ok },
			[]string{claudecode.AdapterName, codex.AdapterName, copilot.AdapterName, dsh.AdapterName, vibe.AdapterName, pi.AdapterName}},
		{"TranscriptPathAware", func(p any) bool { _, ok := p.(tailer.TranscriptPathAware); return ok },
			[]string{kirocli.AdapterName, vibe.AdapterName, antigravity.AdapterName, kiroide.AdapterName}},
		{"ReplayStoreStager", func(p any) bool { _, ok := p.(tailer.ReplayStoreStager); return ok },
			[]string{antigravity.AdapterName, kiroide.AdapterName}},
		// agent.SubagentCounter — projected by maps.SubagentCounters, which is
		// how an adapter opts into reporting in-process children. It went
		// uncensused while claudecode was the only implementer; copilot (#1256)
		// is the second, and an adapter silently gaining or losing the seam
		// changes SessionMetrics.OpenSubagents at runtime.
		{"SubagentCounter", func(p any) bool { _, ok := p.(agent.SubagentCounter); return ok },
			[]string{claudecode.AdapterName, copilot.AdapterName}},
		// agent.BillingEvidencer — read off the live parser by the metrics
		// adapter. An adapter gaining it can get a plan's allowance on its
		// sessions, so gaining it is a decision, not a side effect (#2011).
		{"BillingEvidencer", func(p any) bool { _, ok := p.(agent.BillingEvidencer); return ok },
			[]string{claudecode.AdapterName, copilot.AdapterName}},
		// agent.ProviderEvidencer — read off the live parser by the metrics
		// adapter. An adapter gaining it can get the quota of a plan on its
		// sessions, and loses any reading of another provider (#2396).
		{"ProviderEvidencer", func(p any) bool { _, ok := p.(agent.ProviderEvidencer); return ok },
			[]string{pi.AdapterName}},
		// agent.QuotaAbsenceObserver — told by the metrics adapter when a
		// statusline comes without a quota (#2369).
		{"QuotaAbsenceObserver", func(p any) bool { _, ok := p.(agent.QuotaAbsenceObserver); return ok },
			[]string{claudecode.AdapterName}},
	}

	all := agents.All()
	for _, s := range seams {
		t.Run(s.seam, func(t *testing.T) {
			var got []string
			for _, a := range all {
				p := parserOf(t, a)
				if p == nil {
					continue // ProcessOwnedStore carries no parser factory
				}
				if s.implements(p) {
					got = append(got, a.Identity.Name)
				}
			}
			assertNameSets(t, s.seam+" implementers",
				map[string][]string{s.seam: s.want}, map[string][]string{s.seam: got})
		})
	}
}

// parserOf returns a fresh parser instance for a's Source, or nil when the
// variant carries no parser factory (ProcessOwnedStore reads a store
// instead). Fails the test on an unhandled variant so a new sum member
// can't slip past the seam census by silently yielding nil.
func parserOf(t *testing.T, a agent.Agent) any {
	t.Helper()
	switch s := a.Source.(type) {
	case agent.FilesUnderRoot:
		switch p := s.Parser.(type) {
		case agent.JSONLineParser:
			return p.NewParser()
		case agent.RawLineParser:
			return p.NewParser()
		default:
			t.Errorf("adapter %q: unhandled agent.FileParser variant %T", a.Identity.Name, s.Parser)
			return nil
		}
	case agent.FilesUnderCWD:
		return s.Parser.NewParser()
	case agent.ProcessOwnedStore:
		return nil
	default:
		t.Errorf("adapter %q: unhandled agent.Source variant %T", a.Identity.Name, a.Source)
		return nil
	}
}

// assertNameSets compares want/got adapter-name sets per key, order-
// insensitively, reporting each key's difference on its own line.
func assertNameSets(t *testing.T, subject string, want, got map[string][]string) {
	t.Helper()
	keys := map[string]bool{}
	for k := range want {
		keys[k] = true
	}
	for k := range got {
		keys[k] = true
	}
	for k := range keys {
		w, g := append([]string(nil), want[k]...), append([]string(nil), got[k]...)
		sort.Strings(w)
		sort.Strings(g)
		if !reflect.DeepEqual(w, g) {
			t.Errorf("%s %q: got %v, want %v", subject, k, g, w)
		}
	}
}
