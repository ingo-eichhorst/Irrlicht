package relay

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"irrlicht/core/ports/outbound"
)

// PublishController owns the relay forwarder's lifecycle so publishing can be
// turned on, off, or reconfigured on a running daemon without a relaunch
// (issue #722). The macOS app drives it over the daemon's loopback
// PUT /api/v1/relay/publish; a headless/standalone daemon seeds it once from
// IRRLICHT_RELAY_URL / IRRLICHT_RELAY_TOKEN at startup (Apply below), so its
// behavior is unchanged from the env-only path that preceded this.
//
// At most one Forwarder runs at a time. Reconfiguring cancels the current
// forwarder's context and starts a fresh one — the forwarder is already
// ctx-cancelable, so this reuses its existing shutdown path.
type PublishController struct {
	// parentCtx is intentionally stored rather than threaded through as a
	// method parameter (godre:S8242): it is the daemon-lifetime context
	// captured once at construction, and every forwarder Apply starts must be
	// bounded by that lifetime — never by the short-lived HTTP request
	// context of whichever PUT call happens to trigger the (re)configure.
	parentCtx context.Context
	identity  Identity
	push      outbound.PushBroadcaster
	snapshot  SnapshotFunc
	logger    outbound.Logger

	// usageLog and history are set once by ShareHistory, before the first
	// Apply. Without them no history is sent.
	usageLog outbound.UsageLogSource
	history  *HistorySwitch

	mu     sync.Mutex
	fwd    *Forwarder         // non-nil only while publishing is enabled
	cancel context.CancelFunc // cancels fwd's Run; nil when stopped
	url    string             // last applied (trimmed) url, for idempotency
	token  string             // last applied (trimmed) token, for idempotency
	shared bool               // whether fwd sends history, for idempotency
}

// NewPublishController builds a controller in the stopped state. parentCtx
// bounds every forwarder it starts, so cancelling it (on daemon shutdown)
// stops publishing. identity, push, and snapshot are the forwarder
// dependencies that never change across reconfigures; logger may be nil.
func NewPublishController(parentCtx context.Context, id Identity, push outbound.PushBroadcaster, snapshot SnapshotFunc, logger outbound.Logger) *PublishController {
	return &PublishController{
		parentCtx: parentCtx,
		identity:  id,
		push:      push,
		snapshot:  snapshot,
		logger:    logger,
	}
}

// ShareHistory gives the controller the usage log that a forwarder sends along
// while the switch is on (#2385). Call it before the first Apply.
func (c *PublishController) ShareHistory(usageLog outbound.UsageLogSource, history *HistorySwitch) {
	c.usageLog = usageLog
	c.history = history
}

// Identity returns the daemon's relay identity.
func (c *PublishController) Identity() Identity { return c.identity }

// PublishConfig is what publishing is set to.
type PublishConfig struct {
	Enabled bool
	URL     string
	Token   string
	// History turns sharing the history on or off. nil leaves that as it is.
	History *bool
}

// HistoryChoice reads the JSON value of "history" in a publish request. One that
// is neither true nor false means off, and the log says so.
func (c *PublishController) HistoryChoice(value string) *bool {
	on := value == "true"
	if !on && value != "false" && c.logger != nil {
		c.logger.LogError("relay-publish", "", fmt.Sprintf("the history setting %q is neither true nor false: history is not shared", value))
	}
	return &on
}

// SharesHistory reports whether a forwarder started now sends history.
func (c *PublishController) SharesHistory() bool {
	return c.usageLog != nil && c.history != nil && c.history.On()
}

// Apply reconciles the running forwarder to the requested publish config.
// Enabled with a non-empty URL starts (or reconfigures) the forwarder; either
// one falsy stops it. It is idempotent: re-applying the config already in
// effect is a no-op, so the macOS app can POST on every settings nudge without
// churning the relay link. A changed history switch counts as a changed config:
// the relay drops the rows of a link that ends, and the new link says whether it
// shares. Mutex-guarded so concurrent PUTs serialize.
func (c *PublishController) Apply(cfg PublishConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if cfg.History != nil && c.history != nil {
		c.history.Set(*cfg.History)
	}
	url := strings.TrimSpace(cfg.URL)
	token := strings.TrimSpace(cfg.Token)
	// A blank URL means "off" even when the toggle is on — mirrors the macOS
	// env builder's old semantics so an empty URL never activates a forwarder.
	wantOn := cfg.Enabled && url != ""

	if !wantOn {
		if c.fwd == nil {
			return // already stopped — nothing to do
		}
		c.cancel()
		c.cancel = nil
		c.fwd = nil
		c.logInfo("relay publishing stopped")
		return
	}

	shared := c.SharesHistory()
	// Running with the same effective config — leave the link untouched.
	if c.fwd != nil && c.url == url && c.token == token && c.shared == shared {
		return
	}

	// Start fresh: stop any existing forwarder first so only one link runs.
	if c.cancel != nil {
		c.cancel()
	}
	deps := ForwarderDeps{
		Token:    token,
		Push:     c.push,
		Snapshot: c.snapshot,
		Logger:   c.logger,
	}
	history := "history not shared"
	if shared {
		deps.UsageLog = c.usageLog
		history = "history shared"
	}
	fwd := NewForwarder(url, c.identity, deps)
	ctx, cancel := context.WithCancel(c.parentCtx)
	c.fwd = fwd
	c.cancel = cancel
	c.url = url
	c.token = token
	c.shared = shared
	go fwd.Run(ctx)
	c.logInfo(fmt.Sprintf("relay publishing → %s (daemon %q / %s, %s)", fwd.Status().URL, c.identity.DaemonLabel, c.identity.DaemonID, history))
}

// Status reports whether publishing is enabled and, when it is, the live link
// state of the running forwarder. When stopped it returns (false, zero Status)
// so the endpoint renders {"enabled":false}.
func (c *PublishController) Status() (enabled bool, status Status) {
	c.mu.Lock()
	fwd := c.fwd
	c.mu.Unlock()
	if fwd == nil {
		return false, Status{}
	}
	return true, fwd.Status()
}

func (c *PublishController) logInfo(msg string) {
	if c.logger != nil {
		c.logger.LogInfo("relay-publish", "", msg)
	}
}
