package services

import (
	"sync"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// AccountBinder stamps a session's rate-limit snapshot with the account it is
// confirmed against (#2095).
type AccountBinder struct {
	readers map[string]outbound.SessionAccountReader
	store   outbound.HomeAccountStore
	log     outbound.Logger
	now     func() time.Time

	mu sync.Mutex
	// homes is nil until the first homeFor loads it from the store.
	homes map[string]session.HomeAccount
}

// NewAccountBinder builds a binder. readers is keyed by adapter name; now may
// be nil.
func NewAccountBinder(readers map[string]outbound.SessionAccountReader, store outbound.HomeAccountStore, log outbound.Logger, now func() time.Time) *AccountBinder {
	if now == nil {
		now = time.Now
	}
	return &AccountBinder{readers: readers, store: store, log: log, now: now}
}

// homeFor records obs against the tracked state of its home and returns the
// home's current account. A home is tracked from its first observation; the
// account is re-dated only when it CHANGES (an identical Ref with a newer
// mtime is the agent rewriting the file, not a switch).
func (b *AccountBinder) homeFor(obs outbound.HomeAccountObservation) session.HomeAccount {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadHomes()
	known, seen := b.homes[obs.Home]
	if seen && known.Ref == obs.Ref {
		return known
	}
	since := obs.ModTime
	if now := b.now().Unix(); since <= 0 || since > now {
		since = now
	}
	cur := session.HomeAccount{Ref: obs.Ref, Since: since}
	b.homes[obs.Home] = cur
	b.saveHomes()
	return cur
}

// loadHomes lazily loads the persisted homes on first use. The caller holds
// b.mu.
func (b *AccountBinder) loadHomes() {
	if b.homes != nil {
		return
	}
	b.homes = map[string]session.HomeAccount{}
	if b.store == nil {
		return
	}
	loaded, err := b.store.Load()
	if err != nil {
		b.log.LogError("account-binder", "", "load account-homes: "+err.Error())
		return
	}
	if loaded != nil {
		b.homes = loaded
	}
}

// saveHomes persists the homes. The caller holds b.mu.
func (b *AccountBinder) saveHomes() {
	if b.store == nil {
		return
	}
	if err := b.store.Save(b.homes); err != nil {
		b.log.LogError("account-binder", "", "save account-homes: "+err.Error())
	}
}

// sessionStart is the earliest time the session is known to have existed, 0
// when the transcript start cannot be read yet.
func sessionStart(state *session.SessionState, r outbound.SessionAccountReader) int64 {
	ts := r.TranscriptStart(state)
	if ts == 0 {
		return 0
	}
	if state.FirstSeen > 0 && state.FirstSeen < ts {
		return state.FirstSeen
	}
	return ts
}

// Reads reports whether the sessions of adapter can have an account at all.
func (b *AccountBinder) Reads(adapter string) bool {
	return b != nil && b.readers[adapter] != nil
}

// SessionStart is the earliest Unix time state is known to have existed, 0
// when that is unknown.
func (b *AccountBinder) SessionStart(state *session.SessionState) int64 {
	if !b.Reads(state.Adapter) {
		return 0
	}
	return sessionStart(state, b.readers[state.Adapter])
}

// Stamp binds state to its home's account (when the rule allows) and stamps
// the session's rate-limit snapshot with the account it is confirmed against.
// It replaces the snapshot with a copy rather than mutating it: the pointer
// may be shared with the metrics collector's cache. A nil binder is a no-op,
// as is any adapter without a reader.
func (b *AccountBinder) Stamp(state *session.SessionState) {
	if b == nil || state == nil {
		return
	}
	r := b.readers[state.Adapter]
	if r == nil {
		return
	}
	obs, ok := r.ReadHomeAccount(state)
	if !ok {
		// Not allowed to look (or nothing to look at). The binding is
		// serialized with the session, so a bound session becomes permanently
		// unconfirmed (no ref kept anywhere, no re-bind after a re-grant: a
		// switch made while we could not look is unobservable). An undecided
		// binding stays undecided. The snapshot is scrubbed either way.
		if state.AccountBinding != nil && state.AccountBinding.Ref != "" {
			state.AccountBinding = &session.AccountBinding{Decided: true}
		}
		stampSnapshot(state, session.AccountBinding{}, obs, r.Provider())
		return
	}
	home := b.homeFor(obs)

	binding := session.AccountBinding{}
	if state.AccountBinding != nil {
		binding = *state.AccountBinding
	}
	var start int64
	if !binding.Decided {
		start = sessionStart(state, r)
		if start == 0 {
			// Transcript start unreadable: stay undecided and retry, rather
			// than guessing from FirstSeen alone.
			stampSnapshot(state, session.AccountBinding{}, obs, r.Provider())
			return
		}
	}
	// Advance ignores start once the binding is decided.
	binding = binding.Advance(home, start, b.now().Unix())
	state.AccountBinding = &binding
	stampSnapshot(state, binding, obs, r.Provider())
}

// PlanAccountOf returns the subscription state runs on right now, zero when it
// has no confirmed one or something shows that another way of paying is in use.
// parent is the session state is a subagent of, nil for none.
func (b *AccountBinder) PlanAccountOf(state, parent *session.SessionState) session.PlanAccount {
	if !b.Reads(state.Adapter) || state.AccountBinding == nil {
		return session.PlanAccount{}
	}
	provider := b.readers[state.Adapter].Provider()
	if !paidByPlan(state, parent, provider) {
		return session.PlanAccount{}
	}
	return session.PlanAccount{Provider: provider, Ref: state.AccountBinding.RefAt(b.now().Unix())}
}

// paidByPlan reports whether a session in a home logged in at provider uses
// that login's subscription. A login says nothing about that by itself: an API
// key, Bedrock or Vertex can pay while it stays in place.
func paidByPlan(state, parent *session.SessionState, provider string) bool {
	m := state.Metrics
	switch {
	case m != nil && m.RateLimit != nil && m.RateLimit.Provider != "":
		return m.RateLimit.Provider == provider // MergeMetrics keeps a reading
	case provider != session.ProviderAnthropic:
		// Codex writes its quota in the same event as its usage
		// (codex/parser_ratelimit.go).
		return false
	case state.Route != nil && state.Route.Status == session.RouteObserved:
		return false
	case m != nil && m.BillingArrangement == session.BillingArrangementBYOK:
		return false
	case parent != nil && parent.Adapter == state.Adapter:
		return paidByPlan(parent, nil, provider)
	}
	// Claude Code reports its quota to the statusline of a terminal session
	// only. A -p session on an API key looks the same and is counted too.
	return true
}

// stampSnapshot replaces the session's rate-limit snapshot with a copy carrying
// the account binding confirms for the reading's sample time.
//
// A snapshot stamped with another provider than the home's login (provider)
// is left untouched, scrub included: the login confirms nothing about it,
// and its ref and product are that provider's own. A Claude Code session
// routed to Z.ai carries a Z.ai account-API snapshot (issue #2010), and
// before this guard the binder wrote the Anthropic account id onto it and
// replaced its product — TestAccountBinder_LeavesAnotherProvidersSnapshotAlone
// was run red against that code. An unstamped snapshot (Provider "", a row
// written before #1994) is still stamped, as before.
func stampSnapshot(state *session.SessionState, binding session.AccountBinding, obs outbound.HomeAccountObservation, provider string) {
	if state.Metrics == nil || state.Metrics.RateLimit == nil {
		return
	}
	if p := state.Metrics.RateLimit.Provider; p != "" && p != provider {
		return
	}
	cp := *state.Metrics.RateLimit
	cp.ConfirmedAccountRef = binding.RefAt(cp.SampledAt)
	// Product only ever travels with a non-empty ref (wire contract). The
	// claude statusline snapshot carries none of its own (grep Product in
	// claudecode/statusline.go: no match), so clearing it here only drops a
	// value this binder stamped on a snapshot MergeMetrics carried forward.
	cp.Product = ""
	if cp.ConfirmedAccountRef != "" && cp.ConfirmedAccountRef == obs.Ref {
		cp.Product = obs.Product
	}
	state.Metrics.RateLimit = &cp
	if cp.ConfirmedAccountRef == "" {
		state.Metrics.ModelLimits = nil // they were the account's (#2410)
	}
}
