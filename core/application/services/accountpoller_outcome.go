package services

import (
	"errors"
	"time"

	"irrlicht/core/ports/outbound"
)

// Observation is what one AccountQuotaKey's most recent poll produced.
//
// HasValue distinguishes "never published" from "published a zero/empty
// body" — the same shape issue #2005's fixture protects one layer over
// (tools/lib/pi-provider-absent-not-confirmed-mutations_test.sh: absent must
// never read as confirmed). FetchedAt is set ONLY by a successful poll
// (publish) and is never touched by a failure (recordFailure) — that is what
// keeps a stale value's "original observation time" original across
// repeated failures, per #2003 §1.4.
type Observation struct {
	HasValue      bool
	Body          []byte
	FetchedAt     time.Time // set only by publish; untouched by recordFailure
	Stale         bool      // true once a poll has failed since the value in Body was fetched
	LastAttempt   time.Time // the most recent poll attempt, success or failure
	FailureReason string    // the most recent failure's classification; "" once a poll succeeds

	// RefusedAt is when the destination first refused the credential
	// (QuotaFailureAuthRejected) since the last success, and zero when it has
	// not. FailureReason names only the latest failure, so one network error
	// would hide a refusal that still stands, for as long as the backoff lasts
	// (issue #2009).
	RefusedAt time.Time

	// CredentialRef names the credential Body was fetched with, when the
	// resolver that served that fetch is a CredentialIdentifier; "" otherwise.
	// Set only by publish, together with Body, so a caller can tell which key
	// a reading belongs to without assuming it is the key it asked with
	// (issue #2009).
	CredentialRef string
}

// cloneObservation returns o with Body copied into a fresh backing array
// (nil Body stays nil — nothing to copy, and a non-nil empty clone would
// wrongly change HasValue's "no value" reading for a zero Observation).
func cloneObservation(o Observation) Observation {
	if o.Body == nil {
		return o
	}
	o.Body = append([]byte(nil), o.Body...)
	return o
}

// CredentialFeedback is implemented by a CredentialResolver that wants to
// know what the destination made of the credential it served
// (GrantCredentialCache, issue #2062). doFetch calls it once per fetch that
// ran: CredentialRejected when the transport, or PollRequest.CheckBody,
// classified the answer as QuotaFailureAuthRejected, CredentialAccepted when
// neither returned an error. A cached reading or a backoff tick runs no fetch
// and reports neither.
type CredentialFeedback interface {
	CredentialRejected()
	CredentialAccepted()
}

// reportCredentialOutcome tells resolver, when it is a CredentialFeedback,
// what the fetch's fetchErr says about the credential it served.
func reportCredentialOutcome(resolver outbound.CredentialResolver, fetchErr error) {
	f, ok := resolver.(CredentialFeedback)
	if !ok {
		return
	}
	var qerr *outbound.QuotaError
	switch {
	case fetchErr == nil:
		f.CredentialAccepted()
	case errors.As(fetchErr, &qerr) && qerr.Reason == outbound.QuotaFailureAuthRejected:
		f.CredentialRejected()
	}
}

// backoffFor returns the retry delay after consecutiveFails failures in a
// row, doubling from pollFailureBackoff up to pollFailureBackoffCeiling.
func backoffFor(consecutiveFails int) time.Duration {
	d := pollFailureBackoff
	for i := 1; i < consecutiveFails; i++ {
		if d >= pollFailureBackoffCeiling {
			return pollFailureBackoffCeiling
		}
		d *= 2
	}
	if d > pollFailureBackoffCeiling {
		return pollFailureBackoffCeiling
	}
	return d
}

// completeInflight is the single place doFetch's three outcomes
// (recordFailure/publish/notPublished) land — and the guard that stops a
// completion racing a Revoke from resurrecting the entry Revoke just
// deleted. It confirms the cache's CURRENT entry for key is still the exact
// one myInflight was issued against (by pointer identity) before running
// mutate; if the entry is gone (Revoke deleted it) or now belongs to a
// different, newer inflight fetch, this completion is stale and is
// discarded — nothing is written, and the zero Observation is returned.
// Without this check, recordFailure's OWN "create if missing" branch would
// otherwise recreate exactly the entry Revoke just deleted, one Revoke
// mid-flight scenario Poll's own admission checks cannot reach because they
// only run at the START of Poll, not at completion — measured directly:
// TestAccountPoller_RevokeCancelsInFlightRequest failed with "expected
// Revoke to wipe the cache entry entirely" before this guard existed.
func (p *AccountPoller) completeInflight(key AccountQuotaKey, myInflight *inflightPoll, mutate func(e *pollEntry)) Observation {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.cache[key]
	if e == nil || e.inflight != myInflight {
		return Observation{}
	}
	mutate(e)
	e.inflight = nil
	return e.obs
}

// recordFailure records a classified failure for key, retaining whatever
// value was already cached (marking it Stale, never touching its Body or
// FetchedAt) rather than overwriting it with anything derived from this
// failure.
//
// The "no prior success" case — where completeInflight's e.obs is still its
// zero value — is deliberately left there (HasValue: false, Body: nil): this
// is the entire guard tools/lib/provapi-no-zero-on-401-mutations_test.sh
// mutates away, by making that case manufacture a HasValue:true empty
// Observation instead, which is exactly an auth failure "publishing a zero
// usage" (#2003 §1.4).
func (p *AccountPoller) recordFailure(key AccountQuotaKey, inflight *inflightPoll, reason outbound.QuotaFailureReason) Observation {
	return p.completeInflight(key, inflight, func(e *pollEntry) {
		now := p.now()
		e.obs.LastAttempt = now
		e.obs.FailureReason = string(reason)
		if reason == outbound.QuotaFailureAuthRejected && e.obs.RefusedAt.IsZero() {
			e.obs.RefusedAt = now
		}
		if e.obs.HasValue {
			e.obs.Stale = true
		}
		e.consecutiveFails++
		e.nextAllowedAt = now.Add(backoffFor(e.consecutiveFails))
	})
}

// publish records a successful fetch, replacing whatever was cached (a
// success always supersedes a prior stale/failed state) and resetting the
// backoff.
func (p *AccountPoller) publish(key AccountQuotaKey, inflight *inflightPoll, body []byte) Observation {
	return p.completeInflight(key, inflight, func(e *pollEntry) {
		now := p.now()
		e.obs = Observation{HasValue: true, Body: body, FetchedAt: now, LastAttempt: now, CredentialRef: inflight.credentialRef}
		e.consecutiveFails = 0
		e.nextAllowedAt = time.Time{}
	})
}

// notPublished returns key's current cached state without modifying it —
// used when a fetch succeeded but consent was revoked before publish, so the
// revocation itself (not this fetch) owns whatever the cache holds.
func (p *AccountPoller) notPublished(key AccountQuotaKey, inflight *inflightPoll) Observation {
	return p.completeInflight(key, inflight, func(*pollEntry) {
		// Nothing to mutate: e.obs is returned exactly as completeInflight
		// found it (still owned by this inflight, or the guard above would
		// already have refused).
	})
}
