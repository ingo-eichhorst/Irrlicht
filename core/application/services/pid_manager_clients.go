package services

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// pid_manager_clients.go ends a hosted root when the user closes the process
// they talk to it through (#2233). A codex root is bound to the shared
// app-server (#2077), so quitting the TUI ends no process the root is bound to,
// and the root stayed in the dashboard until the app-server released its rollout
// (45 to 60 s after the quit on codex 0.180.0, one run of 2026-12-23) and the
// release probe saw it (#2080).
//
// Which client a root belongs to is never asked of the host: codex exposes no
// mapping (see codex.LauncherPID). It is recorded when the root is bound
// (linkClient) and only from evidence that names one process; a root with no
// recorded client ends through endReleasedRoots, as before.

// SetClientPIDs installs the seam that lists an adapter's client processes in a
// directory. hooks maps adapter name → Process.ClientPIDs. Nil (the default,
// and what tests/demo mode leave) records no client. Needs SetSessionHosts,
// which says what a client is a client of. Called once at startup.
func (pm *PIDManager) SetClientPIDs(hooks map[string]agent.ClientPIDsFunc) {
	pm.clientPIDs = hooks
}

// clientMoveWindow is how long after a root was first seen a client's record for
// another root may be out of date. A client that starts a new session leaves its
// old one, and that one's record stays until endReleasedRoots ends it: codex's
// app-server unloads an idle thread 60 s after its last client left
// (thread_unload_delay in its source at rust-v0.162.1), and the release is seen
// after releaseStreakThreshold sweeps, at most 15 s apart (SweepDeadPIDs).
const clientMoveWindow = 2 * time.Minute

// linkClient records the client process of a root that is bound to its
// adapter's session host. offered is the PID of the one pre-session the root
// retired (OfferPreSessionPID), or 0. With no offer — in codex, `/new` in a
// client whose first session took its pre-session — the client is the only one
// in the root's cwd. With several there is no telling which, and none is
// recorded.
//
// The offer is a match by cwd, so it can name the wrong client: one that was
// opened and never used loses its pre-session to a root another client starts.
// mayHaveAnotherClient is what keeps that root when the unused client exits.
func (pm *PIDManager) linkClient(sessionID string, offered int) {
	root, ok := pm.hostedRoot(sessionID)
	if !ok {
		return
	}
	clients, err := pm.clientPIDs[root.adapter](root.cwd, root.pid)
	if err != nil {
		return
	}
	client := offered
	if client <= 0 {
		if len(clients) != 1 || pm.IsPIDAlive(pm.clientOf(sessionID)) {
			return
		}
		client = clients[0]
	}
	if !slices.Contains(clients, client) {
		return
	}
	pm.clientMu.Lock()
	pm.rootClients[sessionID] = client
	pm.clientMu.Unlock()
	if pm.pw == nil {
		return
	}
	// Under the pre-session's id, as the scanner's own watch has it: the
	// watcher keeps one id per PID, and HandleWatcherExit ends the session it
	// names when no session is bound to the PID — whatever its state.
	if err := pm.pw.Watch(client, fmt.Sprintf("proc-%d", client)); err != nil {
		pm.log.LogError(logComponentSessionDetector, sessionID,
			fmt.Sprintf("failed to watch client pid %d: %v", client, err))
	}
}

// hostedRootInfo is a hosted root's identity, copied under assignMu.
type hostedRootInfo struct {
	adapter, cwd, state string
	pid                 int
	firstSeen           time.Time
}

// hostedRoot returns sessionID's identity when it is a root bound to its
// adapter's session host, for an adapter that declares ClientPIDs and whose
// observe consent is granted (onSessionHost).
func (pm *PIDManager) hostedRoot(sessionID string) (hostedRootInfo, bool) {
	root, ok := pm.rootInfo(sessionID)
	if !ok || pm.clientPIDs[root.adapter] == nil {
		return root, false
	}
	return root, pm.onSessionHost(root.adapter, root.pid)
}

// rootInfo copies sessionID's identity under assignMu; ok is false when the
// session is gone or is a subagent.
func (pm *PIDManager) rootInfo(sessionID string) (hostedRootInfo, bool) {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	s, err := pm.repo.Load(sessionID)
	if err != nil || s == nil || s.ParentSessionID != "" {
		return hostedRootInfo{}, false
	}
	return hostedRootInfo{
		adapter: s.Adapter, cwd: s.CWD, state: s.State, pid: s.PID,
		firstSeen: time.Unix(s.FirstSeen, 0),
	}, true
}

// endRootsOfClient ends the roots recorded for client, which has just exited.
func (pm *PIDManager) endRootsOfClient(client int, reason string) {
	for id, c := range pm.rootClientsSnapshot() {
		if c == client {
			pm.endClientRoot(id, client, reason)
		}
	}
}

// endClientlessRoots is the liveness sweep's half: it ends the roots whose
// recorded client is gone and that endRootsOfClient did not end — a root that
// was working when its client exited, one whose other clients could not be
// listed then, and one whose client's exit reached no watcher. Returns true
// when it ended one.
func (pm *PIDManager) endClientlessRoots() bool {
	ended := false
	for id, client := range pm.rootClientsSnapshot() {
		if !pm.IsPIDAlive(client) && pm.endClientRoot(id, client, "liveness sweep") {
			ended = true
		}
	}
	return ended
}

// endClientRoot ends sessionID, whose recorded client has exited, as a process
// exit of that client.
//
// A working root is kept, with its record, so the sweep asks again: by codex's
// source the app-server goes on with a turn whose client is gone (read at
// rust-v0.162.1, not observed). In every other state nothing runs, and the
// client was the user's way to answer. If the user comes back to the session
// (`codex resume`), its next write creates the row again, as for any ended
// session. A root whose other clients could not be listed is kept the same way.
//
// A root that another client may be showing is left to endReleasedRoots, which
// has the host's own evidence: the host keeps a thread while a client is
// attached.
func (pm *PIDManager) endClientRoot(sessionID string, client int, reason string) bool {
	root, ok := pm.hostedRoot(sessionID)
	if ok && root.state == session.StateWorking {
		return false
	}
	another := false
	if ok {
		var err error
		if another, err = pm.mayHaveAnotherClient(sessionID, client, root); err != nil {
			return false
		}
	}
	// Taking the record is what makes one caller end the root when the exit
	// edge and the sweep both get here.
	if !pm.unlinkClient(sessionID) || !ok {
		return false
	}
	if another {
		pm.log.LogInfo(logComponentProcessExit, sessionID,
			fmt.Sprintf("client pid %d exited, but another %s client in %s may be showing the session — keeping it until its host releases it",
				client, root.adapter, root.cwd))
		return false
	}
	pm.HandleProcessExit(client, sessionID,
		fmt.Sprintf("client pid %d of a session hosted by pid %d exited — %s", client, root.pid, reason))
	return true
}

// mayHaveAnotherClient reports whether a live client in the root's cwd may be
// the one showing this root: it resumed the root, or it started it and the
// record names the wrong client. A client recorded for another session is busy
// with that one, once the record can be trusted (clientMoveWindow).
//
// Not seen: a client that runs in another directory, and one that is recorded
// for its own session and switched to this one. Such a root ends here although
// it is on screen, and is created again by its next write.
func (pm *PIDManager) mayHaveAnotherClient(sessionID string, exited int, root hostedRootInfo) (bool, error) {
	clients, err := pm.clientPIDs[root.adapter](root.cwd, root.pid)
	if err != nil {
		return false, err
	}
	busy := make(map[int]bool)
	if time.Since(root.firstSeen) > clientMoveWindow {
		for id, c := range pm.rootClientsSnapshot() {
			if _, ok := pm.rootInfo(id); ok && id != sessionID {
				busy[c] = true
			}
		}
	}
	return slices.ContainsFunc(clients, func(c int) bool { return c != exited && !busy[c] }), nil
}

func (pm *PIDManager) rootClientsSnapshot() map[string]int {
	pm.clientMu.Lock()
	defer pm.clientMu.Unlock()
	return maps.Clone(pm.rootClients)
}

// clientOf returns the client PID recorded for sessionID, or 0.
func (pm *PIDManager) clientOf(sessionID string) int {
	pm.clientMu.Lock()
	defer pm.clientMu.Unlock()
	return pm.rootClients[sessionID]
}

// unlinkClient drops sessionID's record and reports whether there was one.
func (pm *PIDManager) unlinkClient(sessionID string) bool {
	pm.clientMu.Lock()
	defer pm.clientMu.Unlock()
	_, had := pm.rootClients[sessionID]
	delete(pm.rootClients, sessionID)
	return had
}
