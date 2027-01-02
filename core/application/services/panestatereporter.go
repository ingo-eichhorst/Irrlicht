// panestatereporter.go shows what irrlicht knows about a session on the herdr
// pane it runs in (#2373), while the user's permission for that is granted.
package services

import (
	"context"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

const (
	// PaneStateTTL is how long a token stays on a pane that is no longer
	// renewed, so a daemon that died leaves nothing that looks current.
	PaneStateTTL = 60 * time.Second
	// paneStateRenewal is the age at which a report is sent again. Two may fail
	// before a token ends.
	paneStateRenewal = 20 * time.Second
	// paneStateInterval is the pause between two looks at the sessions, and so
	// the least time between two reports to one pane.
	paneStateInterval = time.Second
	// paneStateReportLimit bounds one report, and the removal of all of them
	// when the daemon stops.
	paneStateReportLimit = time.Second
)

const logComponentPaneState = "pane-state"

// PaneTokensWriter puts tokens on a pane for ttl; an empty value removes one.
type PaneTokensWriter func(ctx context.Context, socketPath, paneID string, tokens map[string]string, ttl time.Duration) error

// PaneStateReporterDeps wires a PaneStateReporter.
type PaneStateReporterDeps struct {
	Sessions sessionLister
	// FinishedSubagents tells of subagents that are already gone; nil knows of
	// none.
	FinishedSubagents outbound.FinishedSubagentStore
	Push              outbound.PushBroadcaster
	Write             PaneTokensWriter
	Granted           func() bool
	Log               outbound.Logger
	Now               func() time.Time
}

// PaneStateReporter keeps the irr_* tokens of every pane that holds a session
// current. It sends a report when one of them changes and every paneStateRenewal,
// each with all seven tokens: herdr lets every token end for itself.
type PaneStateReporter struct {
	deps PaneStateReporterDeps
	// changed is set when a session may have changed since the last look.
	changed atomic.Bool

	mu      sync.Mutex
	origins map[string]stateOrigin // by session id

	// on is the permission at the last look and panes what was reported. Both
	// are touched only from the goroutine of Run.
	on    bool
	panes map[herdrPane]*paneReport
}

// paneReport is the last report to one pane.
type paneReport struct {
	tokens map[string]string
	at     time.Time
	failed bool
}

// NewPaneStateReporter builds a reporter; Run starts it.
func NewPaneStateReporter(deps PaneStateReporterDeps) *PaneStateReporter {
	return &PaneStateReporter{deps: deps, origins: map[string]stateOrigin{}, panes: map[herdrPane]*paneReport{}}
}

// ObserveTransition is a TransitionObserver. It keeps what the stored session
// does not say: since when it is in its state, and by which rule.
func (r *PaneStateReporter) ObserveTransition(sessionID, state, rule string, at time.Time) {
	r.mu.Lock()
	if state == "" {
		delete(r.origins, sessionID)
	} else {
		r.origins[sessionID] = stateOrigin{state: state, rule: rule, at: at}
	}
	r.mu.Unlock()
	r.changed.Store(true)
}

// Run reports until ctx is done, and then removes irrlicht's tokens from every
// pane before it returns. That takes at most paneStateReportLimit, after a report
// that may still be under way and has the same limit.
func (r *PaneStateReporter) Run(ctx context.Context) {
	go r.watch(ctx, r.deps.Push.Subscribe())
	for {
		r.RunOnce(ctx)
		select {
		case <-ctx.Done():
			r.removeAll(context.WithoutCancel(ctx))
			return
		case <-time.After(paneStateInterval):
		}
	}
}

// watch notes that a session changed. It takes every message at once, because
// the channel drops what does not fit. It never unsubscribes: ctx ends with the
// daemon, and to unsubscribe closes a channel that a broadcast may be sending on.
func (r *PaneStateReporter) watch(ctx context.Context, messages <-chan outbound.PushMessage) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-messages:
			switch msg.Type {
			case outbound.PushTypeCreated, outbound.PushTypeUpdated, outbound.PushTypeDeleted:
				r.changed.Store(true)
			}
		}
	}
}

// RunOnce is one look.
func (r *PaneStateReporter) RunOnce(ctx context.Context) {
	if !r.deps.Granted() {
		r.removeAll(ctx)
		r.on = false
		return
	}
	now := r.deps.Now()
	changed := r.changed.Swap(false) || !r.on
	r.on = true
	if !changed && !r.renewalDue(now) {
		return
	}
	want, err := r.wanted(now)
	if err != nil {
		r.changed.Store(true)
		return
	}
	silent := map[string]bool{}
	for pane := range r.panes {
		if _, still := want[pane]; !still {
			_ = r.send(ctx, pane, noPaneTokens(), silent)
			delete(r.panes, pane)
		}
	}
	for pane, tokens := range want {
		last := r.panes[pane]
		// A pane that refused is left alone until the renewal, whatever changes.
		if last != nil && now.Sub(last.at) < paneStateRenewal && (last.failed || maps.Equal(last.tokens, tokens)) {
			continue
		}
		err := r.send(ctx, pane, tokens, silent)
		if err != nil && ctx.Err() == nil && (last == nil || !last.failed) {
			r.deps.Log.LogError(logComponentPaneState, "", "no state on herdr pane "+pane.pane+" of "+pane.socket+": "+err.Error())
		}
		r.panes[pane] = &paneReport{tokens: tokens, at: now, failed: err != nil}
	}
}

func (r *PaneStateReporter) renewalDue(now time.Time) bool {
	for _, last := range r.panes {
		if now.Sub(last.at) >= paneStateRenewal {
			return true
		}
	}
	return false
}

// send writes one report. silent holds the servers that did not answer during
// this look, so that one that hangs costs its time once and not once per pane.
func (r *PaneStateReporter) send(ctx context.Context, pane herdrPane, tokens map[string]string, silent map[string]bool) error {
	if silent[pane.socket] {
		return context.DeadlineExceeded
	}
	ctx, cancel := context.WithTimeout(ctx, paneStateReportLimit)
	defer cancel()
	err := r.deps.Write(ctx, pane.socket, pane.pane, tokens, PaneStateTTL)
	silent[pane.socket] = ctx.Err() != nil
	return err
}

// removeAll takes irrlicht's tokens off every pane that has them. One that cannot
// be reached loses them by itself within PaneStateTTL.
func (r *PaneStateReporter) removeAll(ctx context.Context) {
	var wg sync.WaitGroup
	for pane := range r.panes {
		// At once, and each with a memory of its own, so that a server that hangs
		// keeps no other from being asked.
		wg.Go(func() { _ = r.send(ctx, pane, noPaneTokens(), map[string]bool{}) })
	}
	wg.Wait()
	clear(r.panes)
}

// wanted returns the tokens of every pane that holds a session: those of the
// session `usage` lists first for that pane.
func (r *PaneStateReporter) wanted(now time.Time) (map[herdrPane]map[string]string, error) {
	sessions, err := r.deps.Sessions.ListAll()
	if err != nil {
		return nil, err
	}

	inPane := map[herdrPane][]*session.SessionState{}
	parents := map[string]bool{}
	for _, st := range sessions {
		parents[st.ParentSessionID] = true
		if pane, ok := herdrPaneOf(st); ok {
			inPane[pane] = append(inPane[pane], st)
		}
	}
	if r.deps.FinishedSubagents != nil {
		for _, sub := range r.deps.FinishedSubagents.List() {
			parents[sub.ParentSessionID] = true
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	want := make(map[herdrPane]map[string]string, len(inPane))
	for pane, matched := range inPane {
		roots := session.PaneRoots(matched)
		if len(roots) == 0 {
			continue // each the parent of the other: nothing says which is the root
		}
		st := roots[0]
		excludes := st.Metrics != nil && st.Metrics.UsageCoverage != nil && st.Metrics.UsageCoverage.ExcludesSubagents
		want[pane] = paneStateTokens(st, r.origins[st.SessionID], parents[st.SessionID] && !excludes, now)
	}
	return want, nil
}
