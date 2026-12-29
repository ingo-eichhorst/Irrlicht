// PermissionService is the single source of truth for the consent-first
// permission wizard (issue #570). Every read and modification irrlicht
// performs on the user's system is declared as a per-agent permission
// (agent.Permission); this service holds the answered state, exercises
// grants (installs hooks, starts watchers), actively undoes revokes, and
// arbitrates between the macOS and web wizards — the first answer wins
// and a PushTypePermissionsUpdated broadcast dismisses the other surface.
package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/permission"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// detectionPollInterval is how often the always-on detection poller checks
// for live agent processes. Detection is the consent-free baseline: it only
// feeds the wizard's "detected" flag and never creates sessions.
const detectionPollInterval = 5 * time.Second

// ErrUnknownPermission is returned by Answer for an agent/permission pair
// that no adapter declares. The HTTP handler maps it to 400.
var ErrUnknownPermission = errors.New("unknown agent or permission")

// WatcherFactory constructs the observe-gated watchers for one agent.
// Called fresh on every grant — watchers hold per-run state (e.g. the
// scanner's tracked-PID map) and are rebuilt rather than restarted.
type WatcherFactory func() []inbound.Watcher

// watcherRegisterer is the slice of *SessionDetector the service needs:
// registering a watcher's event stream with the running detector.
type watcherRegisterer interface {
	AddWatcher(ctx context.Context, w inbound.Watcher)
}

// HasLiveProcessFunc reports whether any running process matches m.
// Production injects processlifecycle.HasLiveProcess.
type HasLiveProcessFunc func(m agent.ProcessMatcher) bool

// PermissionAnswer is one user decision submitted via
// POST /api/v1/permissions/answer.
type PermissionAnswer struct {
	Agent      string `json:"agent"`
	Permission string `json:"permission"`
	Grant      bool   `json:"grant"`
}

// PermissionView is the API projection of one declared permission plus
// its current consent state.
type PermissionView struct {
	Key             string `json:"key"`
	Kind            string `json:"kind"`
	State           string `json:"state"`
	Title           string `json:"title"`
	FeatureUnlocked string `json:"feature_unlocked"`
	Touches         string `json:"touches"`
	Detail          string `json:"detail"`

	// EffectError is the reason the consent effect for the CURRENT state
	// failed, or empty when it succeeded (or the permission declares no
	// closure). It is deliberately a field of its own rather than a fourth
	// State: "granted" and "applied" are two different facts, and a
	// transient filesystem error must never look like a withdrawn consent
	// (#1362). A granted permission carrying an EffectError means the user
	// said yes and the hooks are NOT installed; a denied one means the
	// user said no and the hooks may still BE installed.
	//
	// Not persisted. Start re-runs every GRANTED permission's effect, so an
	// apply failure is recomputed from scratch each boot rather than
	// risking a stale failure outliving the condition that caused it.
	//
	// Known asymmetry: Start does not re-run Remove for denied
	// permissions, so a remove failure is visible only until the next
	// daemon restart, after which the permission reads as a clean "denied"
	// while the modification may still be on disk. That gap is
	// pre-existing — before #1362 a failed Remove left no trace at all —
	// and closing it means reconciling denied effects at Start too, which
	// is a behaviour change beyond this fix.
	EffectError string `json:"effect_error,omitempty"`
}

// AgentPermissions groups one agent's permissions for the API.
type AgentPermissions struct {
	Name        string           `json:"name"`
	DisplayName string           `json:"display_name"`
	Detected    bool             `json:"detected"`
	Permissions []PermissionView `json:"permissions"`
}

// UnappliedGrant is one permission the user GRANTED whose consent effect
// is not in force: the consent stands, the modification is absent. It is
// the element of PermissionsSnapshot.UnappliedGrants — see that field for
// what is and is not counted.
//
// It carries the reason verbatim rather than a classification code. The
// "granted but not applied" family already contains more than one
// diagnosis — a failed install (#1362) and a refusal because the upstream
// CLI is below the declared version floor (#1365), which rides the same
// effect-error path on purpose — and the reason string is what tells them
// apart today, in both wizards. An aggregate that replaced it with a
// single enum would be the collapse this field exists to avoid.
type UnappliedGrant struct {
	Agent            string `json:"agent"`
	AgentDisplayName string `json:"agent_display_name"`
	Key              string `json:"key"`
	Title            string `json:"title"`
	// Reason is the verbatim effect error, identical to the matching
	// PermissionView.EffectError. Duplicated rather than referenced so a
	// passive surface can render the whole list without walking Agents.
	Reason string `json:"reason"`
}

// PermissionsSnapshot is the GET /api/v1/permissions response body.
type PermissionsSnapshot struct {
	Mode   string             `json:"mode"`
	Agents []AgentPermissions `json:"agents"`

	// UnappliedGrants is the aggregate a surface renders PASSIVELY as
	// "N permissions are granted but not applied" (#1385). Before it,
	// #1362's per-permission EffectError reached only a user who opened
	// the wizard — so a re-apply failure at Start, when every granted
	// effect is re-run at once, was invisible to everyone else. Both the
	// web dashboard and the macOS app read this one daemon-computed list
	// rather than each re-deriving it.
	//
	// It is deliberately a LIST, not a count: the headline aggregates, but
	// a user who clicks through has to be able to tell which permission
	// and why. len() is the count.
	//
	// Scope — a permission is here when it is GRANTED and its last effect
	// failed, and only then:
	//   - a denied permission whose Remove failed is the opposite fault
	//     ("revoked, but not undone") and would make this headline lie;
	//   - a pending permission is not a grant, so it cannot be a GRANTED-
	//     but-unapplied one. Note it is not true that pending never ran an
	//     effect: ReloadFromStore moves a permission whose pair vanished
	//     from the store back to pending and runs Remove for that move, and
	//     recordEffectResult stores the outcome either way.
	//
	// Scope against the other "silently unapplied" diagnoses, which are
	// NOT folded in and must stay distinguishable:
	//   - #1362 install FAILED, and #1365 refused below the version floor:
	//     both are here, told apart by Reason.
	//   - #1372 entries went MISSING and are re-installed on a timer:
	//     reported in the diagnostics bundle's hooks.json
	//     (entry_reverification). A repair that itself fails becomes an
	//     ordinary effect error and does arrive here; a successful repair
	//     never does, because nothing is unapplied afterwards.
	//   - #1368 entries present but nothing ARRIVING: the liveness
	//     watchdog, reported in hooks.json (channels). The entries exist,
	//     so the grant IS applied — counting it here would accuse the
	//     install of a fault it does not have.
	//   - #1425 in-memory consent STALE relative to the store: a
	//     reconciliation, not a standing fault. After ReloadFromStore any
	//     resulting failure arrives here through the ordinary path.
	//
	// Omitted from the JSON when empty, so a healthy daemon's response is
	// byte-identical to what it was before this field existed.
	UnappliedGrants []UnappliedGrant `json:"unapplied_grants,omitempty"`
}

// PermissionService gates every agent-monitoring capability behind user
// consent. Construct with NewPermissionService, then call Start once the
// daemon context exists.
type PermissionService struct {
	agents    []agent.Agent
	store     outbound.PermissionStore
	push      outbound.PushBroadcaster
	log       outbound.Logger
	mode      string
	registrar watcherRegisterer

	// isolatedHome is the directory this daemon was GIVEN as its own
	// (IRRLICHT_HOME), or "" when it was given none. Together with
	// allowSharedConfigWrites it is everything sharedConfigRefusal needs; see
	// that method for what "isolated" means here and why it is not the same
	// question as "is IRRLICHT_HOME set".
	isolatedHome            string
	allowSharedConfigWrites bool

	// recordAdapters is the set IRRLICHT_RECORD_ADAPTERS names (issue #1769),
	// or nil when unset. Only consulted in grant-all mode, by Start: it
	// narrows the auto-grant of hook-install-shaped permissions
	// (Kind==KindModify with a declared Writes) to the adapter(s) this run is
	// actually recording, so a rig daemon spawned to record one adapter's
	// cell no longer auto-grants — and therefore never runs the Apply that
	// rewrites — every OTHER adapter's real shared config too. claudecode is
	// the sharpest case (see config.Config.RecordAdapters for the full
	// mechanism), but the restriction is adapter-agnostic: it applies to
	// whichever agent's permission it is asked about.
	//
	// Deliberately scoped to modify-kind Writes-bearing permissions only:
	// observe-kind permissions (transcript reading) are granted for every
	// agent regardless of this set, so a co-resident agent that happens to
	// be present in the same workspace stays visible via its own
	// transcript/process signals — only the install-a-real-file side effect,
	// and the consent state that gates its hook HTTP endpoint, are narrowed.
	// nil (the zero value) means no restriction, matching every daemon that
	// predates this field.
	recordAdapters map[string]bool

	factories map[string]WatcherFactory
	hasLive   HasLiveProcessFunc

	// detectInterval is detectionPollInterval in production; tests shorten
	// it via SetDetectionPollIntervalForTest before Start.
	detectInterval time.Duration

	// probes overrides process-matcher detection for agents whose presence
	// is detected another way (Gas Town: GT_ROOT directory probe). Set via
	// SetDetectionProbe before Start.
	probes map[string]func() bool

	// storeMu serializes a whole read-modify-write of the consent store
	// against a whole read-adopt of it: Answer's mutate-then-Save and
	// ReloadFromStore's Load-then-adopt. Neither is atomic on its own, and
	// interleaving them can resurrect a grant the user just refused —
	// Answer moves memory to denied and has not saved yet when a reload
	// Loads the still-granted file and writes it back over the top, leaving
	// memory granted, disk denied, and the effect re-applied (#1425/#570).
	//
	// Deliberately coarser and OUTSIDE mu: it is held across file I/O, which
	// mu must never be, so Granted() on the hook hot path never waits on it.
	// Lock order: storeMu before effectMu before mu. Nothing taken under
	// either of the inner two may take storeMu.
	storeMu sync.Mutex

	// effectMu serializes effect execution (hook installs, watcher
	// start/stop). Effects run OUTSIDE mu so the hot Granted() gate never
	// blocks on file I/O; this mutex keeps two concurrent Answer batches
	// from racing the same installer. Lock order: effectMu before mu —
	// nothing under mu may take effectMu.
	effectMu sync.Mutex

	// mu guards the consent state below. Never held across file I/O or
	// broadcasts — Granted() sits on the hook/statusline hot path.
	mu       sync.Mutex
	set      permission.Set
	detected map[string]bool
	watching map[string]context.CancelFunc // agent name → cancel for its running watchers
	// effectErrs maps "agent/key" → the reason that permission's last
	// consent effect failed. Populated and cleared by runClosureEffect,
	// read by Snapshot, and consulted by Answer so a re-grant retries a
	// failed Apply instead of short-circuiting as a no-op (#1362).
	// Deliberately separate from set: it records what the SYSTEM failed to
	// do, never what the USER decided.
	effectErrs map[string]string
	// parent is intentionally stored rather than threaded through as a method
	// parameter (godre:S8242): it is the daemon-lifetime ctx set once by
	// Start, and every watcher startWatching starts later — triggered by an
	// Answer() call arriving on its own short-lived HTTP request — must be
	// bounded by the daemon's lifetime, not by that unrelated request's.
	parent context.Context
}

// pendingEffect is one consent effect collected under mu and executed
// outside it.
type pendingEffect struct {
	agentName string
	perm      agent.Permission
	target    permission.State
}

// SetDetectionPollIntervalForTest overrides the detection poll cadence.
// Call before Start.
func (s *PermissionService) SetDetectionPollIntervalForTest(d time.Duration) {
	s.detectInterval = d
}

// PermissionServiceDeps bundles NewPermissionService's dependencies.
// Factories may be nil (demo mode: no watchers ever start); HasLive may be
// nil (no detection poller — nothing is ever "detected").
type PermissionServiceDeps struct {
	Agents    []agent.Agent
	Store     outbound.PermissionStore
	Push      outbound.PushBroadcaster
	Log       outbound.Logger
	Mode      string
	Registrar watcherRegisterer
	Factories map[string]WatcherFactory
	HasLive   HasLiveProcessFunc

	// IsolatedHome is IRRLICHT_HOME, "" when unset, and
	// AllowSharedConfigWrites is IRRLICHT_ALLOW_SHARED_CONFIG_WRITES=1. Both
	// feed the grant-all shared-config guard (#1449) and are inert in ask mode.
	IsolatedHome            string
	AllowSharedConfigWrites bool

	// RecordAdapters is config.Config.RecordAdapters, forwarded verbatim
	// (issue #1769). Inert outside grant-all mode. See the recordAdapters
	// field for the mechanism.
	RecordAdapters []string
}

// newPermissionService allocates a PermissionService with every field the
// service OWNS already usable: the five maps it writes to, and the detection
// cadence (time.NewTicker panics on a zero interval, so the zero value is not
// merely nil-unsafe, it is unstartable). Dependencies are left to the caller.
//
// This is the ONLY place a PermissionService composite literal may appear, and
// that is enforced mechanically rather than by memory —
// TestPermissionServiceIsNeverBuiltByBareLiteral scans this package's source
// for any other one. A bypass is worth catching at the literal because it does
// not fail there: it fails later, in whichever effect first writes a map, with
// a stack pointing at recordEffectResult and nothing at all pointing at the
// construction that actually caused it (#1400). Every field added here of map,
// or channel type re-arms that, which is why the rule is about the
// construction site rather than about any one field.
func newPermissionService() *PermissionService {
	return &PermissionService{
		detectInterval: detectionPollInterval,
		probes:         make(map[string]func() bool),
		set:            permission.Set{},
		detected:       make(map[string]bool),
		watching:       make(map[string]context.CancelFunc),
		effectErrs:     make(map[string]string),
	}
}

// NewPermissionService loads the persisted consent state and returns the
// service.
func NewPermissionService(deps PermissionServiceDeps) *PermissionService {
	set, err := deps.Store.Load()
	if err != nil {
		deps.Log.LogError("permissions", "", fmt.Sprintf("failed to load permission state (treating all as pending): %v", err))
		set = nil
	}
	s := newPermissionService()
	s.agents = deps.Agents
	s.store = deps.Store
	s.push = deps.Push
	s.log = deps.Log
	s.mode = deps.Mode
	s.registrar = deps.Registrar
	s.factories = deps.Factories
	s.hasLive = deps.HasLive
	s.isolatedHome = deps.IsolatedHome
	s.allowSharedConfigWrites = deps.AllowSharedConfigWrites
	s.recordAdapters = recordAdapterSet(deps.RecordAdapters)
	// permission.Set is itself map-backed and Put writes to it, so a nil Set —
	// which a store may return alongside a nil error — is the same nil-map trap
	// one level down. Keep the allocator's empty one rather than adopting it.
	if set != nil {
		s.set = set
	}
	return s
}

// effectKey is the composite key for the effectErrs map.
func effectKey(agentName, permKey string) string {
	return agentName + "/" + permKey
}

// recordAdapterSet turns IRRLICHT_RECORD_ADAPTERS's name list into a lookup
// set, or nil for an empty list. nil is the sentinel every recordAdapters
// consumer reads as "no restriction" (issue #1769) — named here so that
// contract lives in one place rather than being re-derived at each call site.
func recordAdapterSet(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// SetDetectionProbe overrides process-matcher detection for one agent —
// used for adapters detected by filesystem presence rather than a live
// process (Gas Town's GT_ROOT). Call before Start.
func (s *PermissionService) SetDetectionProbe(agentName string, probe func() bool) {
	s.probes[agentName] = probe
}

// Start exercises every granted permission (re-applies modify effects so
// stale hook entries are upgraded, starts watchers for observe grants) and
// launches the detection poller. In grant-all mode every declared
// permission is granted in memory first — without persisting, so a later
// ask-mode daemon still sees the user's real answers. Effects run
// synchronously so a grant-all daemon is fully monitoring before the
// caller proceeds (recording fixtures must not race the grant).
//
// The detection poller only runs in ask mode and only while some
// permission is still pending: at runtime pending-ness can only decrease
// (answers move to granted/denied, never back), so once nothing is
// pending there is no wizard to trigger and the per-agent process scans
// would be pure waste. Grant-all suppresses the wizard entirely, so it
// never polls.
func (s *PermissionService) Start(ctx context.Context) {
	s.mu.Lock()
	s.parent = ctx
	if s.mode == config.PermissionModeGrantAll {
		granted, scopedOut, explicit := 0, 0, 0
		for _, a := range s.agents {
			for _, p := range a.Permissions {
				if s.scopedOutByRecordAdapters(a.Identity.Name, p) {
					scopedOut++
					continue
				}
				// A permission that requires an explicit grant keeps the
				// state the store loaded: pending on a fresh home, granted
				// only if a person granted it (agent.Permission's doc).
				if p.RequiresExplicitGrant {
					explicit++
					continue
				}
				s.set.Put(a.Identity.Name, p.Key, permission.StateGranted)
				granted++
			}
		}
		s.log.LogInfo("permissions", "", grantAllSummary(granted, scopedOut, explicit))
	}
	effects := s.grantedEffectsLocked()
	runPoller := s.needsDetectionLocked()
	s.mu.Unlock()

	s.runEffects(effects)

	if runPoller {
		go s.runDetectionLoop(ctx)
	}
}

// grantedEffectsLocked lists one effect per granted permission. The caller
// holds s.mu.
func (s *PermissionService) grantedEffectsLocked() []pendingEffect {
	var effects []pendingEffect
	for _, a := range s.agents {
		for _, p := range a.Permissions {
			if s.set.Get(a.Identity.Name, p.Key) == permission.StateGranted {
				effects = append(effects, pendingEffect{a.Identity.Name, p, permission.StateGranted})
			}
		}
	}
	return effects
}

// needsDetectionLocked reports whether the detection poller has anything to
// look for; Start's doc says when it does not. The caller holds s.mu.
func (s *PermissionService) needsDetectionLocked() bool {
	return s.hasLive != nil && s.mode != config.PermissionModeGrantAll && s.anyPendingLocked()
}

// grantAllSummary is the log line Start writes after grant-all: the plain
// one when every permission was granted, the counts when some were scoped out
// or left for an explicit grant.
func grantAllSummary(granted, scopedOut, explicit int) string {
	if scopedOut == 0 && explicit == 0 {
		return "IRRLICHT_PERMISSION_MODE=grant-all — all permissions granted, wizard suppressed"
	}
	return fmt.Sprintf("IRRLICHT_PERMISSION_MODE=grant-all — %d permission(s) granted, %d scoped out by IRRLICHT_RECORD_ADAPTERS (not this run's adapter), %d left for an explicit grant, wizard suppressed", granted, scopedOut, explicit)
}

// scopedOutByRecordAdapters reports whether p, declared by agentName, must be
// excluded from grant-all's auto-grant because IRRLICHT_RECORD_ADAPTERS names
// a narrower set of adapters than agentName (issue #1769).
//
// Narrowed to the shape every hook installer, the CLAUDE.md instruction
// block, and the kitty remote-control patch share — Kind==KindModify with a
// declared Writes (a real, shared, user-owned file) — so an observe-kind
// permission (transcript reading) or a modify permission that writes nothing
// shared is never scoped out: those don't repoint
// anything at the recording daemon, and gating them would silence a
// co-resident agent's own transcript/process visibility for no protective
// gain (the "multiple-agents-same-workspace" scenario family this is
// deliberately safe against).
func (s *PermissionService) scopedOutByRecordAdapters(agentName string, p agent.Permission) bool {
	if len(s.recordAdapters) == 0 {
		return false
	}
	if p.Kind != permission.KindModify || p.Writes == nil {
		return false
	}
	return !s.recordAdapters[agentName]
}
