// Package services — accountpoller.go is issue #2003's daemon-wide poller:
// the one reviewed way irrlicht polls a provider's account-quota endpoint,
// shared across every provider adapter rather than one poller per adapter.
// The triage comment on #2003 settles this design point directly: §1.4's
// "more sessions and more dashboard refreshes must not multiply account API
// calls" requires deduplication across every session that shares a confirmed
// account, and a per-provider poller cannot see another provider's sessions
// to deduplicate against — so there is exactly one AccountPoller per daemon,
// constructed once and shared by every provider adapter's polling calls.
//
// This ticket adds no real provider — every credential resolver, transport,
// and permission wiring below is exercised in tests against a local stub
// server (core/adapters/outbound/accountquota) and a fake consent gate
// (core/internal/contracttesting.ConsentGate). A later provider ticket
// (#2007 for Muse, per epic #1977 §10 work package B) supplies a real
// CredentialResolver, registers its FixedDestination(s), and calls Poll with
// a Granted func bound to PermissionService.Granted(adapterName,
// agent.AccountAPIPermissionKey) — see that constant's doc comment in
// core/domain/agent/permission.go for the permission-declaration shape this
// poller assumes.
package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"irrlicht/core/ports/outbound"
)

const (
	// pollFreshWindow is how long a successful observation is served without
	// a new Fetch — the mechanism behind "more dashboard refreshes must not
	// multiply account API calls" (#2003 §1.4) for the single-caller case;
	// the in-flight join below (pollEntry.inflight) is the mechanism for the
	// concurrent-callers case. Not a measured probe cost — a deliberate,
	// generous window chosen so a quota chip a user reloads repeatedly
	// doesn't re-poll a provider's account API every reload.
	pollFreshWindow = 5 * time.Minute

	// pollFailureBackoff is the minimum spacing between Fetch attempts
	// immediately after a failure, doubling per consecutive failure up to
	// pollFailureBackoffCeiling — #2003 §1.4's "retry ceiling". Deliberate
	// choices, not measured probe costs.
	pollFailureBackoff        = 30 * time.Second
	pollFailureBackoffCeiling = 30 * time.Minute
)

// inflightPoll is the join point for every caller that asks for the same
// AccountQuotaKey while a fetch is already in progress — the mechanism behind
// #2003 §1.4's "ten sessions on one confirmed account: one poll, not ten".
// The leader (the caller that found no inflight and started one) runs
// doFetch and populates obs/err before closing done; every other caller
// blocks on done and returns the identical result.
type inflightPoll struct {
	done   chan struct{}
	obs    Observation
	err    error
	cancel context.CancelFunc
	// credentialRef is the leader's resolver's CredentialRef, for publish.
	// Written before the fetch starts and read only by the leader.
	credentialRef string
}

// pollEntry is one AccountQuotaKey's cached state.
type pollEntry struct {
	obs              Observation
	consecutiveFails int
	nextAllowedAt    time.Time // zero = no backoff in effect
	inflight         *inflightPoll
}

// AccountPoller is the single daemon-wide poller instance — see the package
// header for why there is exactly one per daemon.
type AccountPoller struct {
	mu    sync.Mutex
	cache map[AccountQuotaKey]*pollEntry

	// recordQuota takes the fresh readings of a plan (#2378), from snapshot.
	// OpenRouter's do not get there: a balance has no allowance window.
	recordQuota QuotaRecorder

	// now is overridable so tests can drive pollFreshWindow/backoff without
	// a real wall-clock wait.
	now func() time.Time
}

// NewAccountPoller returns an AccountPoller ready to serve every provider
// adapter's Poll calls.
func NewAccountPoller() *AccountPoller {
	return &AccountPoller{cache: map[AccountQuotaKey]*pollEntry{}, now: time.Now}
}

// SetQuotaRecorder wires where the polled quota readings are kept (#2378). nil
// (the default) keeps none. Call before the first Poll.
func (p *AccountPoller) SetQuotaRecorder(r QuotaRecorder) {
	p.recordQuota = r
}

// Poll returns the current Observation for req.Key, fetching a fresh one
// when needed (and permitted) or joining an in-flight fetch another caller
// already started for the identical key.
func (p *AccountPoller) Poll(ctx context.Context, req PollRequest) (Observation, error) {
	obs, err := p.poll(ctx, req)
	// Clone Body before it ever crosses back out of the poller: every
	// return path below can hand the SAME cached/in-flight Observation to
	// more than one caller (the freshness-window hit, and every follower
	// joining one inflight), so without this every caller shares one
	// backing array with the cache itself and with each other. Found by
	// review (#2003): TestAccountPoller_PollNeverAliasesTheCachedBody
	// mutates this away and confirms two Poll calls' Body slices alias.
	return cloneObservation(obs), err
}

// poll is Poll's actual logic, split out so the exported entry point can
// apply cloneObservation to every return path uniformly rather than at each
// one individually.
func (p *AccountPoller) poll(ctx context.Context, req PollRequest) (Observation, error) {
	if req.Key.Account == "" {
		return Observation{}, errUnknownAccount
	}
	if req.Granted == nil || !req.Granted() {
		return Observation{}, errNotGranted
	}
	if req.Resolver == nil || req.Transport == nil {
		// Cheap, explicit refusal for the two dependencies doFetch cannot
		// run without — found by review alongside the panic-recovery below:
		// a nil Resolver/Transport is a caller wiring bug, not a network
		// condition, and catching it here needs no recover().
		return Observation{}, errMisconfiguredRequest
	}
	key := cacheKeyFor(req)

	p.mu.Lock()
	e := p.cache[key]
	if e == nil {
		e = &pollEntry{}
		p.cache[key] = e
	}
	now := p.now()

	if e.inflight != nil {
		inflight := e.inflight
		p.mu.Unlock()
		// select on the FOLLOWER's own ctx too, not just the leader's
		// inflight.done — found by review: an unconditional <-inflight.done
		// let a follower whose own context had already expired keep
		// blocking until the LEADER's fetch finished, ignoring a deadline
		// that was never the leader's to honor.
		// TestAccountPoller_FollowerHonorsItsOwnContext is what this closes.
		select {
		case <-inflight.done:
			return inflight.obs, inflight.err
		case <-ctx.Done():
			return Observation{}, ctx.Err()
		}
	}
	if e.obs.HasValue && now.Sub(e.obs.FetchedAt) < pollFreshWindow {
		obs := e.obs
		p.mu.Unlock()
		return obs, nil
	}
	if !e.nextAllowedAt.IsZero() && now.Before(e.nextAllowedAt) {
		obs := e.obs
		p.mu.Unlock()
		return obs, nil
	}

	if tried := !e.obs.LastAttempt.IsZero(); tried && (req.Idle || now.Sub(e.obs.LastAttempt) < req.MinInterval) {
		obs := e.obs
		p.mu.Unlock()
		return obs, nil
	}

	fetchCtx, cancel := context.WithCancel(ctx)
	inflight := &inflightPoll{done: make(chan struct{}), cancel: cancel}
	if id, ok := req.Resolver.(CredentialIdentifier); ok {
		inflight.credentialRef = id.CredentialRef()
	}
	e.inflight = inflight
	p.mu.Unlock()

	obs, err := p.runDoFetch(fetchCtx, req, key, inflight)
	inflight.obs, inflight.err = obs, err
	close(inflight.done)
	cancel()

	return obs, err
}

// runDoFetch wraps doFetch with a recover so a panic inside a PROVIDER's own
// CredentialResolver.Resolve or AccountQuotaTransport.Fetch — arbitrary,
// third-party-shaped code this poller does not control — cannot leave
// inflight.done permanently unclosed. Found by review (#2003): without this,
// every follower already waiting on <-inflight.done blocks forever, and
// because e.inflight is never cleared, every LATER caller for the same key
// joins the same dead inflight and hangs too — Revoke can delete the cache
// entry for a fresh caller afterward, but cannot rescue a follower already
// parked on the old inflight's channel.
// TestAccountPoller_PanicInDoFetchStillCompletesFollowers is what this closes.
func (p *AccountPoller) runDoFetch(ctx context.Context, req PollRequest, key AccountQuotaKey, inflight *inflightPoll) (obs Observation, err error) {
	defer func() {
		if r := recover(); r != nil {
			obs = p.recordFailure(key, inflight, outbound.QuotaFailureInternal)
			err = fmt.Errorf("accountpoller: panic in doFetch: %v", r)
		}
	}()
	return p.doFetch(ctx, req, key, inflight)
}

// doFetch performs the leader's actual credential resolve + transport fetch
// for one Poll call and records the result via completeInflight, which is
// what stops a completion racing a Revoke from resurrecting the entry
// Revoke just deleted (see completeInflight's doc comment). key is Poll's
// OWN cacheKeyFor(req) result, threaded through rather than recomputed, and
// inflight is this call's OWN inflightPoll — every completeInflight call
// (accountpoller_outcome.go) confirms the cache still points at exactly this
// inflight, under exactly this key, before writing anything.
func (p *AccountPoller) doFetch(ctx context.Context, req PollRequest, key AccountQuotaKey, inflight *inflightPoll) (Observation, error) {
	cred, err := req.Resolver.Resolve(ctx)
	if err != nil {
		// A resolver failure (missing/deleted credential file, a keychain
		// item that no longer exists, ...) is a permanent misconfiguration
		// a user needs to act on, not a transient network condition — found
		// by review: folding it into QuotaFailureNetwork gave it the same
		// doubling-backoff RETRY treatment and the same opaque "network"
		// reason as a real network blip, with no signal that re-entering a
		// credential (not waiting) is the fix.
		return p.recordFailure(key, inflight, outbound.QuotaFailureCredential), err
	}

	resp, err := req.Transport.Fetch(ctx, outbound.AccountQuotaRequest{
		DestinationKey: req.DestinationKey,
		Credential:     cred,
		Auth:           req.Auth,
		SessionID:      req.SessionID,
	})
	if err == nil && req.CheckBody != nil {
		err = req.CheckBody(resp.Body)
	}
	reportCredentialOutcome(req.Resolver, err)
	if err != nil {
		reason := outbound.QuotaFailureNetwork
		var qerr *outbound.QuotaError
		if errors.As(err, &qerr) {
			reason = qerr.Reason
		}
		return p.recordFailure(key, inflight, reason), err
	}

	// The final consent check before publishing (issue #2003 §1.1:
	// "[revocation must] prevent a later publication of a result that work
	// already produced"). A fetch that was admitted while granted can still
	// complete after a revoke arrives — Revoke's context cancellation
	// (below) closes most of that window, but a response that already
	// finished arriving races ahead of a cancellation in flight; this check
	// is what closes it regardless of that race. Removing it is exactly
	// tools/lib/provapi-revoke-blocks-publish-mutations_test.sh's mutation.
	if req.Granted == nil || !req.Granted() {
		return p.notPublished(key, inflight), errRevokedBeforePublish
	}

	return p.publish(key, inflight, resp.Body), nil
}

// Revoke cancels every in-flight fetch for provider and wipes every cached
// observation for it, across every account and scope. Issue #2003's
// high-level design declares one permission PER PROVIDER, covering the
// credential read and the egress together — so a revoke is scoped to
// "everything that permission covered", not to one account, because the
// daemon has no narrower unit to revoke against. A provider's own Remove
// closure calls this.
func (p *AccountPoller) Revoke(provider string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, e := range p.cache {
		if key.Provider != provider {
			continue
		}
		if e.inflight != nil {
			e.inflight.cancel()
		}
		delete(p.cache, key)
	}
}

// Forget cancels key's in-flight fetch, if any, and drops its cached
// observation — Revoke's shape for one key. A caller whose keys are scoped to
// something that ends (MuseAccountQuotaKey is per session) calls it when that
// thing ends, so the cache doesn't keep an entry for it forever.
func (p *AccountPoller) Forget(key AccountQuotaKey) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.cache[key]; e != nil && e.inflight != nil {
		e.inflight.cancel()
	}
	delete(p.cache, key)
}
