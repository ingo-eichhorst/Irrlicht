package main

import (
	"encoding/json"
	"log"
	"time"

	"github.com/gorilla/websocket"

	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// --- daemon side ---

func (h *hub) serveDaemon(conn *websocket.Conn, hello relay.Hello, tokenID, workspace string) {
	if hello.DaemonID == "" {
		log.Printf("relay: refusing daemon hello with empty daemon_id")
		return // untracked, undedupable — refuse
	}
	id, label := hello.DaemonID, hello.DaemonLabel

	// Relax the strict client-frame cap: the daemon_snapshot read below scales
	// with the daemon's session count and must not be clamped by maxMsgBytes.
	conn.SetReadLimit(maxDaemonMsgBytes)

	conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err := conn.WriteJSON(relay.HelloAck{Type: relay.MsgHelloAck, AcceptedVersion: relay.ProtocolVersion, UsageLog: true}); err != nil {
		return
	}

	// Before the clients hear of the daemon: one may ask for the history at once.
	link := h.usage.connect(workspace, tokenID, hello)
	h.daemonConnected(workspace, id, label)
	defer h.daemonDisconnected(workspace, id)
	defer h.usage.disconnect(link)

	done := make(chan struct{})
	defer close(done)
	go h.daemonWritePump(conn, done, tokenID)

	conn.SetReadDeadline(time.Now().Add(h.daemonTimeout))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(h.daemonTimeout))
		return nil
	})
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		// A frame is a sign of life like a pong. On a slow line the pong waits
		// behind the usage log in the daemon's send buffer.
		conn.SetReadDeadline(time.Now().Add(h.daemonTimeout))
		if h.closeIfRevoked(conn, tokenID) {
			return
		}
		h.handleDaemonFrame(workspace, id, link, data)
	}
}

func (h *hub) handleDaemonFrame(workspace, daemonID string, link *usageLink, data []byte) {
	switch relay.FrameType(data) {
	case relay.MsgDaemonSnapshot:
		var ds relay.DaemonSnapshot
		if json.Unmarshal(data, &ds) == nil {
			h.applyDaemonSnapshot(workspace, daemonID, ds)
		}
	case relay.MsgPush:
		var p relay.Push
		if json.Unmarshal(data, &p) == nil {
			h.applyPush(workspace, daemonID, p)
		}
	case relay.MsgUsageLog:
		var u relay.UsageLog
		err := json.Unmarshal(data, &u)
		h.usage.take(link, u, err)
	}
}

// applyDaemonSnapshot replaces the daemon's cached sessions with the snapshot
// and reconciles clients: a session_updated for each session present and a
// session_deleted for each that vanished since the prior snapshot. This lets a
// client that connected before the daemon (or before a reconnect) converge
// live, without depending on an HTTP re-poll.
func (h *hub) applyDaemonSnapshot(workspace, daemonID string, ds relay.DaemonSnapshot) {
	newMap := make(map[string]*session.SessionState, len(ds.Sessions))
	for _, s := range ds.Sessions {
		if s != nil && s.SessionID != "" {
			newMap[s.SessionID] = s
		}
	}

	h.mu.Lock()
	ws := h.wsLocked(workspace)
	old := ws.sessions[daemonID]
	ws.sessions[daemonID] = newMap
	ws.agents[daemonID] = ds.Agents
	h.mu.Unlock()

	for _, s := range newMap {
		h.fanoutPush(workspace, daemonID, outbound.PushMessage{Type: outbound.PushTypeUpdated, Session: s})
	}
	for sid, s := range old {
		if _, ok := newMap[sid]; !ok {
			h.fanoutPush(workspace, daemonID, outbound.PushMessage{Type: outbound.PushTypeDeleted, Session: s})
		}
	}
}

// applyPush updates the session cache for session_* frames (so /api/v1/sessions
// reflects live state) and fans every frame out to clients. History frames
// carry no Session and are forwarded but not cached — history re-hydration of
// late-joining clients is deferred to a later phase.
func (h *hub) applyPush(workspace, daemonID string, p relay.Push) {
	msg := p.Msg
	if msg.Session != nil && msg.Session.SessionID != "" {
		sid := msg.Session.SessionID
		h.mu.Lock()
		ws := h.wsLocked(workspace)
		m := ws.sessions[daemonID]
		if m == nil {
			m = make(map[string]*session.SessionState)
			ws.sessions[daemonID] = m
		}
		if msg.Type == outbound.PushTypeDeleted {
			delete(m, sid)
		} else {
			m[sid] = msg.Session
		}
		h.mu.Unlock()
	}
	h.fanoutPush(workspace, daemonID, msg)
}

func (h *hub) daemonConnected(workspace, id, label string) {
	now := time.Now().Unix()
	h.mu.Lock()
	ws := h.wsLocked(workspace)
	d := ws.daemons[id]
	if d == nil {
		d = &daemonState{label: label, since: now}
		ws.daemons[id] = d
	} else {
		d.label = label
		if d.conns == 0 {
			d.since = now
		}
	}
	d.conns++
	h.mu.Unlock()
	if h.observer != nil {
		h.observer.observeDaemonConnected(workspace, id, label)
	}
	h.broadcastDaemonStatus(workspace, id, label, relay.StatusConnected, now)
}

func (h *hub) daemonDisconnected(workspace, id string) {
	now := time.Now().Unix()
	h.mu.Lock()
	ws := h.workspaces[workspace]
	if ws == nil {
		h.mu.Unlock()
		return
	}
	d := ws.daemons[id]
	if d == nil {
		h.mu.Unlock()
		return
	}
	d.conns--
	label := d.label
	if d.conns > 0 {
		h.mu.Unlock()
		return // another live connection for this daemon remains
	}
	delete(ws.daemons, id)
	delete(ws.sessions, id)
	delete(ws.agents, id)
	// Drop the tenant's container once its last daemon leaves so a churn of
	// short-lived workspaces doesn't grow the map unbounded; it is recreated
	// lazily on the next daemon hello. daemons is the authoritative lifecycle
	// key — every sessions/agents entry is keyed by a connected daemon's id and
	// deleted above — so an empty daemons map means the container is empty. A
	// client still connected to this workspace keeps receiving live frames via
	// fanout (which filters by the client's own workspace, independent of this
	// map).
	if len(ws.daemons) == 0 {
		delete(h.workspaces, workspace)
	}
	h.mu.Unlock()

	// Announce the disconnect and let clients decide how to present the now-
	// orphaned rows (#540 "fade, don't delete"): the relay no longer fans out a
	// session_deleted per session, so a flapping link doesn't yank rows out from
	// under a client. macOS fades them and restores on reconnect; the web
	// dashboard drops them. The cache is still evicted, so /api/v1/sessions and
	// any late-joining client reflect only live daemons, and a reconnect
	// reconciles via a fresh daemon_snapshot.
	if h.observer != nil {
		h.observer.observeDaemonDisconnected(workspace, id, label)
	}
	h.broadcastDaemonStatus(workspace, id, label, relay.StatusDisconnected, now)
}

// daemonWritePump is the daemon connection's sole writer (gorilla allows one).
// Since #1875 retired the routed control frame, the relay has nothing to say to
// a daemon, so the pump only pings to keep an idle link alive — and re-checks
// revocation on each tick, which is the half that was never about control.
func (h *hub) daemonWritePump(conn *websocket.Conn, done <-chan struct{}, tokenID string) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			// An idle daemon sends no frames, so the read loop's per-frame revoke
			// check never fires. Re-check here each tick (this is the sole writer)
			// so a revoked but quiet daemon is closed within one ping interval
			// rather than lingering.
			if h.closeIfRevoked(conn, tokenID) {
				return
			}
			conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
