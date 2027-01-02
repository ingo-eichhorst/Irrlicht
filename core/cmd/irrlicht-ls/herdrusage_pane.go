package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"irrlicht/core/domain/session"
)

// paneRequest is the pane a usage document answers for: herdr's pane id and,
// when herdr passed one, the socket of the herdr server that pane is on.
type paneRequest struct {
	paneID     string
	socketPath string
}

// childrenIndex maps each parent session id to its child sessions.
func childrenIndex(all []*session.SessionState) map[string][]*session.SessionState {
	childrenOf := make(map[string][]*session.SessionState)
	for _, s := range all {
		if s.ParentSessionID != "" {
			childrenOf[s.ParentSessionID] = append(childrenOf[s.ParentSessionID], s)
		}
	}
	return childrenOf
}

// sessionsOfPane returns the root sessions that run in the pane or, only when
// none does, those that ended there.
func sessionsOfPane(all []*session.SessionState, finished []session.FinishedSession, pane paneRequest) (running, ended []*session.SessionState, err error) {
	matched, err := sessionsInPane(all, pane)
	if err != nil {
		return nil, nil, err
	}
	// The order matters: Factory picks "the first session whose adapter is X"
	// (SessionUsage::session_for_adapter).
	if running = session.PaneRoots(matched); len(running) > 0 {
		return running, nil, nil
	}
	ended, err = sessionsInPane(endedStates(finished), pane)
	return nil, ended, err
}

// sessionsInPane returns the sessions whose launcher names the pane. Pane ids
// repeat across herdr servers (each server has its own w1:p1), so with a
// socket path the match also requires the session's socket; without one, a
// pane id seen on more than one socket is refused rather than guessed.
func sessionsInPane(all []*session.SessionState, pane paneRequest) ([]*session.SessionState, error) {
	want := cleanSocket(pane.socketPath)
	var matched []*session.SessionState
	sockets := map[string]bool{}
	for _, s := range all {
		have, ok := pane.launched(s)
		if !ok {
			continue
		}
		if have != "" {
			sockets[have] = true
		}
		matched = append(matched, s)
	}
	if want == "" && len(sockets) > 1 {
		return nil, ambiguousPane(pane.paneID, sockets)
	}
	return matched, nil
}

// launched reports whether s's launcher names the requested pane — and, when
// the request names a herdr socket, that socket — and returns the socket the
// launcher names.
func (p paneRequest) launched(s *session.SessionState) (string, bool) {
	l := s.Launcher
	if l == nil || l.HerdrPaneID != p.paneID {
		return "", false
	}
	want := cleanSocket(p.socketPath)
	have := cleanSocket(l.HerdrSocketPath)
	if want != "" && have != want {
		return "", false
	}
	return have, true
}

// ambiguousPane is the refusal for a pane id that sessions on more than one
// herdr server use.
func ambiguousPane(paneID string, sockets map[string]bool) error {
	names := make([]string, 0, len(sockets))
	for s := range sockets {
		names = append(names, s)
	}
	sort.Strings(names)
	return fmt.Errorf("ambiguous pane %s: sessions on %d herdr servers use that pane id (%s); "+
		"set HERDR_SOCKET_PATH to choose one", paneID, len(names), strings.Join(names, ", "))
}

func cleanSocket(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// descendants returns every session below root, depth first, each once.
func descendants(root *session.SessionState, childrenOf map[string][]*session.SessionState) []*session.SessionState {
	var out []*session.SessionState
	seen := map[string]bool{root.SessionID: true}
	var walk func(id string)
	walk = func(id string) {
		kids := append([]*session.SessionState(nil), childrenOf[id]...)
		sort.SliceStable(kids, func(i, j int) bool {
			if kids[i].FirstSeen != kids[j].FirstSeen {
				return kids[i].FirstSeen < kids[j].FirstSeen
			}
			return kids[i].SessionID < kids[j].SessionID
		})
		for _, k := range kids {
			if seen[k.SessionID] {
				continue
			}
			seen[k.SessionID] = true
			out = append(out, k)
			walk(k.SessionID)
		}
	}
	walk(root.SessionID)
	return out
}
