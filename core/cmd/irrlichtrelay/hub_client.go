package main

import (
	"encoding/json"
	"time"

	"github.com/gorilla/websocket"

	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// --- client side ---

func (h *hub) serveClient(conn *websocket.Conn, tokenID, workspace string) {
	cc := &clientConn{conn: conn, send: make(chan []byte, 64), done: make(chan struct{}), tokenID: tokenID, workspace: workspace}

	// Register before snapshotting so no daemon_status fired between the two
	// is missed: any daemon present at snapshot time is in the snapshot, any
	// connecting after registration arrives as a (possibly duplicate, but
	// idempotent) daemon_status.
	h.mu.Lock()
	h.clients[cc] = struct{}{}
	h.mu.Unlock()
	defer h.removeClient(cc)

	if data, err := json.Marshal(h.clientSnapshot(workspace)); err == nil {
		// Non-blocking, like every other send: the write pump that drains
		// cc.send only starts below, so a blocking send to a buffer already
		// filled by concurrent fan-out (between registration and here) would
		// hang the connection forever. Worst case the tooltip seeds from the
		// next daemon_status instead of this snapshot.
		select {
		case cc.send <- data:
		default:
		}
	}
	// Replay cached session state so a client that connected after a daemon
	// hydrates its list over the WebSocket alone — no cross-origin HTTP needed
	// for a remote relay source. History is not replayed (deferred); bars fill
	// in from live ticks.
	h.replaySessions(cc)

	go h.clientReadPump(cc)
	h.clientWritePump(cc)
}

// replaySessions enqueues the relay's cached sessions to one client as
// source-stamped session_updated pushes. Best-effort: frames beyond the send
// buffer are dropped (the same-origin HTTP cache and the next delta cover the
// gap), mirroring the slow-consumer policy.
func (h *hub) replaySessions(cc *clientConn) {
	type item struct {
		daemonID string
		state    *session.SessionState
	}
	h.mu.Lock()
	items := make([]item, 0)
	if ws := h.workspaces[cc.workspace]; ws != nil {
		for did, m := range ws.sessions {
			for _, s := range m {
				items = append(items, item{did, s})
			}
		}
	}
	h.mu.Unlock()

	for _, it := range items {
		data, err := json.Marshal(relay.Push{
			Type: relay.MsgPush, Source: it.daemonID, TS: time.Now().Unix(),
			Msg: outbound.PushMessage{Type: outbound.PushTypeUpdated, Session: it.state},
		})
		if err != nil {
			continue
		}
		select {
		case cc.send <- data:
		default:
		}
	}
}

func (h *hub) removeClient(cc *clientConn) {
	h.mu.Lock()
	delete(h.clients, cc)
	h.mu.Unlock()
}

func (h *hub) clientReadPump(cc *clientConn) {
	defer close(cc.done)
	cc.conn.SetReadDeadline(time.Now().Add(pongTimeout))
	cc.conn.SetPongHandler(func(string) error {
		cc.conn.SetReadDeadline(time.Now().Add(pongTimeout))
		return nil
	})
	// Read-and-discard: the relay accepts no inbound frame from a client
	// (#1875 retired the one that existed), so the read exists only to drive
	// the pong deadline and to notice the socket closing.
	for {
		if _, _, err := cc.conn.ReadMessage(); err != nil {
			return
		}
	}
}

func (h *hub) clientWritePump(cc *clientConn) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-cc.done:
			return
		case data := <-cc.send:
			// A client mostly receives, so its read pump rarely runs; check for a
			// mid-session revoke here (and on the ping tick) so a revoked client is
			// closed within one fan-out frame or ping interval.
			if h.closeIfRevoked(cc.conn, cc.tokenID) {
				return
			}
			cc.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := cc.conn.WriteMessage(websocket.TextMessage, data); err != nil {
				return
			}
		case <-ticker.C:
			if h.closeIfRevoked(cc.conn, cc.tokenID) {
				return
			}
			cc.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := cc.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
