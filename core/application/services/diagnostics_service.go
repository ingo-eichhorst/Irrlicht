package services

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"strings"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/ports/outbound"
)

// maxBundleLogBytes caps the trimmed event log included in a diagnostics
// bundle. Raw logs reach ~58 MB on a busy machine; this keeps the bundle
// predictable while preserving the newest activity (the tail), which is what a
// fresh bug report needs.
const maxBundleLogBytes = 10 * 1024 * 1024

// DiagnosticsPaths are the resolved, IRRLICHT_HOME-aware locations the bundle
// reads from. The daemon computes them once at wiring time so the service stays
// free of path-resolution logic and is trivially testable with t.TempDir().
type DiagnosticsPaths struct {
	Home            string // user home, rewritten to "~" in redacted output
	InstancesDir    string // persisted session files (<id>.json)
	LedgerDir       string // per-session ledgers (*.ledger.json)
	LogsDir         string // event logs (events.log*)
	PermissionsFile string // consent state (permissions.json)
}

// DiagnosticsService assembles a redacted .tar.gz snapshot of daemon state for
// bug reports (#736). It streams to any io.Writer, so the same engine backs the
// GET /debug/bundle endpoint and the irrlichd --diagnose CLI. All file paths
// are injected via DiagnosticsPaths; the service performs no path resolution.
type DiagnosticsService struct {
	repo           outbound.SessionRepository
	obs            outbound.ProcessObserver
	isAlive        func(int) bool
	agents         []agent.Agent
	defaultAdapter string // adapter a session with an empty Adapter belongs to
	cfg            config.Config
	version        string
	paths          DiagnosticsPaths
	hookHealth     func() HookHealthSnapshot
	probeHealth    func() ProbeHealthSnapshot
	numbersOnly    *NumbersOnlyGate
	ledgerFilename func(transcriptPath string) string
}

// UnknownHookEvent is one (adapter, event name) pair a hook receiver was sent
// and did not recognize, with how many times it arrived (issue #1364). The name
// is half the key on purpose: an upstream rename arrives on every tool call
// forever, a stray local POST arrives once, and a count that cannot separate
// those says nothing.
type UnknownHookEvent struct {
	Adapter string `json:"adapter"`
	Event   string `json:"event"`
	Count   uint64 `json:"count"`
}

// HookHealthSnapshot is the receiver-side hook counters at one instant.
//
// It is a plain value handed in by the composition root rather than read from
// the adapter package, because application/services must not import
// adapters/inbound — the hexagonal rule core/architecture_test.go enforces. The
// daemon converts hookjson's snapshot into this; --diagnose supplies nothing.
type HookHealthSnapshot struct {
	// UnknownEvents is every retained (adapter, name) pair with its count.
	UnknownEvents []UnknownHookEvent
	// UnknownNamesDropped is how many sightings arrived, PER ADAPTER, after the
	// receivers' bounded name table saturated. A non-empty map means
	// UnknownEvents is incomplete for those adapters — reported, and attributed,
	// so a reader never has to infer either fact.
	UnknownNamesDropped map[string]uint64
	// UnknownEventsTotal is every unrecognized event seen, named or dropped, so
	// the total is read rather than reconstructed.
	UnknownEventsTotal uint64

	// Channels is the hook-liveness watchdog's per-adapter view (issue #1368):
	// which channels are being watched, how many requests each has delivered,
	// and which are currently treated as dead. It rides in the SAME snapshot as
	// the unrecognized-event counters, and hooks.json renders both in one
	// section, because they answer two halves of one question — "are hooks
	// arriving, and do we understand them" — and because a second nil-meaningful
	// seam would be a second thing to get wrong in the CLI case.
	Channels []HookChannelHealth

	// ReceiptsTotal is every consent-passed hook request this process was
	// handed, across all adapters.
	ReceiptsTotal uint64

	// EntryReverification is the periodic entry-presence loop's view (#1372):
	// per hook install, whether our entries are still in the agent's config,
	// how often they have had to be put back, and whether a repair storm is
	// being backed off from. It rides in this same snapshot, and renders into
	// the same hooks.json section, for the reason Channels does — a reader
	// looking at "hooks aren't working" needs all three diagnoses side by side,
	// and a fourth nil-meaningful seam would be a fourth thing to get wrong in
	// the --diagnose case.
	EntryReverification HookEntryReverifySnapshot
}

// ProbeCount is one bounded child process the daemon runs, with how often it
// ANSWERED, how often it did not, and how often a memo answered for it without
// starting a child at all (issue #1534).
//
// Six issues in this family — #1485, #1492, #1513, #1524, #1533, #1537 — each
// fixed one probe that collapsed "I could not look" into "I looked and there
// was nothing", and each closed with the same footer: nothing measures how
// often it actually happens. Three of them fail OPEN, so a probe failing
// constantly and one that never fails produce the same observable daemon.
// Unanswered is the number that was missing.
type ProbeCount struct {
	// Probe is the per-call-site kind token, e.g. "lsof.herdr_clients". Per
	// call site rather than per tool: `lsof` answers three different questions
	// here and `ps` two, and a count that cannot say WHICH stopped being
	// answered is the single-scalar failure #1364 already paid for.
	Probe string `json:"probe"`
	// Answered is how many children ran to a normal exit.
	Answered uint64 `json:"answered"`
	// Unanswered is how many were killed (the 2s ceiling, an OOM kill), never
	// started, or failed to fork.
	Unanswered uint64 `json:"unanswered"`
	// MemoHits is how many calls a memo served without starting a child
	// (#1544). Only two probes have a memo, so a zero here is a finding of
	// nothing rather than an inability to look.
	MemoHits uint64 `json:"memo_hits"`
}

// ProbeHealthSnapshot is the probe counters at one instant.
//
// Like HookHealthSnapshot it is a plain value handed in by the composition
// root, because application/services must not import adapters/inbound — the
// hexagonal rule core/architecture_test.go enforces. The daemon converts
// processlifecycle's snapshot into this; --diagnose supplies nothing.
type ProbeHealthSnapshot struct {
	// Probes is every declared probe kind, including one that never ran: a
	// zero row is itself evidence (a missing tool, a daemon that never
	// resolved a host) and omitting it would leave a reader unable to tell
	// "never ran" from "no such probe in this build".
	Probes []ProbeCount
	// OutcomeRule is the counting rule, taken from the package that does the
	// counting rather than restated here — a definition written twice is one
	// that can describe behaviour it no longer has.
	OutcomeRule string
	// UndeclaredKinds is how many observations named a probe kind nobody
	// declared. Non-zero means Probes is INCOMPLETE.
	UndeclaredKinds uint64
	// ClientLoops is #1558's figures, one row per MULTIPLEXER: how many
	// attached-client candidates that host loop asked about, how many times it
	// stopped early because the aggregate budget was already spent, and how
	// many of those had probed nothing at all — the scan ahead of the loop
	// having spent the whole budget, which is the degradation #1558 was filed
	// about. Not probe rows — no child process is involved — so they are
	// reported beside them rather than as an outcome.
	ClientLoops []ClientLoopCount
	// ClientLoopStarvationRule is what "starved by scan" means, taken from the
	// package that decides it for the reason OutcomeRule above is.
	ClientLoopStarvationRule string
	// UndeclaredClientLoopKinds is how many observations named a multiplexer
	// nobody declared. Non-zero means ClientLoops is INCOMPLETE.
	UndeclaredClientLoopKinds uint64
	// HostGate is #1525's figures: what the #784 host-admission gate decided,
	// per outcome. Not probe rows either, and carried here rather than in a
	// snapshot of their own because they are the DOWNSTREAM view of the same
	// events — a walk aborts because a probe did not answer, so the cause and
	// the effect belong in one artifact and one nil-meaningful seam. hooksView
	// already argues that a fourth such seam is a fourth thing to get wrong in
	// the --diagnose case.
	HostGate []HostGateOutcomeCount
	// HostGateOutcomeRule is what the outcome tokens mean, taken from the
	// package that decides them for the reason OutcomeRule above is.
	HostGateOutcomeRule string
	// UndeclaredHostGateOutcomes is how many evaluations named an outcome
	// nobody declared. Non-zero means HostGate is INCOMPLETE.
	UndeclaredHostGateOutcomes uint64
}

// ClientLoopCount is one multiplexer's attached-client host loop, as probes.json
// reports it (issue #1558). A plain mirror of processlifecycle's own row, for
// the reason ProbeCount is one: application/services must not import an inbound
// adapter.
//
// One row per multiplexer rather than one pair of scalars, because the two
// scans ahead of the shared loop differ by more than an order of magnitude
// (`tmux list-clients` ~14ms, `lsof` of a herdr client log ~0.3-0.45s) and a
// merged figure cannot say which of them starved. That is not a hypothetical
// merge: #1573's figures were named `herdr_*` while the tmux producer had been
// incrementing them since #1501.
type ClientLoopCount struct {
	// Multiplexer is the token, e.g. "herdr".
	Multiplexer string `json:"multiplexer"`
	// CandidatesProbed is the denominator — how many attached-client candidates
	// this loop asked about.
	CandidatesProbed uint64 `json:"candidates_probed"`
	// AbandonedOnBudget is how many times it stopped early on the aggregate
	// budget (#1529), one per event rather than per candidate left unread.
	AbandonedOnBudget uint64 `json:"abandoned_on_budget"`
	// StarvedByScan is the subset of those where the loop had probed NOTHING.
	StarvedByScan uint64 `json:"starved_by_scan"`
}

// HostGateOutcomeCount is one outcome of the #784 host-admission gate and how
// often it happened (issue #1525).
//
// The gate has four outcomes on macOS and only one of them left any trace: a
// completed walk that found no allow-listed host logs a line (that is #784
// working), while a completed walk that DID find one, and a walk that reached no
// verdict at all, were both silent. The second silence is the expensive one —
// since #1513 a walk that reached no verdict ADMITS, so the gate quietly stops
// gating and a session admitted on no evidence has nothing anywhere to explain
// it. Since #1574 that case is TWO rows, because the two causes call for
// different responses: a probe that did not answer is a machine to look at, a
// process that no longer exists is a race to expect.
type HostGateOutcomeCount struct {
	// Outcome is the token, e.g. "admitted.walk_aborted". Its prefix is the
	// verdict, so the table reads without a legend.
	Outcome string `json:"outcome"`
	// Count is how many evaluations ended that way.
	Count uint64 `json:"count"`
}

// DiagnosticsServiceDeps bundles NewDiagnosticsService's dependencies.
type DiagnosticsServiceDeps struct {
	Repo    outbound.SessionRepository
	Obs     outbound.ProcessObserver
	IsAlive func(int) bool // per-PID liveness probe (processlifecycle.IsAlive in production)
	Agents  []agent.Agent  // supplies both process matchers (full landscape) and per-adapter infra-argv predicates (ghost-session diagnosis)
	// DefaultAdapter is the adapter an empty-Adapter session belongs to
	// (claudecode.AdapterName), injected so the application layer needn't
	// import the inbound adapter.
	DefaultAdapter string
	Cfg            config.Config
	Version        string
	Paths          DiagnosticsPaths
	// HookHealth snapshots the live hook-receiver counters. NIL IS MEANINGFUL:
	// it says this process never served a hook (the --diagnose CLI), and
	// hooks.json then omits the counts and says where the real ones are, rather
	// than publishing zeros that look like an all-clear.
	HookHealth func() HookHealthSnapshot
	// ProbeHealth snapshots the in-process probe counters (#1534). NIL IS
	// MEANINGFUL and means something SHARPER than HookHealth's nil: the
	// --diagnose CLI does run probes — collecting processes.json shells out to
	// pgrep and lsof through the observer — so its counters are not
	// structurally zero, they are a handful of numbers describing that CLI's
	// own bundle collection. Publishing those under the same field names as
	// the daemon's would be worse than publishing zeros, because they look
	// plausible. probesView omits them and says so.
	ProbeHealth func() ProbeHealthSnapshot
	// NumbersOnly keeps the text of numbers-only sessions out of the bundle
	// (#2372). Nil when no folder is listed.
	NumbersOnly *NumbersOnlyGate
	// LedgerFilename names a transcript's file in Paths.LedgerDir. Needed only
	// with NumbersOnly, to tell whose ledger a file is.
	LedgerFilename func(transcriptPath string) string
}

// NewDiagnosticsService wires the service.
func NewDiagnosticsService(deps DiagnosticsServiceDeps) *DiagnosticsService {
	return &DiagnosticsService{
		repo:           deps.Repo,
		obs:            deps.Obs,
		isAlive:        deps.IsAlive,
		agents:         deps.Agents,
		defaultAdapter: deps.DefaultAdapter,
		cfg:            deps.Cfg,
		version:        deps.Version,
		paths:          deps.Paths,
		hookHealth:     deps.HookHealth,
		probeHealth:    deps.ProbeHealth,
		numbersOnly:    deps.NumbersOnly,
		ledgerFilename: deps.LedgerFilename,
	}
}

// WriteBundle writes the gzip+tar bundle to w. Per-artifact failures are
// recorded into a collection-errors.txt entry rather than aborting the bundle —
// a partial snapshot still helps. Only a failure of the tar/gzip writer itself
// returns an error.
func (s *DiagnosticsService) WriteBundle(w io.Writer) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	b := &bundleBuilder{tw: tw, red: NewRedactor(s.paths.Home), now: time.Now()}

	b.addText("version.txt", s.versionText(b.now))
	b.addText("system.txt", systemText())
	b.addJSON("config.json", s.configView())
	b.addRawFile("permissions.json", s.paths.PermissionsFile)

	sessions, err := s.repo.ListAll()
	if err != nil {
		b.errf("sessions.json: ListAll: %v", err)
		sessions = nil
	}
	s.hideCoveredSessions(sessions, b.red)
	b.addJSON("state.json", stateView(sessions, b.now))
	b.addJSON("sessions.json", sessions)
	s.addInstances(b)
	s.addLedgers(b, sessions)
	b.addJSON("liveness.json", s.liveness(sessions, b.red))
	b.addJSON("processes.json", s.processes(b.red))
	b.addJSON("hooks.json", s.hooksView())
	b.addJSON("probes.json", s.probesView())
	s.addLogs(b)

	if errs := b.errs; len(errs) > 0 {
		b.addText("collection-errors.txt", strings.Join(errs, "\n")+"\n")
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}
