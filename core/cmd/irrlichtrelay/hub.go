package main

import (
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

const (
	helloTimeout = 10 * time.Second
	pingInterval = 30 * time.Second
	pongTimeout  = 45 * time.Second
	writeTimeout = 10 * time.Second

	// rejectLogInterval throttles rejection logging (logReject) so a connection
	// flood can't itself become a log flood.
	rejectLogInterval = time.Second
)

// hub is the relay's in-memory core: it tracks connected daemons, caches the
// latest session state per (workspace, daemon_id, session_id) and the per-
// daemon adapter registry, and fans daemon push frames out to the clients in
// the matching workspace. Single node, no auth, no persistence — everything
// here is lost on restart and rebuilt from each daemon's reconnect
// daemon_snapshot.
type hub struct {
	mu      sync.Mutex
	clients map[*clientConn]struct{}
	// workspaces partitions all cached state by tenant. A connection's
	// workspace is server-derived from its bearer token (never client-supplied),
	// so a daemon in one workspace can neither read nor overwrite another's slot
	// even if it claims a colliding daemon_id. "" is the default workspace used
	// by no-auth relays and by tokens issued without an explicit workspace.
	workspaces map[string]*workspaceState
	upgrader   websocket.Upgrader

	// auth is nil when the relay runs with --auth off (trusted-LAN default):
	// every hello is accepted. When set, both daemon and client hellos must
	// carry a valid bearer token, and a token revoked mid-session closes the
	// peer with relay.CloseRevoked on its next frame.
	auth *authStore

	limits        limits
	totalConns    int            // live connections across all peers
	ipConns       map[string]int // remote IP → live connections
	lastRejectLog time.Time      // throttle for logReject

	// observer is the push transition observer's view of the hub's event
	// flow (nil = no observer, zero behavior change). Set once via
	// setPushHook before serving, never after. A hook may run while the hub
	// holds h.mu, so implementations must never block.
	observer pushHook

	// usage keeps the daemons' cost logs for GET /api/v1/history (#2385). It
	// has a lock of its own.
	usage *usageStore

	// daemonTimeout is how long a daemon may be silent before it counts as gone.
	daemonTimeout time.Duration
}

// pushHook is called at the hub's three observation seams: every
// client-bound session frame, and each daemon link coming up or (fully)
// going down. Implementations map and enqueue only — see pushObserver.
type pushHook interface {
	observePush(workspace string, msg outbound.PushMessage)
	observeDaemonConnected(workspace, daemonID, label string)
	observeDaemonDisconnected(workspace, daemonID, label string)
}

// setPushHook attaches the observer. Called before the hub serves its first
// connection, so the field needs no lock.
func (h *hub) setPushHook(hook pushHook) { h.observer = hook }

// workspaceState holds one tenant's view: the daemons connected under that
// workspace's tokens, their cached sessions, and their adapter registries. It
// mirrors the hub's pre-multi-tenant per-daemon maps, one set per workspace.
type workspaceState struct {
	daemons  map[string]*daemonState                     // daemon_id → liveness
	sessions map[string]map[string]*session.SessionState // daemon_id → session_id → state
	agents   map[string][]relay.AgentInfo                // daemon_id → adapter registry
}

func newWorkspaceState() *workspaceState {
	return &workspaceState{
		daemons:  make(map[string]*daemonState),
		sessions: make(map[string]map[string]*session.SessionState),
		agents:   make(map[string][]relay.AgentInfo),
	}
}

// daemonState tracks one daemon's connection liveness. conns counts live
// connections so a flapping reconnect (new connects before old read-error
// surfaces) doesn't prematurely mark the daemon disconnected.
type daemonState struct {
	label string
	since int64
	conns int
}

// clientConn is a connected client. send buffers outbound frames; done is
// closed by the read pump when the socket drops so the write pump exits
// promptly instead of waiting for the next ping tick.
type clientConn struct {
	conn      *websocket.Conn
	send      chan []byte
	done      chan struct{}
	tokenID   string // bearer-token id (empty on a no-auth relay); watched for revoke
	workspace string // tenant scope from the bearer token (server-derived)
}

// newHub builds a no-auth hub with an empty origin allowlist and the given
// connection limits (the loopback default and the shape the tests use).
func newHub(lim limits) *hub { return newHubWithAuth(nil, nil, lim) }

// newHubWithAuth builds a hub with optional bearer-token auth, an optional
// browser-Origin allowlist, and connection limits. A nil auth accepts every
// hello; an empty allowlist accepts loopback origins only (see originChecker).
func newHubWithAuth(auth *authStore, allowedOrigins []string, lim limits) *hub {
	return &hub{
		clients:    make(map[*clientConn]struct{}),
		workspaces: make(map[string]*workspaceState),
		auth:       auth,
		limits:     lim,
		ipConns:    make(map[string]int),
		upgrader:   websocket.Upgrader{CheckOrigin: originChecker(allowedOrigins)},
		usage:      newUsageStore(defaultUsageLimits()),

		daemonTimeout: pongTimeout,
	}
}

// wsLocked returns the workspace's state, creating it on first use. The caller
// must hold h.mu.
func (h *hub) wsLocked(workspace string) *workspaceState {
	ws := h.workspaces[workspace]
	if ws == nil {
		ws = newWorkspaceState()
		h.workspaces[workspace] = ws
	}
	return ws
}
