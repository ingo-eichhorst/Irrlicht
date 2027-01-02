package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// errInternalErrorMsg is the generic 500 response body used across this
// package's handlers where the underlying error is already logged and its details
// aren't safe or useful to expose to the client.
const errInternalErrorMsg = "internal error"

// headerContentType and contentTypeJSON name the response header/value pair
// set by every JSON-encoding handler in this package.
const (
	headerContentType = "Content-Type"
	contentTypeJSON   = "application/json"
)

// costTimeframeSeconds are the time frames embedded under each project group's
// "costs" field in the /api/v1/sessions response, with their length.
var costTimeframeSeconds = history.TrailingSeconds

// costAttachTTL bounds how stale the cached per-project cost maps may be
// before the handler recomputes them. Well below either client's 30 s
// poll cadence, short enough to keep the dashboard feeling live.
const costAttachTTL = 5 * time.Second

// sessionsResponse is the /api/v1/sessions payload. Groups is the dashboard
// hierarchy (per-project group costs live on each group's `costs` field);
// ProviderCosts holds per-provider trailing-window spend
// (providerKey → timeframe → USD) so clients can render windowed usage chips
// without re-attributing project costs — a single project can mix providers.
//
// DaemonErrors (#1801) is the one field here that is not about sessions: it
// carries faults in Irrlicht's OWN machinery that have no session to attach
// to, so the dashboard can say so instead of rendering a confidently green
// list it has no right to. It rides on this endpoint rather than getting its
// own because this is the payload the client already re-fetches on load and on
// every rehydrate poll, so a standing fault surfaces and clears without a new
// push type — and because a fault of this kind is precisely a reason to
// distrust the sessions in the same response.
//
// KNOWN GAP, stated rather than implied: cmd/irrlichtrelay rebuilds this
// payload from its own session cache and has no daemon-health data in its
// envelope at all, so a relay-connected dashboard never sees these. That is
// the same hole /api/v1/permissions' unapplied-grants banner already has (the
// relay does not re-serve that route either), and closing it is a relay
// protocol change, not a field.
type sessionsResponse struct {
	Groups        []*session.AgentGroup         `json:"groups"`
	ProviderCosts map[string]map[string]float64 `json:"provider_costs,omitempty"`
	DaemonErrors  []services.DaemonError        `json:"daemon_errors,omitempty"`
	// FinishedSubagents is served only on request (?include=finished_subagents,
	// #2061): the final usage of child sessions the daemon has removed, for
	// `irrlicht-ls --herdr-usage`. Without the parameter the payload is what
	// it always was, so no dashboard sees a change.
	FinishedSubagents []session.FinishedSubagent `json:"finished_subagents,omitempty"`
	// Ref repeats the ?ref= filters the costs in this payload are for (#2373).
	// A daemon that does not know the parameter answers with everybody's costs
	// and without this field.
	Ref []string `json:"ref,omitempty"`
	// FinishedSessions is served only on request too
	// (?include=finished_sessions, #2374): the sessions that ended in a herdr
	// pane in which no other session runs now.
	FinishedSessions []session.FinishedSession `json:"finished_sessions,omitempty"`
}

// The /api/v1/sessions ?include= values that add FinishedSubagents and
// FinishedSessions to the payload. The parameter may be repeated to ask for
// both.
const (
	includeFinishedSubagents = "finished_subagents"
	includeFinishedSessions  = "finished_sessions"
)

// finishedUsage is what /api/v1/sessions serves about sessions that are gone.
// A nil store adds nothing, and so does a nil *finishedUsage.
type finishedUsage struct {
	subagents outbound.FinishedSubagentStore
	sessions  outbound.FinishedSessionStore
	log       outbound.Logger
}

// addTo puts what include asks for into resp. live is the session list of the
// same answer (see FinishedSessionStore.List).
func (f *finishedUsage) addTo(resp *sessionsResponse, include []string, live []*session.SessionState) {
	if f == nil {
		return
	}
	if f.subagents != nil && slices.Contains(include, includeFinishedSubagents) {
		resp.FinishedSubagents = f.subagents.List()
	}
	if f.sessions != nil && slices.Contains(include, includeFinishedSessions) {
		records, err := f.sessions.List(live)
		if err != nil {
			f.log.LogError("finished-sessions", "", err.Error())
		}
		resp.FinishedSessions = records
	}
}

// costAttachCache caches the last cost scan so successive /api/v1/sessions
// hits within costAttachTTL reuse it. Shared across requests; the zero value is
// an empty cache.
type costAttachCache struct {
	mu          sync.RWMutex
	generatedAt time.Time
	costs       outbound.WindowCosts // timeframe → project or provider → USD
}

func (c *costAttachCache) get(now time.Time) (costs outbound.WindowCosts, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.costs.ByProject == nil || now.Sub(c.generatedAt) > costAttachTTL {
		return outbound.WindowCosts{}, false
	}
	return c.costs, true
}

func (c *costAttachCache) put(now time.Time, costs outbound.WindowCosts) {
	c.mu.Lock()
	c.generatedAt = now
	c.costs = costs
	c.mu.Unlock()
}

// clear makes the next request scan again, so a changed plan price shows at
// once (#2369).
func (c *costAttachCache) clear() { c.put(time.Time{}, outbound.WindowCosts{}) }

// handleGetSessions serves the dashboard payload. hookHealth is nil-tolerant
// and nil in every context that has no live hook counters to report (the tests
// below, and any process that is not the daemon that served the hooks) — the
// same nil-meaningful seam liveHookHealth already documents for the
// diagnostics bundle. observeGranted gates the rate-limit inheritance pass's
// wrapper auth.json reads per adapter; nil fails closed.
//
// finished is nil-tolerant too: with none, ?include= adds nothing.
//
// standing are the faults that hold until the daemon restarts.
//
// ?ref=name:value narrows the costs of the groups and providers to what was
// spent under those labels (#2373). The list of sessions stays whole: each one
// has its refs, so a client can filter it.
func handleGetSessions(cache *costAttachCache, repo outbound.SessionRepository, orchMonitor *services.OrchestratorMonitor, tracker outbound.CostTracker, hookHealth func() services.HookHealthSnapshot, observeGranted func(adapter string) bool, finished *finishedUsage, standing ...services.DaemonError) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		refs, err := session.ParseRefFilter(r.URL.Query()["ref"])
		if err != nil {
			http.Error(w, "invalid ref: "+err.Error(), http.StatusBadRequest)
			return
		}
		sessions, err := repo.ListAll()
		if err != nil {
			http.Error(w, errInternalErrorMsg, http.StatusInternalServerError)
			return
		}
		// Cross-account rate-limit inheritance (issue #309): wrapper
		// sessions (Pi, OpenCode) inherit the subscription quota
		// snapshot from a first-party CLI authenticated to the same
		// OAuth account. Mutates `sessions` in place — the dashboard
		// builder then sees the inherited snapshots and the chip
		// renders for the wrapper just like it does for the donor. A
		// wrapper's auth.json is read only when observeGranted(adapter) says
		// that adapter's observe consent is granted (nil = never, #2095).
		services.InheritRateLimits(sessions, "", observeGranted)
		// Every orchestrator the monitor holds gets its own group (#2148),
		// in States()' adapter-name order.
		groups := session.BuildDashboard(sessions, orchMonitor.States()...)
		resp := sessionsResponse{Groups: groups, DaemonErrors: slices.Clone(standing), Ref: refs.Strings()}
		if hookHealth != nil {
			resp.DaemonErrors = append(resp.DaemonErrors, services.DaemonErrors(hookHealth())...)
		}
		if tracker != nil {
			costs := costMaps(tracker, cache, refs)
			attachGroupCosts(groups, costs)
			resp.ProviderCosts = providerCostsByProvider(costs.ByProvider)
		}
		finished.addTo(&resp, r.URL.Query()["include"], sessions)
		w.Header().Set(headerContentType, contentTypeJSON)
		json.NewEncoder(w).Encode(resp)
	}
}

// costMaps returns the trailing-window cost maps, recomputing them via a
// single tracker scan when the cache is cold or stale. The maps are nil if the
// scan failed; callers must tolerate nil. The single scan keeps I/O bounded
// under concurrent polling. Costs narrowed to refs are scanned anew every time:
// no dashboard polls them.
func costMaps(tracker outbound.CostTracker, cache *costAttachCache, refs session.RefFilter) outbound.WindowCosts {
	if len(refs) > 0 {
		costs, err := tracker.RefCostsInWindows(costTimeframeSeconds, refs)
		if err != nil {
			return outbound.WindowCosts{}
		}
		return costs
	}
	now := time.Now()
	if costs, ok := cache.get(now); ok {
		return costs
	}
	costs, err := tracker.CostsInWindows(costTimeframeSeconds)
	if err != nil {
		return outbound.WindowCosts{}
	}
	cache.put(now, costs)
	return costs
}

// attachGroupCosts populates each top-level group's Costs map with the
// trailing-window cost for day/week/month/year. A regular project group gets
// its single project's cost; an orchestrator group — any group with a Type,
// Gas Town or a worker list (#2148) — gets the sum of the distinct project
// costs across every session beneath it (rigs span projects), counting a
// shared project once. An orchestrator group is never priced by its name: a
// worker pool named like a project has none of that project's sessions.
// PlanCosts gets the same on the plan basis while a plan price is known.
func attachGroupCosts(groups []*session.AgentGroup, costs outbound.WindowCosts) {
	for _, g := range groups {
		if g == nil {
			continue
		}
		g.Costs = groupCosts(g, costs.ByProject)
		if costs.PlanByProject != nil {
			g.PlanCosts = planGroupCosts(g, costs.PlanByProject)
		}
	}
}

// planGroupCosts is groupCosts on the plan basis. A window the group has a cost
// in but no share yet is a 0 here, not a gap: a client reads a gap as "no plan
// price" and would show the API token cost.
func planGroupCosts(g *session.AgentGroup, byTf map[string]map[string]float64) map[string]float64 {
	plan := make(map[string]float64, len(g.Costs))
	for tf := range g.Costs {
		plan[tf] = 0
	}
	maps.Copy(plan, groupCosts(g, byTf))
	return plan
}

// groupCosts is one group's trailing-window costs, nil when it has none.
func groupCosts(g *session.AgentGroup, byTf map[string]map[string]float64) map[string]float64 {
	var costs map[string]float64
	if g.Type != "" {
		costs = orchestratorGroupCosts(g, byTf)
	} else {
		costs = regularGroupCosts(g, byTf)
	}
	if len(costs) == 0 {
		return nil
	}
	return costs
}

// orchestratorGroupCosts sums the distinct project costs across every session
// beneath an orchestrator group (rigs span projects), counting a shared
// project once — the per-timeframe half of attachGroupCosts' orchestrator
// branch.
func orchestratorGroupCosts(g *session.AgentGroup, byTf map[string]map[string]float64) map[string]float64 {
	costs := make(map[string]float64, len(costTimeframeSeconds))
	projects := collectProjectNames(g)
	for tf := range costTimeframeSeconds {
		var sum float64
		for p := range projects {
			if v, ok := byTf[tf][p]; ok {
				sum += v
			}
		}
		if sum > 0 {
			costs[tf] = sum
		}
	}
	return costs
}

// regularGroupCosts returns a plain project group's own trailing-window
// costs, keyed by the group's name.
func regularGroupCosts(g *session.AgentGroup, byTf map[string]map[string]float64) map[string]float64 {
	costs := make(map[string]float64, len(costTimeframeSeconds))
	for tf := range costTimeframeSeconds {
		if v, ok := byTf[tf][g.Name]; ok {
			costs[tf] = v
		}
	}
	return costs
}

// collectProjectNames returns the distinct, non-empty ProjectNames of every
// agent under g — direct agents, agents in nested sub-groups (rigs), and their
// children. De-duped so a project shared by multiple orchestrator sessions is
// counted once.
//
// Caveat: trailing-window cost is keyed per-project, not per-session, so if a
// project has sessions both under the orchestrator and in a regular group, its
// whole windowed cost is attributed to the orchestrator total AND to that regular
// group — there's no per-session split to apportion. Acceptable for an
// at-a-glance orchestrator rollup.
func collectProjectNames(g *session.AgentGroup) map[string]struct{} {
	out := map[string]struct{}{}
	var walk func(agents []*session.Agent)
	walk = func(agents []*session.Agent) {
		for _, a := range agents {
			if a == nil || a.SessionState == nil {
				continue
			}
			if a.ProjectName != "" {
				out[a.ProjectName] = struct{}{}
			}
			walk(a.Children)
		}
	}
	walk(g.Agents)
	for _, sub := range g.Groups {
		for p := range collectProjectNames(sub) {
			out[p] = struct{}{}
		}
	}
	return out
}

// providerUnattributedKey is the reserved provider_costs bucket for cost
// rows whose session had no confirmed billing attribution (issue #1996).
// CostsInWindows/foldSessionWindows (core/adapters/outbound/filesystem/
// cost_timeframes.go) retain such rows under the empty string "" instead of
// dropping them — see foldSessionWindows' doc comment — and this is the key
// providerCostsByProvider below relabels "" to, so that spend stays visible
// in the per-provider view instead of disappearing from it. The
// client-facing display label is "Unattributed" (deliberately not "unknown",
// which reads as a failure rather than as a state of knowledge — #1996's
// design decision); no wire field carries that label today, only this key —
// see #1996's report for which client surfaces do and do not render it.
//
// Must never equal a real provider ID: init() below panics at process
// startup if it ever does, so a future provider literally named
// "unattributed" fails the build loudly instead of silently merging its
// spend into this bucket. Verified with tools/mutate.sh, temporarily setting
// this constant to session.ProviderAnthropic: the package's test binary
// panicked during init before a single test ran (output pasted in #1996's
// PR/report), then the file was restored byte-for-byte.
const providerUnattributedKey = "unattributed"

func init() {
	if providerUnattributedKey == session.ProviderAnthropic || providerUnattributedKey == session.ProviderOpenAI {
		panic(fmt.Sprintf("providerUnattributedKey %q collides with a real provider ID — see its doc comment in handlers.go", providerUnattributedKey))
	}
}

// providerCostsByProvider inverts the tracker's timeframe→provider→USD map
// into the response shape providerKey→timeframe→USD (e.g.
// {"anthropic": {"day": 0.5, ...}}). A row with no confirmed billing
// attribution folds under providerUnattributedKey instead of being dropped
// (issue #1996): CostsInWindows/foldSessionWindows now retain such rows
// under the empty-string key precisely so this function can relabel rather
// than lose them. The project total (attachGroupCosts, driven by byProject)
// already counts this spend, so the per-provider total returned here must
// sum to the same figure for every timeframe — see
// TestProviderCostsByProvider_UnattributedBucketPreservesTotal.
// Returns nil when there's nothing to report so the field is omitted.
func providerCostsByProvider(byTf map[string]map[string]float64) map[string]map[string]float64 {
	if byTf == nil {
		return nil
	}
	out := make(map[string]map[string]float64)
	for tf, perProvider := range byTf {
		for provider, v := range perProvider {
			key := provider
			if key == "" {
				key = providerUnattributedKey
			}
			m := out[key]
			if m == nil {
				m = make(map[string]float64, len(costTimeframeSeconds))
				out[key] = m
			}
			m[tf] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
