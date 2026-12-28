package services

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
)

// probesView renders probes.json: how often each bounded child process the
// daemon runs actually ANSWERED (issue #1534).
//
// It is a sibling of hooks.json rather than a section inside it. The two answer
// different questions of different subjects — what arrived at our HTTP
// endpoints, versus what came back from the children we start — and the one
// thing they share is the honesty problem below, which is a reason to draw the
// seam the same way, not to merge the artifacts.
//
// That honesty problem is SHARPER here than for hooks, and getting it wrong
// would be worse. `irrlichd --diagnose` builds its bundle in a separate,
// freshly launched process, and unlike the hook case that process is not
// structurally quiet: collecting processes.json walks every adapter's matcher
// through the observer, which on macOS is `pgrep` and `lsof`. So its counters
// are non-zero — a handful of probes, run by the bundle collector itself, in
// the last second. Published under the daemon's field names they would read as
// a measurement of the daemon's probe health, and they would look plausible
// enough that nobody would check. Zeros at least announce themselves. So when
// no snapshot source is wired the counts are OMITTED and the section says both
// that they are missing and why the numbers this process could have printed
// would not have been the ones asked for.
func (s *DiagnosticsService) probesView() any {
	if s.probeHealth == nil {
		// A DIFFERENT shape, not the daemon shape with this CLI's own numbers
		// (or zeros) in it — the same rule hooksView follows, for a reason that
		// is one step stronger. See the doc comment above.
		return struct {
			CollectedFrom  string `json:"collected_from"`
			Note           string `json:"note"`
			HostGateNote   string `json:"host_gate_note"`
			ClientLoopNote string `json:"client_host_loop_note"`
		}{
			CollectedFrom: "cli",
			Note: "Collected by `irrlichd --diagnose`, which is not the process that runs the daemon's " +
				"probes, so the per-probe answered/unanswered counters are omitted rather than reported. " +
				"Note they are NOT zero in this process: building processes.json shells out to pgrep and " +
				"lsof through the same observer, so this process has a few counts of its own, describing " +
				"nothing but its own bundle collection — which is why they are omitted rather than printed. " +
				"For the daemon's real counts, fetch GET /debug/bundle from the running daemon.",
			// A DIFFERENT reason from the probe rows above it, in the same
			// section, and saying which is the point. The probe counters are
			// non-zero-but-irrelevant here; the host-gate counters are
			// structurally zero, because runDiagnose never builds a
			// SessionDetector and therefore never calls SetHostGate, so no code
			// path in this process can evaluate the gate even once. Copying the
			// sentence above would teach a reader that this process runs the
			// gate, and copying hooks.json's would be right by accident.
			HostGateNote: "The #784 host-gate outcome counters (#1525) are omitted here too, for a DIFFERENT reason " +
				"than the probe counters above: `irrlichd --diagnose` never builds a session detector, so it never " +
				"installs the gate and cannot evaluate it — these counters are structurally zero in this process, " +
				"not small-and-irrelevant. The gate's aborted-walk line IS logged, so events.log in this bundle still " +
				"carries any `#784 host gate ADMITTED this session` line. For the counts, fetch GET /debug/bundle " +
				"from the running daemon.",
			// #1558's rows share the HOST GATE's reason, not the probe rows'.
			// Said explicitly rather than left to be inferred from the field
			// order: `--diagnose` really does run probes, so a reader who
			// carried the probe sentence down to this section would conclude
			// that this process resolves multiplexer hosts and that a zero
			// here means it found no starvation. It resolves none.
			ClientLoopNote: "The attached-client host loop counters (#1558) are omitted here for the SAME reason as the " +
				"host-gate counters above and NOT for the probe counters' reason: reaching that loop needs " +
				"ReadLauncherEnv or the liveness sweep's refreshMultiplexerHosts, and `irrlichd --diagnose` runs " +
				"neither — it never builds a session detector and never resolves a herdr or tmux host, so these " +
				"counters are structurally zero in this process rather than small-and-irrelevant. For the counts, " +
				"fetch GET /debug/bundle from the running daemon.",
		}
	}

	snap := s.probeHealth()
	// Copied before sorting, for the reason hooksView copies its events: the
	// slice belongs to the injected snapshot source, and reordering a caller's
	// slice in place is the aliasing bug this repo has already paid for once
	// (#965/#967/#975).
	probes := append([]ProbeCount(nil), snap.Probes...)
	sort.Slice(probes, func(i, j int) bool { return probes[i].Probe < probes[j].Probe })
	var totalUnanswered uint64
	for _, p := range probes {
		totalUnanswered += p.Unanswered
	}
	// Copied for the reason probes is, and sorted by the same argument: two
	// captures of one daemon must diff cleanly.
	hostGate := append([]HostGateOutcomeCount(nil), snap.HostGate...)
	sort.Slice(hostGate, func(i, j int) bool { return hostGate[i].Outcome < hostGate[j].Outcome })
	// Copied and sorted for the reason probes is.
	clientLoops := append([]ClientLoopCount(nil), snap.ClientLoops...)
	sort.Slice(clientLoops, func(i, j int) bool { return clientLoops[i].Multiplexer < clientLoops[j].Multiplexer })
	return struct {
		CollectedFrom       string                 `json:"collected_from"`
		OutcomeRule         string                 `json:"outcome_rule"`
		Probes              []ProbeCount           `json:"probes"`
		TotalUnanswered     uint64                 `json:"total_unanswered"`
		UndeclaredKinds     uint64                 `json:"undeclared_probe_kinds,omitempty"`
		ClientLoops         []ClientLoopCount      `json:"client_host_loops"`
		ClientLoopRule      string                 `json:"client_host_loop_starvation_rule"`
		ClientLoopUndecl    uint64                 `json:"undeclared_client_loop_kinds,omitempty"`
		HostGate            []HostGateOutcomeCount `json:"host_gate"`
		HostGateRule        string                 `json:"host_gate_outcome_rule"`
		HostGateAbortNote   string                 `json:"host_gate_aborted_walk_note,omitempty"`
		HostGateReconcile   string                 `json:"host_gate_reconciliation_note,omitempty"`
		HostGateUndeclared  uint64                 `json:"undeclared_host_gate_outcomes,omitempty"`
		HostGateUndeclNote  string                 `json:"undeclared_host_gate_outcomes_note,omitempty"`
		HostGatePlatformNte string                 `json:"host_gate_platform_note,omitempty"`
		UnansweredNote      string                 `json:"unanswered_note,omitempty"`
		UndeclaredNote      string                 `json:"undeclared_probe_kinds_note,omitempty"`
		ClientAbandonNote   string                 `json:"client_host_loop_abandonment_note,omitempty"`
		ClientStarvedNote   string                 `json:"client_host_loop_starvation_note,omitempty"`
		ClientUndeclNote    string                 `json:"undeclared_client_loop_kinds_note,omitempty"`
		MemoNote            string                 `json:"memo_note"`
		PlatformNote        string                 `json:"platform_note,omitempty"`
	}{
		CollectedFrom:       "daemon",
		OutcomeRule:         snap.OutcomeRule,
		Probes:              probes,
		TotalUnanswered:     totalUnanswered,
		UndeclaredKinds:     snap.UndeclaredKinds,
		ClientLoops:         clientLoops,
		ClientLoopRule:      snap.ClientLoopStarvationRule,
		ClientLoopUndecl:    snap.UndeclaredClientLoopKinds,
		HostGate:            hostGate,
		HostGateRule:        snap.HostGateOutcomeRule,
		HostGateAbortNote:   hostGateAbortedWalkNote(hostGate),
		HostGateReconcile:   hostGateReconciliationNote(hostGate, probes),
		HostGateUndeclared:  snap.UndeclaredHostGateOutcomes,
		HostGateUndeclNote:  undeclaredHostGateOutcomesNote(snap.UndeclaredHostGateOutcomes),
		HostGatePlatformNte: hostGatePlatformNote(),
		UnansweredNote:      unansweredProbeNote(probes),
		UndeclaredNote:      undeclaredProbeKindsNote(snap.UndeclaredKinds),
		ClientAbandonNote:   clientLoopAbandonmentNote(clientLoops),
		ClientStarvedNote:   clientLoopStarvationNote(clientLoops),
		ClientUndeclNote:    undeclaredClientLoopKindsNote(snap.UndeclaredClientLoopKinds),
		MemoNote: "memo_hits are calls a memo answered without starting a child (#1544), so they are NOT " +
			"included in answered/unanswered — answered+unanswered is how often a child actually ran, and " +
			"answered+unanswered+memo_hits is how often the probe was asked. Only ps.proc_info and " +
			"plutil.bundle_id have a memo; a zero elsewhere means there is no memo, not that it never hit.",
		PlatformNote: probePlatformNote(),
	}
}

// hostGateOutcomeCount pulls one outcome's count out of a snapshot. A token the
// snapshot does not carry reads as zero, which is right: the rows come from the
// package that declares them, so an absent row is a build without that outcome.
func hostGateOutcomeCount(rows []HostGateOutcomeCount, outcome string) uint64 {
	for _, row := range rows {
		if row.Outcome == outcome {
			return row.Count
		}
	}
	return 0
}

// Host-gate outcome tokens, as this layer reads them out of the snapshot.
//
// These are strings rather than an import because application/services must not
// import the inbound adapter that declares them (core/architecture_test.go).
// The copy is deliberate and narrow: it is used only to pick the two rows the
// notes below are about, never to decide anything the daemon acts on, and the
// gate's own verdict is derived from the outcome in the package that owns it —
// so a rename here can lose a note, and can never change an admission.
const (
	hostGateOutcomeWalkAborted  = "admitted.walk_aborted"
	hostGateOutcomeProcessGone  = "admitted.process_gone"
	hostGateOutcomeNotEvaluated = "admitted.not_evaluated"
)

// hostGateAbortedWalkNote fires only when the #784 gate actually admitted a
// session on a walk it could not complete — the figure #1513 and #1524 both
// closed as unmeasured, and the reason this section exists (#1525).
func hostGateAbortedWalkNote(rows []HostGateOutcomeCount) string {
	aborted := hostGateOutcomeCount(rows, hostGateOutcomeWalkAborted)
	if aborted == 0 {
		return ""
	}
	var evaluated uint64
	for _, row := range rows {
		if row.Outcome != hostGateOutcomeNotEvaluated {
			evaluated += row.Count
		}
	}
	return fmt.Sprintf("The #784 host-admission gate admitted %d of %d evaluated session(s) on an ancestry walk it "+
		"could NOT complete. Each of those was admitted on no evidence: the walk did not report a non-interactive "+
		"host, it reported nothing at all, and admitting is the deliberate direction (#1513) because rejecting on an "+
		"unanswered probe declines a legitimate session for the lifetime of the daemon. If a session appeared that "+
		"nobody started interactively, these are the candidates, and events.log names them (component host-gate). "+
		"This is a different row from rejected.no_known_host, which is a walk that RAN and found no allow-listed "+
		"terminal or IDE — that one is #784 working.", aborted, evaluated)
}

// hostGateReconciliationNote cross-checks #1525's aborted walks against
// #1534's probe non-answers, which is the pair of numbers neither issue could
// compare on its own.
//
// A walk aborts because readProcInfo or bundleIDForAppPath returned an error,
// and both are bounded shellouts counted by ps.proc_info and plutil.bundle_id.
// Until #1574 the two figures were not comparable at all: readProcInfo
// classified an ANSWERED "no such process" (`ps` exit 1 for a reaped pid) as a
// probe failure, so a walk could abort with the probe counter recording perfect
// health, and this note existed mostly to stop a reader concluding the counters
// were broken. That reason is gone — a gone process now reaches its own row —
// so the note reports a comparison that is meant to hold, and says which way to
// read it when it does not.
func hostGateReconciliationNote(rows []HostGateOutcomeCount, probes []ProbeCount) string {
	aborted := hostGateOutcomeCount(rows, hostGateOutcomeWalkAborted)
	gone := hostGateOutcomeCount(rows, hostGateOutcomeProcessGone)
	if aborted == 0 && gone == 0 {
		return ""
	}
	var nonAnswers uint64
	for _, p := range probes {
		if p.Probe == "ps.proc_info" || p.Probe == "plutil.bundle_id" {
			nonAnswers += p.Unanswered
		}
	}
	note := fmt.Sprintf("Cross-check: %d aborted walk(s) against %d unanswered ps.proc_info/plutil.bundle_id "+
		"probe(s), the only two children a walk can abort on. ", aborted, nonAnswers)
	if gone > 0 {
		note += fmt.Sprintf("The %d admitted.process_gone walk(s) are NOT part of that comparison and need no "+
			"non-answer behind them (#1574): there `ps` ANSWERED that a process in the chain no longer exists, which "+
			"is the ordinary race between PID discovery and a short-lived agent process rather than a probe that "+
			"failed. ", gone)
	}
	if aborted > 0 && nonAnswers == 0 {
		return note + "Zero non-answers beside a non-zero ABORT count is worth a second look: since #1574 an " +
			"answered \"no such process\" is counted as admitted.process_gone above, so an aborted walk means a `ps` " +
			"or `plutil` was killed, never started or failed to fork — or, rarely, that a `ps` answered with a line " +
			"this daemon could not parse, the one remaining way an answered probe still ends a walk."
	}
	return note + "The two are not required to be equal in either direction: one walk reads several ancestors, so " +
		"one abort can follow several non-answers, and a probe can be run by something other than this gate. " +
		"Non-answers far exceeding aborts means the failing probe is mostly being run elsewhere."
}

// undeclaredHostGateOutcomesNote fires only when an evaluation named an outcome
// nothing declared — which means the host_gate rows are incomplete, and a
// reader must not have to work that out by noticing they do not add up.
func undeclaredHostGateOutcomesNote(n uint64) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d host-gate evaluation(s) named an outcome that is not in the declared set, so the "+
		"host_gate rows above are INCOMPLETE and no row accounts for them. This is a wiring defect in the "+
		"daemon, not a machine condition.", n)
}

// hostGatePlatformNote says out loud that ancestry walking is macOS-only, so a
// non-darwin bundle's admitted.not_evaluated row reads as "this platform
// declines to look" rather than as a gate that admitted everything.
func hostGatePlatformNote() string {
	if runtime.GOOS == "darwin" {
		return ""
	}
	return "The #784 gate walks process ancestry, which is implemented on macOS only — the exclusion signal it " +
		"backs (a menu-bar app keeping an agent CLI alive for quota polling) does not exist on " + runtime.GOOS +
		". So every row here but admitted.not_evaluated is structurally zero, and that row is the gate reporting " +
		"that it declined to look rather than a verdict it reached."
}

// unansweredProbeNote explains what a non-zero unanswered count means, and —
// like silentChannelNote beside it — what it does not. Emitted only when
// something actually went unanswered, so a healthy bundle keeps the terse rows
// and no essay.
func unansweredProbeNote(probes []ProbeCount) string {
	var failing []string
	for _, p := range probes {
		if p.Unanswered > 0 {
			failing = append(failing, fmt.Sprintf("%s (%d of %d runs)", p.Probe, p.Unanswered, p.Answered+p.Unanswered))
		}
	}
	if len(failing) == 0 {
		return ""
	}
	return "Probe(s) that did not answer: " + strings.Join(failing, ", ") +
		". A non-answer is a child killed by its 2-second ceiling, killed by something else, or never " +
		"started — never a tool that ran and reported nothing, which is an ANSWER and is counted as one. " +
		"This matters most where the caller fails OPEN: IsKnownInteractiveHost (#1513/#1524) admits a " +
		"session whose ancestry walk it could not complete, so a climbing count on ps.proc_info or " +
		"plutil.bundle_id means the #784 admission gate is quietly not gating. Where the caller degrades " +
		"instead (#1485/#1492/#1537), the cost is a host-window enrichment that stops resolving rather " +
		"than a wrong one. Measured on one machine plutil stayed ~25x under its ceiling even at 12x CPU " +
		"oversubscription, so if these counts are non-zero the trigger is something other than CPU " +
		"pressure and this bundle is the first evidence of it."
}

// undeclaredProbeKindsNote fires only when the counters saw a probe kind
// nothing declared — which means the rows above are incomplete, and a reader
// must not have to work that out by noticing they do not add up.
func undeclaredProbeKindsNote(n uint64) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d probe observation(s) named a kind that is not in the declared set, so the "+
		"probes list above is INCOMPLETE and no row accounts for them. This is a wiring defect in the "+
		"daemon, not a machine condition.", n)
}

// clientLoopAbandonmentNote fires only when some attached-client loop actually
// stopped early on its aggregate budget (#1529/#1558).
//
// It names the multiplexers rather than summing, because the two producers'
// scans differ by more than an order of magnitude and a total says nothing
// about which indirection is degrading.
func clientLoopAbandonmentNote(rows []ClientLoopCount) string {
	var parts []string
	var total uint64
	for _, row := range rows {
		if row.AbandonedOnBudget == 0 {
			continue
		}
		total += row.AbandonedOnBudget
		parts = append(parts, fmt.Sprintf("%s abandoned %d of %d candidate probe(s)",
			row.Multiplexer, row.AbandonedOnBudget, row.CandidatesProbed))
	}
	if total == 0 {
		return ""
	}
	return fmt.Sprintf("%s — the aggregate budget (#1529) was already spent when the loop reached a "+
		"candidate. The answer is then \"I could not look\", which clears no stored host and is re-probed "+
		"on the next sweep, so this is a deferred host-window recovery rather than a wrong answer. "+
		"See client_host_loop_starvation_note for the half of this that #1558 is actually about.",
		strings.Join(parts, "; "))
}

// clientLoopStarvationNote is #1558's own figure, and the reason that issue
// could not be decided before it existed.
//
// It is deliberately a SEPARATE note from the abandonment one rather than a
// sentence inside it: an abandonment after the loop probed candidates is the
// loop spending its own share, which splitting the budget per stage would not
// fix, and the two arriving as one number is exactly what made "how often does
// the scan starve the loop" unanswerable. It also states the denominator and
// what a reader should do with a non-zero — a bare count invites the tuning the
// issue exists to defer until there is a distribution.
func clientLoopStarvationNote(rows []ClientLoopCount) string {
	var parts []string
	var total uint64
	for _, row := range rows {
		if row.StarvedByScan == 0 {
			continue
		}
		total += row.StarvedByScan
		parts = append(parts, fmt.Sprintf("%s starved %d of its %d abandonment(s)",
			row.Multiplexer, row.StarvedByScan, row.AbandonedOnBudget))
	}
	if total == 0 {
		return ""
	}
	return fmt.Sprintf("#1558: %s. A starved loop probed NO candidate at all, so the scan ahead of it "+
		"(lsof for herdr, `tmux list-clients` for tmux) spent the whole aggregate budget on its own and "+
		"still succeeded — the one window #1529's bound does not cover, and the case in which splitting "+
		"the budget between the two stages would help. It costs availability, never correctness: the "+
		"answer is \"I could not look\", no stored host is cleared, and the memo re-probes next sweep. "+
		"Before acting on this, capture the DISTRIBUTION of scan times behind it; a starvation count on "+
		"its own does not say what a per-stage cap should be.", strings.Join(parts, "; "))
}

// undeclaredClientLoopKindsNote fires only when an observation named a
// multiplexer nobody declared, i.e. client_host_loops is incomplete. The
// sibling of undeclaredProbeKindsNote and for the same reason: rows that do not
// add up must say so rather than be reconciled by a reader.
func undeclaredClientLoopKindsNote(n uint64) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d attached-client loop observation(s) named a multiplexer that is not in "+
		"allClientLoopKinds, so client_host_loops above is INCOMPLETE and something is wired wrong "+
		"(#1558).", n)
}

// probePlatformNote says out loud that these probes are macOS-only, so an
// all-zero table on another platform reads as "this build starts no children"
// rather than as a broken counter.
func probePlatformNote() string {
	if runtime.GOOS == "darwin" {
		return ""
	}
	return "Every probe listed here is a macOS bounded shellout. On " + runtime.GOOS +
		" the daemon reads the same process facts from /proc without starting a child, so these counters " +
		"are structurally zero — that is this platform having no such probe, not a probe that never ran."
}
