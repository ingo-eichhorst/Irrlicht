package services

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/domain/session"
)

// preSessionSweepGrace is how long a proc-* pre-session must exist before the
// periodic sweep is allowed to retire it via the adapter+CWD fallback. The
// PID-strict scanner check (HasRealSessionForPID, issue #113) deliberately
// keeps a freshly-opened process's pre-session alive even when an active
// session already exists in the same cwd (two claude instances in one dir).
// The periodic CWD fallback would kill such a legitimate pre-session on sight,
// so it waits out this grace window — long enough for normal transcript
// creation + PID binding to complete — before treating an unbound proc-* as a
// permanent ghost. The PID-match path needs no grace and is exempt, as is the
// hosted-root pairing (hostedPlaceholderVictims), whose own guards stand in for it.
const preSessionSweepGrace = 90 * time.Second

// presessionMatch reports the kind of real session that supersedes a proc-*
// pre-session. The two paths carry different safety properties, so the periodic
// sweep gates them differently (PID = always safe; CWD = grace-period guarded).
type presessionMatch int

const (
	matchNone presessionMatch = iota
	matchPID                  // a real session is PID-bound to the same process
	matchCWD                  // same adapter + cwd, but a different (or no) PID
)

// sweepSupersededPreSessions deletes proc-* pre-sessions once a matching
// real session exists. Match is by PID (preferred) or by adapter + CWD for
// adapters like Codex whose PID discovery may not have completed yet. This is
// the seed-time variant: it runs once during startup before the event loop and
// the SweepDeadPIDs goroutine begin, so it needs no grace period or locking.
// The periodic equivalent is sweepSupersededPreSessionsPeriodic.
func (pm *PIDManager) sweepSupersededPreSessions(states []*session.SessionState) {
	for _, proc := range states {
		if !strings.HasPrefix(proc.SessionID, "proc-") {
			continue
		}
		if s, _ := pm.repo.Load(proc.SessionID); s == nil {
			continue
		}
		if candidate, _ := findSupersedingSession(proc, states); candidate != nil {
			pm.removeSessionUntracked(logComponentSessionDetectorSeed, proc,
				fmt.Sprintf("pre-session superseded by %s — deleting", candidate.SessionID), candidate.SessionID)
		}
	}
}

// sweepSupersededPreSessionsPeriodic retires proc-* pre-sessions whose real
// session was PID-bound to a sibling process (issue #645). The seed-time sweep
// only runs once at startup, before the scanner's first poll mints the ghost;
// and the scanner's own live check (HasRealSessionForPID) is PID-strict, so a
// proc-A pre-session whose session bound to a distinct PID B is never retired.
//
// It reuses findSupersedingSession (the single matching policy) and gates the
// adapter+CWD fallback behind two #113 guards: the pre-session must be older
// than preSessionSweepGrace, and the superseding session's PID must be alive
// and distinct from the proc-* PID (the ghost signature — a real session
// running under a sibling process). The PID-match path is always safe and
// retires with no grace, mirroring the seed-time behaviour. A placeholder that
// a hosted root pairs with retires with no grace too (hostedPlaceholderVictims,
// #2082).
//
// Runs off the event loop (CheckPIDLiveness, on the SweepDeadPIDs ticker). It
// snapshots the session list and the proc-* identity fields under assignMu so
// its reads never race a concurrent discovery goroutine's assignPIDLocked
// write of state.PID (issue #628); the snapshot is then acted on without the
// lock held across delete callbacks. Deletion routes through onSessionDeleted
// (which records the proc-* id in deletedSessions) so the scanner — whose own
// PID-strict check would never mark this ghost superseded — cannot re-mint it.
func (pm *PIDManager) sweepSupersededPreSessionsPeriodic() {
	pm.assignMu.Lock()
	states, err := pm.repo.ListAll()
	if err != nil {
		pm.assignMu.Unlock()
		return
	}
	var victims []presessionVictim
	now := time.Now()
	for _, proc := range states {
		if !strings.HasPrefix(proc.SessionID, "proc-") {
			continue
		}
		candidate, kind := findSupersedingSession(proc, states)
		if kind == matchNone {
			continue
		}
		if kind == matchCWD && !preSessionCWDGuardPasses(proc, candidate, now) {
			continue
		}
		victims = append(victims, presessionVictim{state: proc, by: candidate.SessionID, reason: "PID-bound to a sibling"})
	}
	pm.assignMu.Unlock()

	// Both kinds come from the same snapshot, so one placeholder can be in
	// both lists; the reload below skips it the second time.
	victims = append(victims, pm.hostedPlaceholderVictims(states)...)
	for _, v := range victims {
		if s, _ := pm.repo.Load(v.state.SessionID); s == nil {
			continue
		}
		pm.removeSessionUntracked(logComponentSessionDetector, v.state,
			fmt.Sprintf("pre-session superseded by %s (%s) — deleting", v.by, v.reason), v.by)
	}
}

// presessionVictim is a proc-* placeholder the periodic sweep retires in
// favour of the real session by, for reason (logged).
type presessionVictim struct {
	state  *session.SessionState
	by     string
	reason string
}

// hostGroup holds one (adapter, cwd)'s hosted-root candidates and
// placeholders, and the adapter's session-host predicate.
type hostGroup struct {
	isHost       func([]string) bool
	roots        []*session.SessionState
	placeholders []*session.SessionState
}

// hostedPlaceholderVictims picks, for retirement without waiting out
// preSessionSweepGrace, the placeholder a hosted root's client left behind
// (#2082). A codex TUI's root binds to the app-server that hosts its thread
// (#2077), never to the TUI's own PID, so the PID-match path never retires the
// TUI's placeholder and the cwd fallback waits 90s.
//
// The rule, for an adapter that declares a session host
// (Process.SessionHostArgv) and a LauncherPID (see hostGroups for why) and
// whose observe consent is granted: within one
// cwd, each root whose bound PID's argv that predicate recognizes retires the
// oldest placeholder that was first seen before the root (or within
// hostedPlaceholderMintLag after it) and does not share its PID — one
// placeholder per root, ever, which hostClaims remembers across sweeps. So N
// placeholders and M such roots lose at most the M oldest, and a placeholder
// minted well after every root in its cwd (a TUI opened with no thread yet, or
// one re-minted at daemon start beside a seeded root) keeps the grace path.
// Which TUI a root came from is not known (#2083); the oldest is a stand-in.
//
// hostClaims covers this sweep only. When a root is born, the session
// detector's cleanupPreSessionsForProject retires every same-cwd placeholder
// and records no claim, so such a root can still pair with a placeholder
// minted within the lag after it.
//
// states is the sweep's snapshot. The argv reads run outside assignMu.
func (pm *PIDManager) hostedPlaceholderVictims(states []*session.SessionState) []presessionVictim {
	if pm.hostReadArgv == nil || len(pm.sessionHosts) == 0 {
		return nil
	}
	groups := pm.hostGroups(states)
	pm.hostClaimMu.Lock()
	defer pm.hostClaimMu.Unlock()
	claims := make(map[string]bool)
	var victims []presessionVictim
	for _, g := range groups {
		for _, root := range g.roots {
			if pm.hostClaims[root.SessionID] {
				claims[root.SessionID] = true
			}
		}
		victims = append(victims, pm.pairHostedRoots(g, claims)...)
	}
	pm.hostClaims = claims
	return victims
}

// hostGroups groups states by (adapter, cwd) for the adapters that declare a
// session host and a LauncherPID and whose observe consent is granted:
// placeholders, and the roots that could have been hosted — top-level, with a
// transcript and a PID.
//
// The LauncherPID is what says a hosted root has a client process of its own
// — the process whose placeholder the pairing retires — as boundToSessionHost
// reads it too. Codex declares one. Opencode does not (#2107): a 2.x client's
// session binds to the client, whose own PID retires its placeholder, and a
// root bound to the service has no client at all, so pairing it would retire
// the placeholder of an unrelated client in the same directory.
func (pm *PIDManager) hostGroups(states []*session.SessionState) map[[2]string]*hostGroup {
	groups := make(map[[2]string]*hostGroup)
	for _, s := range states {
		if s.CWD == "" || !pm.pairsHostedRoots(s.Adapter) {
			continue
		}
		if !pm.observeAllowed(s.Adapter) {
			continue
		}
		placeholder := strings.HasPrefix(s.SessionID, "proc-")
		if !placeholder && (s.ParentSessionID != "" || s.TranscriptPath == "" || s.PID <= 0) {
			continue
		}
		key := [2]string{s.Adapter, s.CWD}
		g := groups[key]
		if g == nil {
			g = &hostGroup{isHost: pm.sessionHosts[s.Adapter]}
			groups[key] = g
		}
		if placeholder {
			g.placeholders = append(g.placeholders, s)
		} else {
			g.roots = append(g.roots, s)
		}
	}
	return groups
}

// pairsHostedRoots reports whether adapter's roots take part in the hosted
// pairing: it declares a session host and a LauncherPID (see hostGroups).
func (pm *PIDManager) pairsHostedRoots(adapter string) bool {
	return pm.sessionHosts[adapter] != nil && pm.launcherPIDs[adapter] != nil
}

// hostedPlaceholderMintLag is how much later than a root its client's
// placeholder may be first seen and still be paired with it. The process
// scanner polls every 1s, backing off to 5s while its PID set is stable
// (defaultInterval and backoffInterval in processlifecycle/scanner.go), so a
// TUI launched with a prompt can have its root before its placeholder is
// minted; FirstSeen is whole seconds, so one more second covers the rounding.
// A TUI opened within this lag after another TUI's root in the same cwd can
// lose its pre-thread row early.
const hostedPlaceholderMintLag = 6 * time.Second

// pairHostedRoots pairs g's unclaimed hosted roots, oldest first, each with the
// oldest unpaired placeholder first seen no later than hostedPlaceholderMintLag
// after it and not on its own PID, and records each pairing in claims.
func (pm *PIDManager) pairHostedRoots(g *hostGroup, claims map[string]bool) []presessionVictim {
	if len(g.placeholders) == 0 {
		return nil
	}
	byFirstSeen := func(a, b *session.SessionState) int {
		if c := cmp.Compare(a.FirstSeen, b.FirstSeen); c != 0 {
			return c
		}
		return strings.Compare(a.SessionID, b.SessionID)
	}
	slices.SortFunc(g.roots, byFirstSeen)
	slices.SortFunc(g.placeholders, byFirstSeen)
	paired := make([]bool, len(g.placeholders))
	mintLag := int64(hostedPlaceholderMintLag / time.Second)
	var victims []presessionVictim
	for _, root := range g.roots {
		if claims[root.SessionID] || !g.isHost(pm.hostReadArgv(root.PID)) {
			continue
		}
		for i, p := range g.placeholders {
			if paired[i] || p.FirstSeen > root.FirstSeen+mintLag || p.PID == root.PID {
				continue
			}
			paired[i] = true
			claims[root.SessionID] = true
			victims = append(victims, presessionVictim{state: p, by: root.SessionID, reason: "bound to its adapter's session host"})
			break
		}
	}
	return victims
}

// preSessionCWDGuardPasses implements the #113 guard for the matchCWD path: a
// freshly-opened process in a directory that already has an active session
// must keep its pre-session, so retirement is only allowed once the
// pre-session has existed past preSessionSweepGrace AND the superseding
// session is bound to a live PID distinct from proc's own — the ghost
// signature (a real session running under a sibling process), as opposed to
// a legitimate sibling whose own PID discovery just hasn't completed yet.
func preSessionCWDGuardPasses(proc, candidate *session.SessionState, now time.Time) bool {
	if now.Sub(time.Unix(proc.FirstSeen, 0)) < preSessionSweepGrace {
		return false
	}
	if candidate.PID <= 0 || candidate.PID == proc.PID {
		return false
	}
	return syscall.Kill(candidate.PID, 0) != syscall.ESRCH
}

// findSupersedingSession returns the first real (non-proc) session that
// supersedes proc, plus the kind of match. PID match takes precedence over the
// adapter+CWD fallback (the fallback covers adapters like Codex whose PID
// discovery may not have completed yet). Returns (nil, matchNone) when nothing
// matches. This is the canonical superseding-match policy — both the seed-time
// and periodic sweeps delegate here so the predicate can't drift.
func findSupersedingSession(proc *session.SessionState, states []*session.SessionState) (*session.SessionState, presessionMatch) {
	var cwdMatch *session.SessionState
	for _, candidate := range states {
		if strings.HasPrefix(candidate.SessionID, "proc-") || candidate.TranscriptPath == "" {
			continue
		}
		if proc.PID > 0 && proc.PID == candidate.PID {
			return candidate, matchPID
		}
		if cwdMatch == nil && proc.CWD != "" && proc.Adapter == candidate.Adapter && proc.CWD == candidate.CWD {
			cwdMatch = candidate
		}
	}
	if cwdMatch != nil {
		return cwdMatch, matchCWD
	}
	return nil, matchNone
}
