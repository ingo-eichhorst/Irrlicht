//go:build darwin

package processlifecycle

import (
	"context"
	"sync"
	"time"

	"irrlicht/core/domain/session"
)

// maxClientCandidates bounds how many attached clients are probed for a
// resolvable host. Each candidate costs an env read plus an ancestry walk, and
// attaching more than a handful of clients to one session is not a real
// workflow, so the cap keeps that work proportionate.
//
// Since #1529 it is a SANITY cap and no longer the de-facto time bound it had
// been: clientHostBudget bounds the loop by duration, so a machine slow enough
// for four candidates to matter now stops on the clock instead of on the count.
// The cap still poisons the answer when it truncates (see
// resolveClientHostIdentity), because "we declined to look at the rest" is the
// same non-answer whichever bound produced it.
const maxClientCandidates = 4

// resolveClientHostIdentity picks the host-window identity of the first
// candidate in pids that reports one. It is the shared "which window is this
// multiplexer session displayed in" loop: herdr feeds it the writers of the
// session's client log (resolveHerdrClientLauncher), and #1501's tmux path is
// queued to feed it `tmux list-clients -F '#{client_pid}'`.
//
// The second return is the same tri-state herdrClientPIDs draws one layer
// down: true means the answer is evidence, false means the candidates could
// not be read and the caller must not treat an absent host as a host that is
// gone.
//
// #1492 is the whole of that second return. "This candidate has no local GUI
// window" and "this candidate's identity could not be READ" arrive at the same
// place — an empty TermProgram and an empty HostBundleID — and only the first
// is evidence. The first is real and must stay an answer: an SSH client has a
// real tty and no local window, and reporting one anyway is the misroute #1348
// removed. The second is not: kitty sets no TERM_PROGRAM (upstream kitty
// #4793), so for a client attached from kitty the ancestry walk is the ONLY
// source of a host, and that walk is a `ps` chain under a 2s ceiling. On a
// loaded machine it times out, the candidate reports nothing, and answering
// "detached" makes AdoptHostIdentity clear TermProgram / HostBundleID /
// ITermSessionID / the kitty selectors from a session whose client is attached
// right now.
//
// So an unreadable candidate poisons the negative answer rather than
// contributing to it: "no attached client has a local window" is a claim about
// every candidate, and one that could not be read cannot be vouched for by the
// others. A candidate that DOES resolve still wins outright, because a found
// host is evidence regardless of what the rest of the list did.
//
// The maxClientCandidates truncation poisons it too, and for the same reason: a
// candidate dropped by the cap is one we declined to look at. It is a weaker
// case — herdrClientPIDs sorts newest-attach first, so the dropped candidates
// are the stale ones — but "every attached client was read" is exactly the
// claim the cap makes false, and answering it anyway is #1492 arriving through
// the cap instead of through a timeout.
//
// #1529's aggregate budget arrives at the SAME conclusion by a third route, and
// getting its polarity backwards would have made this fix cause the misroute
// #1348/#1492 removed. ctx carries one deadline shared by the lsof scan and
// every candidate behind it, and a candidate abandoned on it is a candidate we
// declined to look at — so it poisons readAll exactly as an unreadable one
// does, and the caller is told (nil, false) = "I could not look". Two ways in,
// both covered:
//
//   - A candidate ABANDONED before it starts: the check below is why the loop
//     tests the budget itself rather than relying on the children to inherit
//     it. An expired ctx still lets every remaining candidate run three
//     shellouts that fail instantly, and — worse for correctness than for cost —
//     an aggregate that is only ever inherited is one no caller can observe as
//     a bound.
//   - A candidate CUT SHORT mid-flight: its own shellouts die on the shared
//     deadline, hostIdentity reports complete=false, and the existing #1492
//     line below poisons on it with no new code. That composition is the whole
//     reason the tri-state needed no fourth state.
//
// A candidate that resolved a host BEFORE the budget ran out still wins
// outright, on the same grounds as an unreadable-siblings answer: a found host
// is evidence regardless of what the rest of the list did.
//
// Two residual false negatives survive, both of them "the walk reached a
// verdict" cases rather than aborts, so the bit above cannot express them:
// a candidate inside a tmux pane walks to the reparented tmux server and
// terminates honestly at PID 1 while a local window exists (that indirection is
// #1501, the tmux twin of #1350), and a chain deeper than maxAncestry is
// declared a miss on the same terms.
// Producers must feed it DISTINCT pids. maxClientCandidates is a bound on
// clients, and the truncation below poisons the answer, so a repeated pid both
// burns a slot and costs a second identical hostIdentity. herdr's producer
// dedups (sortedDistinctPIDs) because lsof emits a row per FD; a `tmux
// list-clients` producer is naturally distinct, but the obligation is stated
// here, next to the constant that depends on it, rather than only there.
//
// This wrapper is the loop paired with the PRODUCTION identity read, and it is
// the name the prose in this package's files refers to. Say plainly what it is
// today rather than let a reader infer: nothing in production calls it —
// resolveHerdrClientLauncher reaches the Via form so it can name both probes at
// one wiring — and its callers are the #1492 tests, which drive real PIDs
// through the real hostIdentity and would otherwise have to name that probe
// themselves. So the production probe is named twice, one line apart, which is
// a drift worth knowing about and too small to be worth a seam.
//
// It takes the multiplexer kind rather than naming one, because it is a
// forwarding wrapper and which indirection this is, is the caller's fact —
// hard-coding one here would make it a second call site claiming a kind, and
// the whole of #1558's keying is that exactly one site claims each.
func resolveClientHostIdentity(ctx context.Context, kind clientLoopKind, pids []int) (*session.Launcher, bool) {
	return resolveClientHostIdentityVia(ctx, kind, pids, hostIdentity)
}

// hostIdentityProbe is the per-candidate identity read
// resolveClientHostIdentityVia makes. Injected for the reason ttyProbe,
// kittyWindowProbe and resolveHostBundleIDVia's two probes are: no arrangement
// of live processes can be driven to consume a shared budget at a chosen
// candidate, and #1529's whole subject is what the loop does when it has.
//
// It returns a NON-NIL launcher, as hostIdentity does for every input: the loop
// reads fields off it before deciding anything, and a probe that returned nil
// would panic rather than report a non-answer. "Nothing was determined" is the
// second return, never a nil first.
type hostIdentityProbe func(ctx context.Context, pid int) (*session.Launcher, bool)

// resolveClientHostIdentityVia is resolveClientHostIdentity with the
// per-candidate identity read injected.
func resolveClientHostIdentityVia(ctx context.Context, kind clientLoopKind, pids []int, identify hostIdentityProbe) (*session.Launcher, bool) {
	readAll := len(pids) <= maxClientCandidates
	if !readAll {
		pids = pids[:maxClientCandidates]
	}
	// #1558: how many candidates THIS loop reached before the budget went, which
	// is what separates "the scan spent it all" from "the loop spent its own
	// share". The process-wide probed total cannot answer that — it sums over
	// every loop and, before this change, over both multiplexers as well.
	probedHere := 0
	for _, pid := range pids {
		if ctx.Err() != nil {
			// #1529: the aggregate budget is gone and candidates are left. They
			// are candidates we declined to look at, which is the cap's case
			// rather than the detach case — so poison and stop, exactly as a
			// truncation does. Checked HERE rather than left to the children:
			// an expired deadline reaches them anyway, but only this check
			// turns "every probe failed" into "we stopped looking", and only
			// this check makes the aggregate a bound a caller can observe.
			//
			// #1558/#1534: counted here because this branch is invisible
			// everywhere else. It produces the same (nil, false) a failed lsof
			// produces, so on a machine where the scan is chronically
			// slow-but-successful a herdr host would never resolve and nothing
			// would say so. ONE event per loop, not one per candidate left —
			// the break means the loop never learns how many those were.
			//
			// probedHere is what makes it #1558's figure rather than #1529's:
			// zero means nothing but the scan can have spent the budget, since
			// the scan is the only thing that ran between the WithTimeout and
			// this check. See clientLoopStarvationRule.
			observeClientCandidatesAbandoned(kind, probedHere)
			readAll = false
			break
		}
		probedHere++
		observeClientCandidateProbed(kind)
		host, complete := identify(ctx, pid)
		if host.HerdrPaneID != "" {
			// A candidate that is itself a multiplexer pane has no window of
			// its own — its host is one more indirection away. Don't recurse;
			// try the next candidate. Unlike the cap above, declining here does
			// NOT poison the answer: refusing to recurse is a standing policy
			// rather than a failed read, and treating it as "unknown" would mean
			// a nested setup's stale host could never be cleared at all.
			continue
		}
		if host.TermProgram == "" && host.HostBundleID == "" {
			readAll = readAll && complete
			continue
		}
		return host, true
	}
	return nil, readAll
}

// clientHostCacheTTL is short enough that attaching a client is picked up by
// the next session bound after it, and long enough to collapse one startup
// seed's worth of repeats into a single scan.
const clientHostCacheTTL = 5 * time.Second

type clientHostEntry struct {
	launcher *session.Launcher
	// probed carries the resolver's second return through the memo. It is what
	// makes caching a non-answer safe: without it a cached nil is
	// indistinguishable from a cached detach, and the next pane to read this
	// socket would be told its client is gone on the strength of a probe that
	// never ran — #1485's defect, re-entered through the cache.
	probed bool
	at     time.Time
}

// clientHostMemo is the per-socket memo in front of one attached-client
// resolver. #1544's rule decides its LIFETIME and it is the opposite end of
// that pairing from bundleIDMemo: who is attached to a multiplexer socket
// changes by the second — detach-here-reattach-there is the entire point of a
// persistent multiplexer — so this one carries a TTL and bundleIDMemo, whose
// subject is immutable, carries none.
//
// One type, two instances (below), because #1514's admission rule is subtle
// enough that a second hand-written copy is a second chance to get the
// non-answer semantics wrong — which is the defect this memo exists to avoid
// re-introducing, not a style preference. The instances are separate rather
// than one shared map because a herdr socket path and a tmux socket path are
// different namespaces that happen to share a key type, and one map would let
// a collision serve a herdr answer to a tmux pane.
type clientHostMemo struct {
	mu      sync.Mutex
	entries map[string]clientHostEntry
}

var (
	// herdrClientHosts memoizes herdr's lsof-based client scan (#1350/#1514).
	herdrClientHosts = &clientHostMemo{entries: map[string]clientHostEntry{}}
	// tmuxClientHosts memoizes tmux's `list-clients` scan (#1501).
	tmuxClientHosts = &clientHostMemo{entries: map[string]clientHostEntry{}}
)

// get reports what the last probe of socketPath determined. The entry rather
// than its fields, because launcher and probed are the same tri-state the
// resolver returns — a cached "nothing attached" is (nil, probed) while a
// cached non-answer is (nil, !probed), and two adjacent bools in a return list
// is the one shape a future call site can transpose silently. Collapsing those
// two states would be #1485.
//
// A hit deliberately does NOT restamp entry.at. Refreshing on read would let a
// socket busy enough to be read every sweep hold a stale entry — in particular
// a stale non-answer — indefinitely; leaving the stamp alone bounds any entry
// to one TTL from the probe that produced it, however often it is read.
func (m *clientHostMemo) get(socketPath string) (clientHostEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live(socketPath)
}

// live returns socketPath's entry when it has not expired, and drops it when it
// has — so sockets that stop being used don't accumulate. Callers hold m.mu.
//
// Split out so the expiry rule has exactly one spelling. Both readers need it
// and they need it with opposite polarity, which is precisely the pair that
// drifts.
func (m *clientHostMemo) live(socketPath string) (clientHostEntry, bool) {
	entry, ok := m.entries[socketPath]
	if !ok {
		return clientHostEntry{}, false
	}
	if time.Since(entry.at) > clientHostCacheTTL {
		delete(m.entries, socketPath)
		return clientHostEntry{}, false
	}
	return entry, true
}

// put records what a probe of socketPath determined. A non-answer never
// displaces a live answer.
//
// That guard is new with the memo and is the one hazard memoizing non-answers
// introduces: before #1514 a non-answer was never written, so it could not
// overwrite anything. Two goroutines can miss the memo for one socket and
// probe concurrently — refreshMultiplexerHosts reads outside assignMu, on the
// sweep goroutine, while PID discovery reaches captureLauncher/backfillLauncher
// on its own — and a non-answer is still by far the SLOWER outcome to produce:
// it is the one that can spend the whole clientHostBudget, where an answer
// stops at the first candidate that resolves.
// So the loser of that race is systematically the one carrying no
// information, and last-writer-wins would let it both erase a resolved host
// and restamp the entry fresh, extending the deferral by another full TTL.
//
// Keeping the incumbent cannot pin anything: its own at is left alone, so it
// still expires on the schedule the probe that produced it set. The reverse
// direction needs no guard — an answer displacing a non-answer is strictly
// more information, which is the whole point of re-probing.
func (m *clientHostMemo) put(socketPath string, l *session.Launcher, probed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !probed {
		if prev, live := m.live(socketPath); live && prev.probed {
			return
		}
	}
	m.entries[socketPath] = clientHostEntry{launcher: l, probed: probed, at: time.Now()}
}

// resolve answers from the memo or runs probe, recording whatever it
// determined. It is the shape every consumer of a client indirection goes
// through, so the memo cannot be bypassed by one producer and honoured by the
// other.
func (m *clientHostMemo) resolve(socketPath string, probe func(string) (*session.Launcher, bool)) (*session.Launcher, bool) {
	if socketPath == "" {
		return nil, false
	}
	if cached, hit := m.get(socketPath); hit {
		return cached.launcher, cached.probed
	}
	resolved, probed := probe(socketPath)
	m.put(socketPath, resolved, probed)
	return resolved, probed
}
