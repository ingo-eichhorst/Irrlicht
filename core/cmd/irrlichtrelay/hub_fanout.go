package main

import (
	"encoding/json"
	"time"

	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// --- fan-out + snapshots ---

func (h *hub) fanoutPush(workspace, daemonID string, msg outbound.PushMessage) {
	if h.observer != nil {
		h.observer.observePush(workspace, msg)
	}
	data, err := json.Marshal(relay.Push{Type: relay.MsgPush, Source: daemonID, TS: time.Now().Unix(), Msg: msg})
	if err != nil {
		return
	}
	h.fanout(workspace, data)
}

func (h *hub) broadcastDaemonStatus(workspace, id, label, status string, since int64) {
	data, err := json.Marshal(relay.DaemonStatus{
		Type: relay.MsgDaemonStatus, DaemonID: id, DaemonLabel: label, Status: status, Since: since,
	})
	if err != nil {
		return
	}
	h.fanout(workspace, data)
}

// fanout delivers one frame to every client in workspace, dropping it for any
// client whose buffer is full (mirrors the daemon push service's slow-consumer
// policy). Scoping by workspace is the isolation boundary: a daemon's frames
// never reach a client outside its tenant.
func (h *hub) fanout(workspace string, data []byte) {
	h.mu.Lock()
	targets := make([]*clientConn, 0, len(h.clients))
	for cc := range h.clients {
		if cc.workspace == workspace {
			targets = append(targets, cc)
		}
	}
	h.mu.Unlock()
	for _, cc := range targets {
		select {
		case cc.send <- data:
		default: // slow client — drop
		}
	}
}

func (h *hub) clientSnapshot(workspace string) relay.Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	daemons := make([]relay.DaemonInfo, 0)
	if ws := h.workspaces[workspace]; ws != nil {
		for id, d := range ws.daemons {
			daemons = append(daemons, relay.DaemonInfo{DaemonID: id, DaemonLabel: d.label, Status: relay.StatusConnected})
		}
	}
	return relay.Snapshot{Type: relay.MsgSnapshot, Daemons: daemons}
}

// buildSessions flattens one workspace's per-daemon caches into a list for the
// HTTP /api/v1/sessions handler. The workspace is the caller's token scope, so
// the response carries only that tenant's sessions.
func (h *hub) buildSessions(workspace string) []*session.SessionState {
	h.mu.Lock()
	defer h.mu.Unlock()
	var all []*session.SessionState
	if ws := h.workspaces[workspace]; ws != nil {
		for _, m := range ws.sessions {
			for _, s := range m {
				all = append(all, s)
			}
		}
	}
	return all
}

// buildAgents returns the union of one workspace's daemon adapter registries,
// deduped by adapter name (frontends key off Name). Always non-nil so the JSON
// is [].
func (h *hub) buildAgents(workspace string) []relay.AgentInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := make(map[string]bool)
	out := []relay.AgentInfo{}
	if ws := h.workspaces[workspace]; ws != nil {
		for _, infos := range ws.agents {
			for _, a := range infos {
				if seen[a.Name] {
					continue
				}
				seen[a.Name] = true
				out = append(out, a)
			}
		}
	}
	return out
}
