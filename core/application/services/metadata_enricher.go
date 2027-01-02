// metadataEnricher resolves git metadata and computes transcript metrics for
// sessions. It consolidates all CWD/branch/project resolution and metrics
// computation that was previously spread across SessionDetector event handlers.
package services

import (
	"path/filepath"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// metadataEnricher enriches session state with git metadata and transcript
// metrics. It holds references to GitResolver and MetricsCollector, which were
// previously fields on SessionDetector.
type metadataEnricher struct {
	git     outbound.GitResolver
	metrics outbound.MetricsCollector
	// binder, when set, stamps the account a session's quota snapshot is
	// confirmed against (#2095). It runs AFTER every ComputeMetrics because
	// the metrics adapter rebuilds the snapshot without the ref on each pass.
	binder *AccountBinder
	// rollsSegments reports whether an adapter's transcript rolls into new
	// segments (#2187). Nil means none does.
	rollsSegments func(adapter string) bool
	// numbersOnly drops the text of sessions in the folders the user listed
	// (#2372). Nil when none is listed.
	numbersOnly *NumbersOnlyGate
	// access keeps what the tool calls of each pass touched (#2375).
	access *AccessRecorder
}

// baseNameOf is the non-git project-name fallback: the directory's own name,
// or "" for the degenerate roots that are not a name. It mirrors the tail of
// the git adapter's GetProjectName, which is the only other place this
// fallback is spelled.
func baseNameOf(dir string) string {
	if dir == "" {
		return ""
	}
	name := filepath.Base(dir)
	if name == "." || name == "/" {
		return ""
	}
	return name
}

// adoptIfAnswered writes v into *dst only when the git probe that produced it
// actually RAN, and reports whether it did.
//
// Every git read on this enricher's paths returns ("", false) when git could
// not be run at all (outbound.GitResolver, #1543), and that empty string is
// not evidence: assigning it clears a branch or project name the session
// already resolved, which is #1485's shape one adapter over. Declining also
// leaves backfillOne's retry open — see the note there, which is the half of
// this that made a transient failure PERMANENT.
func adoptIfAnswered(dst *string, v string, answered bool) bool {
	if !answered {
		return false
	}
	*dst = v
	return true
}

// newMetadataEnricher creates a metadataEnricher with the given dependencies.
func newMetadataEnricher(git outbound.GitResolver, metrics outbound.MetricsCollector) *metadataEnricher {
	return &metadataEnricher{git: git, metrics: metrics}
}

// CaptureYieldOnReady records the session's HEAD commit and an initial yield
// verdict at the moment it transitions to ready (#373). A git-tracked CWD is
// presumed productive — it shipped a commit — until the yield sweep proves
// otherwise; a non-git CWD is permanently unknown. It never clobbers a session
// already marked reverted, and re-captures HEAD on each ready transition so the
// latest shipped commit wins.
func (e *metadataEnricher) CaptureYieldOnReady(state *session.SessionState) {
	if state == nil || state.YieldState == session.YieldReverted {
		return
	}
	head, answered := e.git.GetHeadCommit(noGitBudget(), state.CWD)
	if !answered {
		// A git that could not be run must not overwrite a verdict already
		// reached — that is #1543's polarity, and it is why an existing
		// productive/reverted state is left alone here.
		//
		// But leaving state.YieldState EMPTY is not neutral, and #1551's QA
		// (B2) is where that surfaced: aggregateYieldBySession skips every
		// session with YieldState == "" outright, so the session's spend
		// vanishes from the yield chart rather than landing in the unknown
		// bucket — where main put it, since main read "" from a failed
		// GetHeadCommit and wrote YieldUnknown. Unknown is not a false claim
		// here; it is the honest bucket for "we cannot attribute this", which
		// is exactly what a non-answer means.
		//
		// This is reachable and not hypothetical: a cleaned-up worktree is a
		// PERMANENT non-answer for GetHeadCommit (cmd.Dir fails at chdir before
		// exec, so there is no exit status at all), so "the next ready
		// transition re-asks" — which the first draft of this comment relied on
		// — is true only for transient failures.
		if state.YieldState == "" {
			state.YieldState = session.YieldUnknown
		}
		return
	}
	if head == "" {
		state.YieldState = session.YieldUnknown
		return
	}
	state.HeadCommit = head
	state.YieldState = session.YieldProductive
}

// PruneMetrics releases per-session metrics state when a session ends.
func (e *metadataEnricher) PruneMetrics(transcriptPath string) {
	if e.metrics == nil || transcriptPath == "" {
		return
	}
	e.metrics.PruneEntry(transcriptPath)
}

// EnrichNewSession resolves git metadata and computes initial metrics for a
// newly created session. It prefers CWD from the event (set by process
// scanner), falling back to transcript inspection for file-based sessions.
func (e *metadataEnricher) EnrichNewSession(state *session.SessionState, ev agent.Event) {
	defer e.binder.Stamp(state)
	// Resolve git metadata.
	if ev.CWD != "" {
		state.CWD = ev.CWD
		e.adoptGitMetadata(state, ev.CWD)
	} else if ev.TranscriptPath != "" {
		if cwd := e.git.GetCWDFromTranscript(ev.TranscriptPath); cwd != "" {
			state.CWD = cwd
			e.adoptGitMetadata(state, cwd)
		} else if b := e.git.GetBranchFromTranscript(ev.TranscriptPath); b != "" {
			state.GitBranch = b
		}
	}

	// Compute initial metrics (no-op for pre-sessions with no transcript).
	// state.Adapter is already populated by the caller in onNewSession
	// before this enricher runs.
	var metricsCWD string
	if m, _ := e.metrics.ComputeMetrics(ev.TranscriptPath, state.Adapter); m != nil {
		state.Metrics = m
		metricsCWD = m.LastCWD
		// Some adapters (Gemini CLI) record the cwd only in the transcript
		// body — not in a field GetCWDFromTranscript can read, the encoded
		// path, or a sidecar — so the parser is the only source and surfaces
		// it as metrics.LastCWD. Use it here (mirroring RefreshOnActivity) so
		// PID discovery has a cwd at creation instead of never binding on a
		// short session that produces no further activity. Only fills a gap;
		// an already-resolved cwd above wins.
		if state.CWD == "" && m.LastCWD != "" {
			state.CWD = m.LastCWD
			e.adoptGitMetadata(state, m.LastCWD)
		}
	}
	e.finishPass(state, ev.TranscriptPath, metricsCWD)
}

// finishPass ends every pass that read a transcript. Whether the session is
// numbers-only is settled first, because that decides what may be recorded of
// the pass.
func (e *metadataEnricher) finishPass(state *session.SessionState, transcriptPath, alsoIn string) {
	e.dropCoveredText(state, transcriptPath, alsoIn)
	e.access.Observe(state)
}

// finishLastPass is finishPass for the last look at a transcript whose session is
// being removed: nothing may write its ledger any more.
func (e *metadataEnricher) finishLastPass(state *session.SessionState) {
	e.numbersOnly.Apply(state, "")
	e.access.Observe(state)
}

// dropCoveredText follows every pass that read a transcript or learned a
// directory: it asks whether the session is numbers-only now and, if so, takes
// the text out again before the caller saves or broadcasts the session. The
// ledger of the same pass is told the answer too. alsoIn is a directory the
// transcript names that is not state.CWD, or "".
func (e *metadataEnricher) dropCoveredText(state *session.SessionState, transcriptPath, alsoIn string) {
	if e.numbersOnly == nil {
		return
	}
	covered := e.numbersOnly.Apply(state, alsoIn)
	if k, ok := e.metrics.(outbound.LedgerTextKeeper); ok {
		k.KeepLedgerText(transcriptPath, !covered)
	}
}

// adoptGitMetadata fills branch and project name from cwd, leaving either
// untouched when git could not be run for it. Leaving them empty is what keeps
// backfillOne willing to try again later.
//
// Two git calls, and deliberately no aggregate deadline over the pair — see
// noGitBudget, which carries the argument for every enricher path.
func (e *metadataEnricher) adoptGitMetadata(state *session.SessionState, cwd string) {
	branch, branchAnswered := e.git.GetBranch(noGitBudget(), cwd)
	adoptIfAnswered(&state.GitBranch, branch, branchAnswered)
	name, nameAnswered := e.git.GetProjectName(noGitBudget(), cwd)
	adoptIfAnswered(&state.ProjectName, name, nameAnswered)
}

// merge folds a fresh reading into the session's metrics. A rolled segment has
// a reader of its own that starts out knowing nothing, so until it has read an
// event the session keeps what it knows of the turn that ended before it.
func (e *metadataEnricher) merge(state *session.SessionState, m *session.SessionMetrics) {
	before := state.Metrics
	state.Metrics = session.MergeMetrics(m, before)
	if e.rollsSegments != nil && e.rollsSegments(state.Adapter) {
		state.Metrics.KeepFinishedTurn(before)
	}
}

// RefreshOnActivity refreshes CWD/branch/project from the latest transcript
// content and recomputes metrics. A single transcript read serves both metrics
// and CWD extraction, eliminating the redundant 32KB read that
// GetCWDFromTranscript would perform.
//
// Up to three git calls, and deliberately no aggregate deadline over them —
// see noGitBudget.
func (e *metadataEnricher) RefreshOnActivity(state *session.SessionState, transcriptPath string) {
	defer e.binder.Stamp(state)
	// Refresh metrics first — the tailer now extracts LastCWD during parsing,
	// so we get CWD for free without a separate file read.
	var metricsCWD string
	if m, _ := e.metrics.ComputeMetrics(transcriptPath, state.Adapter); m != nil {
		metricsCWD = m.LastCWD
		e.merge(state, m)
	}

	// Update CWD from metrics (preferred) or fallback to dedicated read.
	cwd := metricsCWD
	if cwd == "" && transcriptPath != "" {
		cwd = e.git.GetCWDFromTranscript(transcriptPath)
	}
	if cwd != "" && cwd != state.CWD {
		state.CWD = cwd
		branch, branchAnswered := e.git.GetBranch(noGitBudget(), cwd)
		// The session has MOVED, so what is held describes the OLD directory
		// and #1485's "never overwrite what you already hold" does not protect
		// it. Reporting another repo's branch is a false claim where an empty
		// one is only a missing one, so the branch is dropped — which is also
		// exactly what main did here (`state.GitBranch = e.git.GetBranch(cwd)`
		// stored "" on failure), so this is not a behaviour change.
		//
		// state.CWD still advances: it comes from the transcript, not from
		// git, so it is not the thing that went unread, and PID discovery
		// needs it.
		if !branchAnswered {
			state.GitBranch = ""
		} else {
			state.GitBranch = branch
		}
		// Only update ProjectName when the new CWD is inside a git repo.
		// For non-git directories, keep the original project name set at
		// session creation to avoid subdirectory names overriding it.
		// However, if ProjectName was never set (initial enrichment failed
		// because the transcript was too new), use the full fallback chain.
		// ProjectName is deliberately NOT dropped on a non-answer, and it is
		// the one field where that asymmetry with GitBranch above is correct
		// rather than an oversight (#1551 QA, B1).
		//
		// Blanking it is destructive in a way blanking a branch is not: an
		// empty ProjectName is bucketed as literally "unknown" by
		// aggregateYieldBySession and is invisible to DORA, whose
		// resolveDoraProjectRoot filters on `st.ProjectName != project`. So a
		// git that merely failed to run costs the session its yield spend and
		// its DORA membership.
		//
		// It is also what main did — `else if state.ProjectName == ""` is
		// false for an already-named session, so main kept it — and it is what
		// #1543's own polarity requires: a non-answer leaves what we already
		// hold alone. The repair path is real but BOUNDED and idle-only
		// (retryIdleProjectResolution, capped by
		// maxIdleProjectResolveAttempts), so it cannot be relied on to undo a
		// blanking; that is why nothing here claims a sweep will fix it.
		gitRoot, rootAnswered := e.git.GetGitRoot(noGitBudget(), cwd)
		switch {
		case !rootAnswered:
			// Leave ProjectName exactly as it is.
		case gitRoot != "":
			state.ProjectName = filepath.Base(gitRoot)
		case state.ProjectName == "":
			// The basename is inlined rather than asked of GetProjectName,
			// which would spend a SECOND bounded shellout to learn what this
			// arm already knows: it is reachable only when the root probe
			// answered and reported no repo, and GetProjectName's first act is
			// to re-run exactly that probe. On main the empty root was
			// ambiguous (error or not-a-repo) so re-asking was at least
			// arguable; #1543 removed the ambiguity, which is what makes the
			// second call provably dead rather than merely redundant.
			state.ProjectName = baseNameOf(cwd)
		}
	}
	e.finishPass(state, transcriptPath, "")
}

// RefreshMetrics recomputes metrics from the transcript without touching
// CWD/branch/project. Used during startup re-evaluation of persisted states.
func (e *metadataEnricher) RefreshMetrics(state *session.SessionState) {
	defer e.binder.Stamp(state)
	if state.TranscriptPath == "" {
		return
	}
	if m, _ := e.metrics.ComputeMetrics(state.TranscriptPath, state.Adapter); m != nil {
		e.merge(state, m)
	}
	e.finishPass(state, state.TranscriptPath, "")
}

// BackfillMetadata fills in missing ProjectName, CWD, and GitBranch for
// sessions saved before these fields were populated. Returns the list of
// states that were updated (caller is responsible for persisting and
// broadcasting).
func (e *metadataEnricher) BackfillMetadata(states []*session.SessionState) []*session.SessionState {
	var changed []*session.SessionState
	for _, state := range states {
		if e.backfillOne(state) {
			changed = append(changed, state)
		}
	}
	return changed
}

// backfillOne fills in state's missing CWD, ProjectName, and GitBranch in
// place (state.ProjectName already set means it was fully backfilled before,
// so it's left untouched). Returns true when any field was updated.
func (e *metadataEnricher) backfillOne(state *session.SessionState) bool {
	if state.ProjectName != "" {
		return false
	}
	updated := false
	if state.CWD == "" && state.TranscriptPath != "" {
		if cwd := e.git.GetCWDFromTranscript(state.TranscriptPath); cwd != "" {
			state.CWD = cwd
			updated = true
			wasCovered := state.NumbersOnly != ""
			e.dropCoveredText(state, state.TranscriptPath, "")
			if wasCovered && state.NumbersOnly == "" {
				e.RefreshMetrics(state) // the text may be shown now, and was dropped
			}
		}
	}
	if state.CWD == "" {
		return updated
	}
	// updated is set only when git ANSWERED, and that is load-bearing rather
	// than tidy. This function returns early above when ProjectName is already
	// set, so a run that stored a value from a git which never ran would not be
	// revisited here: one transient failure at first enrichment left a session
	// with no project and no branch (#1543).
	//
	// What re-asks is NOT a sweep — there is no periodic backfill, and saying
	// so precisely matters because the first draft of this comment claimed one
	// (#1551 QA, B1). BackfillMetadata runs once, from seedBackfillMetadata at
	// daemon start. The only other caller is retryIdleProjectResolution, which
	// fires for an IDLE session whose ProjectName is still empty and is capped
	// at maxIdleProjectResolveAttempts. So declining to store keeps that
	// bounded retry open; it does not promise the value will eventually
	// arrive.
	if state.ProjectName == "" {
		name, answered := e.git.GetProjectName(noGitBudget(), state.CWD)
		updated = adoptIfAnswered(&state.ProjectName, name, answered) || updated
	}
	if state.GitBranch == "" {
		branch, answered := e.git.GetBranch(noGitBudget(), state.CWD)
		updated = adoptIfAnswered(&state.GitBranch, branch, answered) || updated
	}
	return updated
}
