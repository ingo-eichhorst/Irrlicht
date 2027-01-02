// panelabelsweep.go gives sessions the labels another program put on the herdr
// pane they run in (#2373), while the user's permission for that is granted.
package services

import (
	"context"
	"maps"
	"path/filepath"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// PaneLabelSweepInterval is how often the labels are read, and so about how long
// a session goes without a label that was just set.
//
// This is a sweep of its own because the liveness sweep has no room for it: two
// of its steps may take 2 seconds each and it ticks every 5
// (TestClientHostReadFitsTheLivenessSweepTick), and a herdr that hangs takes
// another 2.
const PaneLabelSweepInterval = 5 * time.Second

const logComponentPaneLabels = "pane-labels"

// SessionRefWriter is the detector's SetSessionRefs.
type SessionRefWriter interface {
	SetSessionRefs(sessionID, source string, refs session.Refs, closeOld bool)
}

// PaneTokensReader returns the tokens of every pane of the herdr server on
// socketPath by pane id, or false when the server did not answer.
type PaneTokensReader func(ctx context.Context, socketPath string) (map[string]map[string]string, bool)

// PaneLabelSweeperDeps wires a PaneLabelSweeper.
type PaneLabelSweeperDeps struct {
	Sessions sessionLister
	Writer   SessionRefWriter
	Read     PaneTokensReader
	Granted  func() bool
	Prefixes session.RefPrefixes
	Log      outbound.Logger
}

// PaneLabelSweeper reconciles the refs of every session with its pane. Each tick
// asks a herdr server once, however many sessions it holds.
type PaneLabelSweeper struct {
	deps PaneLabelSweeperDeps
	// read holds the sessions whose pane has been read before. silent holds the
	// servers whose last request went unanswered, so that is logged once. Both
	// are touched only from the sweep goroutine.
	read   map[string]bool
	silent map[string]bool
}

// NewPaneLabelSweeper builds a sweeper; Run starts it.
func NewPaneLabelSweeper(deps PaneLabelSweeperDeps) *PaneLabelSweeper {
	return &PaneLabelSweeper{deps: deps, read: map[string]bool{}, silent: map[string]bool{}}
}

// Run sweeps at once and then every PaneLabelSweepInterval until ctx is done.
func (s *PaneLabelSweeper) Run(ctx context.Context) {
	ticker := time.NewTicker(PaneLabelSweepInterval)
	defer ticker.Stop()
	for {
		s.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce is one tick.
func (s *PaneLabelSweeper) RunOnce(ctx context.Context) {
	sessions, err := s.deps.Sessions.ListAll()
	if err != nil {
		return
	}
	view := paneLabelView{byID: make(map[string]*session.SessionState, len(sessions)), prefixes: s.deps.Prefixes}
	for _, st := range sessions {
		view.byID[st.SessionID] = st
	}
	if len(s.deps.Prefixes) > 0 && s.deps.Granted() {
		view.servers = s.readServers(ctx, sessions)
	}
	read := make(map[string]bool, len(s.read))
	for _, st := range sessions {
		labels, fresh := view.labelsOf(st)
		if !maps.Equal(labels, st.Refs.OfSource(session.RefSourceHerdrPaneToken)) {
			s.deps.Writer.SetSessionRefs(st.SessionID, session.RefSourceHerdrPaneToken, labels, s.read[st.SessionID] || len(st.Refs) > 0)
		}
		read[st.SessionID] = fresh || s.read[st.SessionID]
	}
	s.read = read
}

// readServers reads every herdr server one of sessions runs on. One that did not
// answer has no panes in the result. All of it ends with the tick.
func (s *PaneLabelSweeper) readServers(ctx context.Context, sessions []*session.SessionState) map[string]map[string]map[string]string {
	ctx, cancel := context.WithTimeout(ctx, PaneLabelSweepInterval)
	defer cancel()
	servers := map[string]map[string]map[string]string{}
	for _, st := range sessions {
		at, ok := herdrPaneOf(st)
		if _, asked := servers[at.socket]; !ok || asked {
			continue
		}
		panes, answered := s.deps.Read(ctx, at.socket)
		servers[at.socket] = panes
		if !answered && !s.silent[at.socket] && ctx.Err() == nil {
			s.deps.Log.LogError(logComponentPaneLabels, "", "a herdr server did not list its panes; the sessions on it keep their labels: "+at.socket)
		}
		s.silent[at.socket] = !answered
	}
	return servers
}

// paneLabelView is what one tick knows. servers is nil while the reading is not
// allowed or switched off.
type paneLabelView struct {
	byID     map[string]*session.SessionState
	servers  map[string]map[string]map[string]string
	prefixes session.RefPrefixes
}

// labelsOf returns the labels st should have from a pane, and whether that pane
// was read just now. A subagent has those of its parent, and keeps them when the
// parent is gone. A session whose pane was not read keeps its own.
func (v paneLabelView) labelsOf(st *session.SessionState) (labels session.Refs, fresh bool) {
	top := st
	for range v.byID { // as long as the chain of parents can be
		parent := v.byID[top.ParentSessionID]
		if parent == nil {
			break
		}
		top = parent
	}
	if v.servers == nil {
		return nil, false
	}
	known := top.Refs.OfSource(session.RefSourceHerdrPaneToken)
	if top.ParentSessionID != "" {
		// Its pane may belong to another session by now.
		return known, false
	}
	at, ok := herdrPaneOf(top)
	if !ok {
		if top.Launcher == nil {
			return known, false
		}
		// Known to run elsewhere, for example resumed by hand in another
		// terminal: what it does there is not the pane owner's.
		return nil, true
	}
	tokens, listed := v.servers[at.socket][at.pane]
	if !listed {
		return known, false
	}
	return v.prefixes.RefsFrom(session.RefSourceHerdrPaneToken, tokens), true
}

// herdrPane is one pane of one herdr server. A pane id alone names a pane on
// every server.
type herdrPane struct {
	socket, pane string
}

func herdrPaneOf(st *session.SessionState) (herdrPane, bool) {
	l := st.Launcher
	if l == nil || l.HerdrPaneID == "" || l.HerdrSocketPath == "" {
		return herdrPane{}, false
	}
	return herdrPane{socket: filepath.Clean(l.HerdrSocketPath), pane: l.HerdrPaneID}, true
}
