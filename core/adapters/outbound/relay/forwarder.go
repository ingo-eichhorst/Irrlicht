package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

const forwardWriteTimeout = 10 * time.Second

// helloAckTimeout bounds the wait for the relay's reply to our hello. The relay
// answers immediately (a hello_ack on success, a CloseRevoked close on a bad
// token), so this only guards against a hung or incompatible relay.
const helloAckTimeout = 10 * time.Second

// usageLogInterval is how often a connected daemon looks for rows that were
// added to the cost log since it last sent some.
const usageLogInterval = time.Minute

// Publish link states reported by Status() and surfaced over the daemon's
// /api/v1/relay/publish endpoint so the macOS app can show a publish-connection
// indicator (issue #718). PublishAuthFailed is kept distinct from
// PublishDisconnected so the app can tell "relay rejected the token" apart from
// a transient network drop.
const (
	PublishConnecting   = "connecting"
	PublishConnected    = "connected"
	PublishAuthFailed   = "auth_failed"
	PublishDisconnected = "disconnected"
)

// maxRelayFrameBytes caps a single inbound frame from the relay so a malicious
// or buggy relay can't exhaust daemon memory. The daemon reads only hello_ack,
// so this is generous headroom.
const maxRelayFrameBytes = 1 << 20

// streamPath is the relay's WebSocket endpoint, shared with the daemon and
// every client.
const streamPath = "/api/v1/sessions/stream"

// normalizeRelayURL turns IRRLICHT_RELAY_URL into a dialable WebSocket URL:
// it supplies a ws:// scheme (rewriting http(s)://) and appends the stream
// path when absent, so the env var can be a bare base like ws://host:7839.
func normalizeRelayURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return s
	}
	switch {
	case strings.HasPrefix(s, "http://"):
		s = "ws://" + strings.TrimPrefix(s, "http://")
	case strings.HasPrefix(s, "https://"):
		s = "wss://" + strings.TrimPrefix(s, "https://")
	case !strings.HasPrefix(s, "ws://") && !strings.HasPrefix(s, "wss://"):
		s = "ws://" + s
	}
	s = strings.TrimRight(s, "/")
	if !strings.HasSuffix(s, streamPath) {
		s += streamPath
	}
	return s
}

// validateDialURL rejects a relay URL that isn't a well-formed ws/wss target
// before it reaches DialContext — defense in depth against a malformed or
// attacker-influenced IRRLICHT_RELAY_URL / publish-config value (CWE-918).
// normalizeRelayURL already coerces the scheme and appends the fixed stream
// path, so this only catches a value malformed enough (unparsable, a
// non-ws(s) scheme normalizeRelayURL's switch didn't rewrite, no host, or
// embedded userinfo) that dialing it would be unsafe or meaningless.
func validateDialURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid relay url: %w", err)
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return fmt.Errorf("invalid relay url: scheme must be ws or wss, got %q", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("invalid relay url: missing host")
	}
	if u.User != nil {
		return fmt.Errorf("invalid relay url: must not embed credentials")
	}
	return nil
}

// SnapshotFunc returns the daemon's current sessions and adapter registry,
// captured to build the daemon_snapshot sent on each (re)connect so the relay
// reconciles its cache without waiting for the next per-session delta.
type SnapshotFunc func() ([]*session.SessionState, []AgentInfo)

// Forwarder subscribes to the daemon's push broadcaster and pushes every
// session event out to a relay server over a WebSocket, reconnecting with
// exponential backoff. Pushing out (rather than accepting inbound) means the
// daemon needs no reachable address — it works behind NAT.
type Forwarder struct {
	url      string
	identity Identity
	token    string
	push     outbound.PushBroadcaster
	snapshot SnapshotFunc
	usageLog outbound.UsageLogSource
	logger   outbound.Logger

	usageLogEvery time.Duration

	dialer     *websocket.Dialer
	minBackoff time.Duration
	maxBackoff time.Duration

	mu      sync.Mutex
	state   string // one of the Publish* constants
	lastErr string
}

// ForwarderDeps bundles NewForwarder's dependencies beyond the relay URL and
// identity. Push and Snapshot are required; Logger may be nil. Token is sent
// in the hello for an auth-enabled relay and may be empty (a no-auth relay
// ignores it). UsageLog is the cost log to send along, or nil to send none
// (#2385). Publishing is one-way: the forwarder never accepts an inbound
// instruction, only telemetry outward (#1875).
type ForwarderDeps struct {
	Token    string
	Push     outbound.PushBroadcaster
	Snapshot SnapshotFunc
	UsageLog outbound.UsageLogSource
	Logger   outbound.Logger

	// UsageLogEvery is how often the cost log is looked at for new rows;
	// 0 means once a minute.
	UsageLogEvery time.Duration
}

// NewForwarder builds a Forwarder targeting relayURL.
func NewForwarder(relayURL string, id Identity, deps ForwarderDeps) *Forwarder {
	if deps.UsageLogEvery <= 0 {
		deps.UsageLogEvery = usageLogInterval
	}
	return &Forwarder{
		url:        normalizeRelayURL(relayURL),
		identity:   id,
		token:      deps.Token,
		push:       deps.Push,
		snapshot:   deps.Snapshot,
		usageLog:   deps.UsageLog,
		logger:     deps.Logger,
		dialer:     websocket.DefaultDialer,
		minBackoff: time.Second,
		maxBackoff: 30 * time.Second,

		usageLogEvery: deps.UsageLogEvery,
		// The forwarder is created only when publishing is enabled and Run()
		// dials immediately, so "connecting" is the truthful initial state for a
		// status read that races ahead of the first dial.
		state: PublishConnecting,
	}
}

// Status type for the daemon's publish-status endpoint.
type Status struct {
	URL         string `json:"url"`
	State       string `json:"state"`
	LastError   string `json:"lastError,omitempty"`
	DaemonID    string `json:"daemonId"`
	DaemonLabel string `json:"daemonLabel"`
}

// Status returns the forwarder's current link state for /api/v1/relay/publish.
func (f *Forwarder) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return Status{
		URL:         f.url,
		State:       f.state,
		LastError:   f.lastErr,
		DaemonID:    f.identity.DaemonID,
		DaemonLabel: f.identity.DaemonLabel,
	}
}

func (f *Forwarder) setState(state, lastErr string) {
	f.mu.Lock()
	f.state = state
	f.lastErr = lastErr
	f.mu.Unlock()
}

// Run connects to the relay and forwards push events until ctx is cancelled.
// Each connection failure backs off exponentially (with jitter to decorrelate
// reconnect storms); a connection that stayed up past maxBackoff is treated as
// healthy and resets the delay so a long-lived link reconnects promptly.
func (f *Forwarder) Run(ctx context.Context) {
	backoff := f.minBackoff
	for {
		if ctx.Err() != nil {
			return
		}
		start := time.Now()
		err := f.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		// Classify the just-ended link for Status(): a CloseRevoked (4401) close
		// — whether seen while reading the hello reply or mid-stream after a
		// revoke — is auth_failed; anything else is a transient disconnect.
		switch {
		case websocket.IsCloseError(err, CloseRevoked):
			f.setState(PublishAuthFailed, "relay rejected the token")
			f.logError(fmt.Sprintf("relay link to %s rejected the token (auth failed)", f.url))
		case err != nil:
			f.setState(PublishDisconnected, err.Error())
			f.logError(fmt.Sprintf("relay link to %s ended: %v", f.url, err))
		default:
			f.setState(PublishDisconnected, "")
		}
		if time.Since(start) > f.maxBackoff {
			backoff = f.minBackoff
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff + jitter(backoff)):
		}
		if backoff *= 2; backoff > f.maxBackoff {
			backoff = f.maxBackoff
		}
	}
}

// runOnce establishes one relay connection: hello → (await hello_ack) →
// daemon_snapshot → forward the push stream, and the usage log between its
// frames, until the relay drops, ctx cancels, or a write fails.
func (f *Forwarder) runOnce(ctx context.Context) error {
	f.setState(PublishConnecting, "")
	conn, ack, err := f.handshake(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Subscribe BEFORE capturing the snapshot. Otherwise a broadcast that
	// fires between snapshotState() and Subscribe() is in neither the snapshot
	// (captured earlier) nor the delta stream (subscribed later) and is lost
	// until that session's next change. With this order a change reflected in
	// both the snapshot and the stream is just an idempotent upsert on the relay.
	ch := f.push.Subscribe()
	defer f.push.Unsubscribe(ch)

	sessions, agentInfos := f.snapshotState()
	if err := conn.WriteJSON(DaemonSnapshot{
		Type:     MsgDaemonSnapshot,
		Sessions: session.ClientCopies(sessions),
		Agents:   agentInfos,
	}); err != nil {
		return err
	}
	f.setState(PublishConnected, "")
	f.logInfo(fmt.Sprintf("connected to relay %s as %q (%s)", f.url, f.identity.DaemonLabel, f.identity.DaemonID))

	readErr := f.startReadPump(conn)
	return f.forwardLoop(ctx, conn, ch, readErr, f.newUsageLogSender(ack))
}

// newUsageLogSender returns the sender for a connection, or nil when this
// daemon does not share its history or the relay did not say that it takes it.
func (f *Forwarder) newUsageLogSender(ack HelloAck) *usageLogSender {
	if f.usageLog == nil {
		return nil
	}
	if !ack.UsageLog {
		f.logInfo("the relay does not take history: only live sessions are sent")
		return nil
	}
	return &usageLogSender{source: f.usageLog}
}

// handshake dials the relay and completes the hello/hello_ack exchange.
// Wait for the relay's reply before declaring the link up. The relay sends
// a hello_ack once it has accepted our token; an auth-enabled relay that
// rejects the token closes here with CloseRevoked (4401) instead. Reading
// this reply before sending the snapshot makes the auth verdict race-free:
// Run classifies a CloseRevoked close as auth_failed regardless of whether
// it arrives now or mid-stream. The ack is the only frame from the relay that is
// read: it says whether the relay takes the usage log. One that cannot be read
// says no. On error the dialed connection, if any, is closed before returning.
func (f *Forwarder) handshake(ctx context.Context) (*websocket.Conn, HelloAck, error) {
	var ack HelloAck
	if err := validateDialURL(f.url); err != nil {
		return nil, ack, err
	}
	conn, resp, err := f.dialer.DialContext(ctx, f.url, nil)
	if err != nil {
		return nil, ack, withRelayAnswer(err, resp)
	}
	usageLog := UsageLogNotShared
	if f.usageLog != nil {
		usageLog = UsageLogShared
	}

	if err := conn.WriteJSON(Hello{
		Type:            MsgHello,
		ProtocolVersion: ProtocolVersion,
		Role:            RoleDaemon,
		DaemonID:        f.identity.DaemonID,
		DaemonLabel:     f.identity.DaemonLabel,
		Token:           f.token,
		UsageLog:        usageLog,
	}); err != nil {
		conn.Close()
		return nil, ack, err
	}

	conn.SetReadLimit(maxRelayFrameBytes)
	conn.SetReadDeadline(time.Now().Add(helloAckTimeout))
	_, data, err := conn.ReadMessage()
	if err != nil {
		conn.Close()
		return nil, ack, err
	}
	conn.SetReadDeadline(time.Time{}) // clear; the read pump reads with no deadline
	if json.Unmarshal(data, &ack) != nil || ack.Type != MsgHelloAck {
		ack = HelloAck{}
	}

	return conn, ack, nil
}

// maxRelayAnswer bounds how much of a refusal's text withRelayAnswer keeps.
const maxRelayAnswer = 256

// withRelayAnswer adds the relay's HTTP answer to a failed dial, so the log and
// Status name its reason instead of only "bad handshake". resp is nil when no
// answer came back. The text is quoted because it is the relay's, not ours.
func withRelayAnswer(err error, resp *http.Response) error {
	if resp == nil {
		return err
	}
	text, _ := io.ReadAll(io.LimitReader(resp.Body, maxRelayAnswer))
	return fmt.Errorf("%w: %s %q", err, resp.Status, strings.TrimSpace(string(text)))
}

// startReadPump runs a read pump whose only job is to surface the relay
// closing the socket — including a mid-stream revoke close, which is what
// turns a revoked token into PublishAuthFailed rather than a silent stall.
// Publishing is one-way (#1875), so any frame the relay sends is read and
// discarded; the read itself is the signal.
func (f *Forwarder) startReadPump(conn *websocket.Conn) <-chan error {
	readErr := make(chan error, 1)
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				readErr <- err
				return
			}
		}
	}()
	return readErr
}

// forwardLoop forwards push events to the relay until ctx is cancelled, the
// read pump reports the relay dropped the connection (readErr), or a write
// fails. usage is nil when no history is sent on this connection.
//
// This loop is the connection's only writer. The frames of the usage log go out
// one at a time and only while no push event waits: the broadcaster drops
// events for a subscriber whose queue is full.
func (f *Forwarder) forwardLoop(ctx context.Context, conn *websocket.Conn, ch chan outbound.PushMessage, readErr <-chan error, usage *usageLogSender) error {
	var due <-chan time.Time // of the next part; nil: no history is sent
	timer := time.NewTimer(0)
	defer timer.Stop()
	if usage != nil {
		due = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readErr:
			return err
		case msg, ok := <-ch:
			if !ok {
				return nil
			}
			if !shouldForward(msg) {
				continue
			}
			if err := f.write(conn, Push{
				Type:   MsgPush,
				Source: f.identity.DaemonID,
				TS:     time.Now().Unix(),
				Msg:    msg,
			}); err != nil {
				return err
			}
		case <-due:
			// Without this a stopped forwarder could send on: select picks any
			// case that is ready.
			if err := ctx.Err(); err != nil {
				return err
			}
			var wait time.Duration
			if len(ch) == 0 {
				var err error
				if wait, err = f.sendUsageLog(conn, usage); err != nil {
					return err
				}
			}
			timer.Reset(wait)
		}
	}
}

// sendUsageLog sends the next frame of the usage log. wait is how long until the
// one after it: none while there is more, else until the log is looked at again.
func (f *Forwarder) sendUsageLog(conn *websocket.Conn, usage *usageLogSender) (wait time.Duration, err error) {
	frame, readErr := usage.next()
	if frame == nil {
		return f.usageLogEvery, nil
	}
	if readErr != nil {
		wait = usage.pause(f.usageLogEvery)
		f.logError(fmt.Sprintf("cannot read the cost log for the relay, next try in %s: %v", wait, readErr))
	}
	return wait, f.write(conn, *frame)
}

func (f *Forwarder) write(conn *websocket.Conn, frame any) error {
	conn.SetWriteDeadline(time.Now().Add(forwardWriteTimeout))
	return conn.WriteJSON(frame)
}

func (f *Forwarder) snapshotState() ([]*session.SessionState, []AgentInfo) {
	if f.snapshot == nil {
		return nil, nil
	}
	return f.snapshot()
}

// shouldForward drops messages meaningless across hosts. focus_requested asks a
// client to raise the local terminal/IDE window of a session — nonsensical for
// a session on a different machine, so the forwarder filters it (wiki §5.4).
// permissions_updated is likewise host-local (#570): consent is managed on the
// daemon's own machine, and a forwarded copy would make remote dashboards
// re-fetch (and potentially re-open) their LOCAL wizard on this host's churn.
// orchestrator_updated (#2145) asks clients to re-fetch this daemon's
// orchestrator state, which the relay does not carry.
func shouldForward(msg outbound.PushMessage) bool {
	return msg.Type != outbound.PushTypeFocusRequested &&
		msg.Type != outbound.PushTypePermissionsUpdated &&
		msg.Type != outbound.PushTypeOrchestratorUpdated &&
		msg.Type != outbound.PushTypeInputRequested
}

// jitter returns a random duration in [0, d/2] to spread reconnect attempts.
// math/rand is intentional here (SonarQube go:S2245): this only smooths
// thundering-herd reconnects, nothing security-sensitive that would call for
// crypto/rand.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return time.Duration(rand.Int63n(int64(d/2) + 1))
}

func (f *Forwarder) logInfo(msg string) {
	if f.logger != nil {
		f.logger.LogInfo("relay-forwarder", "", msg)
	}
}

func (f *Forwarder) logError(msg string) {
	if f.logger != nil {
		f.logger.LogError("relay-forwarder", "", msg)
	}
}
