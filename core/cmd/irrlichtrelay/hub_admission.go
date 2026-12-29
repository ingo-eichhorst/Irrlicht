package main

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"irrlicht/core/adapters/outbound/httputil"
	"irrlicht/core/adapters/outbound/relay"
)

// limits bounds resource use on an exposed listener: maxMsgBytes caps a single
// inbound WebSocket frame (memory-exhaustion guard), maxConns the total live
// connections, and maxConnsPerIP the live connections from one remote IP. A
// non-positive value disables that cap.
type limits struct {
	maxMsgBytes   int64
	maxConns      int
	maxConnsPerIP int
}

// defaultLimits are the built-in caps used when no flag/env overrides them.
func defaultLimits() limits {
	return limits{maxMsgBytes: 1 << 20, maxConns: 256, maxConnsPerIP: 32}
}

// maxDaemonMsgBytes caps a frame on the trusted daemon path, which the strict
// maxMsgBytes (a client-frame guard) must not constrain: a daemon's
// daemon_snapshot is one JSON frame whose size scales with its live session
// count, so the small client cap would put a busy daemon into an unrecoverable
// "snapshot too big → close → reconnect → resend" loop. This bound is large
// enough for any realistic snapshot yet still finite, since the v0 daemon hello
// is unauthenticated — an attacker that sends a daemon hello must not unlock an
// unbounded read.
const maxDaemonMsgBytes = 32 << 20

// originChecker gates the WS upgrade by the request Origin. An empty allowlist
// admits loopback origins on any port, so a dashboard the daemon serves on
// localhost:7837 can stream from a relay on :7839. A non-empty allowlist
// admits only listed hosts; requests without an Origin header (native daemons,
// curl — non-browser peers) are always allowed since browsers always send one
// and auth still gates them.
func originChecker(allowed []string) func(*http.Request) bool {
	if len(allowed) == 0 {
		return func(r *http.Request) bool {
			origin := r.Header.Get("Origin")
			return origin == "" || httputil.IsLoopbackOrigin(origin)
		}
	}
	set := make(map[string]bool, len(allowed))
	for _, o := range allowed {
		set[strings.ToLower(strings.TrimSpace(o))] = true
	}
	return func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		u, err := url.Parse(origin)
		if err != nil {
			return false
		}
		return set[strings.ToLower(u.Host)]
	}
}

// ServeWS upgrades the connection, reads the opening hello, and dispatches to
// the daemon or client path by role. A peer that doesn't announce a daemon
// hello is treated as a client (lenient), so a stock dashboard still streams.
func (h *hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	// Cap a single inbound frame before any read so an oversized payload is
	// closed by gorilla (code 1009) instead of buffered unbounded. This strict
	// cap governs the pre-dispatch hello read and the client read pump; the
	// trusted daemon path raises it in serveDaemon (see maxDaemonMsgBytes).
	if h.limits.maxMsgBytes > 0 {
		conn.SetReadLimit(h.limits.maxMsgBytes)
	}

	// Enforce connection caps before the hello read. A WebSocket close frame
	// requires a completed handshake, so we upgrade first, then close over-cap
	// peers cleanly with code 1013 (try-again-later) and a diagnostic reason.
	ip := remoteIP(r)
	if reason, ok := h.acquire(ip); !ok {
		closeWith(conn, websocket.CloseTryAgainLater, reason)
		h.logReject(ip, reason)
		return
	}
	defer h.release(ip)

	conn.SetReadDeadline(time.Now().Add(helloTimeout))
	_, data, err := conn.ReadMessage()
	conn.SetReadDeadline(time.Time{}) // clear; per-path deadlines take over
	if err != nil {
		return
	}
	var hello relay.Hello
	if err := json.Unmarshal(data, &hello); err != nil {
		// Lenient: a peer with an unparseable opening frame is still served as
		// a client (a daemon always sends a well-formed hello), but log it so a
		// daemon misconfiguration isn't silently indistinguishable from a stock
		// dashboard.
		log.Printf("relay: opening frame is not a valid hello (%v); treating peer as a client", err)
	}

	// Bearer-token gate (both roles). On a no-auth relay h.auth is nil and the
	// token is ignored. Otherwise the hello.token must hash to a known token;
	// an empty/invalid token closes the socket with relay.CloseRevoked.
	tokenID := ""
	workspace := ""
	if h.auth != nil {
		id, ws, ok := h.auth.validate(hello.Token)
		if !ok {
			h.auth.refusals.refused(ip, "WebSocket hello", hello.Token != "", time.Now())
			closeWith(conn, relay.CloseRevoked, "unauthorized")
			return
		}
		tokenID = id
		workspace = ws
	}

	if hello.Type == relay.MsgHello && hello.Role == relay.RoleDaemon {
		h.serveDaemon(conn, hello, tokenID, workspace)
		return
	}
	h.serveClient(conn, tokenID, workspace)
}

// closeWith sends a WebSocket close frame with the given code and reason, then
// lets the deferred conn.Close() tear down the socket. Best-effort.
func closeWith(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(code, reason),
		time.Now().Add(writeTimeout),
	)
}

// revoked reports whether an authenticated connection's token has since been
// revoked. Always false on a no-auth relay or an unauthenticated (token-less)
// connection.
func (h *hub) revoked(tokenID string) bool {
	return h.auth != nil && tokenID != "" && !h.auth.valid(tokenID)
}

// closeIfRevoked closes conn with CloseRevoked and returns true when tokenID has
// been revoked, so each read/write loop can guard with a single line and the
// check+close+return triplet lives in one place.
func (h *hub) closeIfRevoked(conn *websocket.Conn, tokenID string) bool {
	if h.revoked(tokenID) {
		closeWith(conn, relay.CloseRevoked, "token revoked")
		return true
	}
	return false
}

// acquire reserves a connection slot for ip, enforcing the total and per-IP
// caps. It returns (reason, false) without reserving when a cap is hit, so the
// caller closes the connection; otherwise (",", true) and the caller must
// release(ip) on exit.
func (h *hub) acquire(ip string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.limits.maxConns > 0 && h.totalConns >= h.limits.maxConns {
		return "relay at capacity", false
	}
	if h.limits.maxConnsPerIP > 0 && h.ipConns[ip] >= h.limits.maxConnsPerIP {
		return "per-IP connection limit reached", false
	}
	h.totalConns++
	h.ipConns[ip]++
	return "", true
}

// release frees the slot reserved by a matching acquire.
func (h *hub) release(ip string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.totalConns > 0 {
		h.totalConns--
	}
	if n := h.ipConns[ip]; n <= 1 {
		delete(h.ipConns, ip)
	} else {
		h.ipConns[ip] = n - 1
	}
}

// logReject logs a rejection, over a cap or for an unknown host name, at most
// once per rejectLogInterval so a connection flood doesn't become a log flood.
func (h *hub) logReject(ip, reason string) {
	now := time.Now()
	h.mu.Lock()
	throttled := now.Sub(h.lastRejectLog) < rejectLogInterval
	if !throttled {
		h.lastRejectLog = now
	}
	h.mu.Unlock()
	if !throttled {
		log.Printf("relay: rejected connection from %s: %s", ip, reason)
	}
}

// remoteIP extracts the host portion of the request's remote address. v1 trusts
// no proxy headers (X-Forwarded-For), so this is the direct peer address.
func remoteIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
