// routedaccountpoll.go is the provider-neutral poll of a routed account: the
// composition of the daemon-wide AccountPoller with one provider's parser,
// under the key of the session's own settings file. Extracted from the Z.ai
// integration (issue #2010) for issue #2009, so that a provider is a
// routedAccount declaration plus its adapter package.
package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// routedAccount declares one provider whose account reading is bound to a
// session by the session's observed route.
type routedAccount struct {
	// key names the provider, its adapter package and the hosts a route may
	// name.
	key routedkey.Provider
	// label names the reading in log and error text: "Z.ai quota".
	label string
	// logComponent is the sweep's component name in the log.
	logComponent string
	// read polls whatever the provider's reading needs through p and builds
	// it. A provider with several destinations calls p more than once.
	read func(ctx context.Context, p routedPoll) (routedReading, error)
}

// routedReading is what a routedAccount.read produced. snapshot is nil when
// there is no reading, never a zero one.
type routedReading struct {
	snapshot *session.RateLimitSnapshot
	// arrangement is the session.BillingArrangement* the provider's evidence
	// establishes for this key's requests. It is read only for a snapshot
	// carrying Credits, and "" there attaches nothing (session.BalanceCovers).
	arrangement string
	// notCovered says, for the log, why arrangement is not the provider's own
	// credits. Optional; without it the log names the arrangement.
	notCovered string
}

// routedDestination is one of a provider's reviewed destinations with the
// parser of its response.
type routedDestination struct {
	key   string
	auth  outbound.AuthMethod
	build func(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error)
	// check is PollRequest.CheckBody, nil for a provider whose failures have a
	// status of their own.
	check func(body []byte) error
}

// routedAccountQuotaKey is the one function that decides the AccountQuotaKey
// a routed poll is admitted under: scoped to the CREDENTIAL, by the key's
// salted in-memory fingerprint (routedkey.Reader).
//
// Not session-scoped: two sessions sending the same key are billed alike and
// share one poll and one reading. Never provider-wide: two different keys
// never share, even when they belong to one account. Neither Z.ai's response
// (#2010 probe comment §1) nor DeepSeek's documented one carries an account
// identifier, so nothing could show that they do. OpenRouter's does, but it is
// dropped at the parser, and two OpenRouter keys have limits of their own.
// The scope is the destination's key, so one key polled at two regions of a
// provider (MiniMax, #2010) is two polls.
// This is #1977 §3.2's credential identity, not an account identity.
// tools/lib/zai-coding-plan-mutations_test.sh (S1) and
// tools/lib/deepseek-balance-sweep-mutations_test.sh (D2) collapse this to a
// fixed Account and require each provider's different-keys test to go red.
func routedAccountQuotaKey(provider, scope, fingerprint string) AccountQuotaKey {
	return AccountQuotaKey{
		Provider: provider,
		Account:  "credential:" + fingerprint,
		Scope:    scope,
	}
}

// resolvedCredential hands the poller a key the sweep has already read. The
// key is read once per sweep per session from the session's settings file
// (routedkey.Reader), because its fingerprint decides the poll key before the
// poller can be asked anything.
type resolvedCredential struct{ cred routedkey.Credential }

func (r resolvedCredential) Resolve(context.Context) (outbound.Credential, error) {
	return r.cred.Key, nil
}

// CredentialRef implements CredentialIdentifier, so an Observation says which
// key its body was fetched with.
func (r resolvedCredential) CredentialRef() string { return r.cred.Ref() }

// routedPoll polls one provider's destinations under one session's key.
type routedPoll struct {
	account   *routedAccount
	poller    *AccountPoller
	transport outbound.AccountQuotaTransport
	granted   func() bool
	sessionID string
	cred      routedkey.Credential
	// ownLogin says that cred is an agent's own login. Once the provider refuses
	// it, its last reading is not shown any more (#2396). A settings file's key
	// keeps it, marked (#2010).
	ownLogin bool
	// polled, when set, is told every poll key used, so the sweep can forget
	// the ones no session uses any more.
	polled func(AccountQuotaKey)
}

// observe polls d, or reads its cached observation. A failure with no earlier
// success is an error and an Observation without a value, which still says how
// and when the poll failed. Without the permission it is an
// error and a zero Observation, also when the permission goes away while the
// request runs. A failure after an earlier success returns that observation,
// marked Stale, with the error on the attempt that failed and nil while the
// poller backs off; not so for a refused login of an agent (ownLogin), which has
// no value any more.
func (p routedPoll) observe(ctx context.Context, d routedDestination) (Observation, error) {
	if p.cred.Fingerprint == "" || p.cred.Key.IsZero() {
		return Observation{}, fmt.Errorf("services: polling the %s needs a resolved credential", p.account.label)
	}
	key := routedAccountQuotaKey(p.account.key.ID, d.key, p.cred.Fingerprint)
	if p.polled != nil {
		p.polled(key)
	}
	obs, err := p.poller.Poll(ctx, PollRequest{
		Key:            key,
		SessionID:      p.sessionID,
		Granted:        p.granted,
		Resolver:       resolvedCredential{cred: p.cred},
		Transport:      p.transport,
		DestinationKey: d.key,
		Auth:           d.auth,
		CheckBody:      d.check,
	})
	if errors.Is(err, errNotGranted) || errors.Is(err, errRevokedBeforePublish) {
		obs = Observation{}
	}
	if err != nil && !(obs.HasValue && obs.Stale) {
		return Observation{FailureReason: obs.FailureReason, LastAttempt: obs.LastAttempt, RefusedAt: obs.RefusedAt}, fmt.Errorf("services: polling the %s: %w", p.account.label, err)
	}
	if !obs.HasValue {
		if obs.FailureReason != "" {
			return obs, fmt.Errorf("services: %s not available: %s", p.account.label, obs.FailureReason)
		}
		return obs, fmt.Errorf("services: %s not available yet", p.account.label)
	}
	// RefusedAt and not FailureReason: a network error after the refusal does not
	// make the login a good one again.
	if p.ownLogin && !obs.RefusedAt.IsZero() {
		return Observation{FailureReason: obs.FailureReason, LastAttempt: obs.LastAttempt, RefusedAt: obs.RefusedAt}, fmt.Errorf("services: %s not available: %s", p.account.label, outbound.QuotaFailureAuthRejected)
	}
	return obs, err
}

// snapshot polls d and parses it: SampledAt is the observation's own
// FetchedAt, a failure with no earlier success returns (nil, err) and never a
// zero-value snapshot, and a failure after an earlier success returns that
// reading marked with RetrievalFailure alongside the error, keeping its
// original time.
//
// A balance its parser scoped to the key (BalanceScopeAPIKey) is stamped with
// the key its body was fetched with, which is the observation's CredentialRef and deliberately not p.cred: the sweep compares
// it with the session's own key through session.BalanceCovers, and taking
// both sides from p.cred would make that comparison true by construction.
func (p routedPoll) snapshot(ctx context.Context, d routedDestination) (*session.RateLimitSnapshot, error) {
	obs, err := p.observe(ctx, d)
	if !obs.HasValue {
		return nil, err
	}
	snap, err := p.poller.snapshot(obs, err, "the "+p.account.label, d.build)
	if snap != nil && snap.Credits != nil && snap.QuotaScope == session.BalanceScopeAPIKey {
		snap.QuotaID = obs.CredentialRef
	}
	return snap, err
}

// errResponseRefused marks a response the provider sent and its parser
// refused to turn into a reading (refusal), as opposed to a reading that
// could not be retrieved.
var errResponseRefused = errors.New("response refused")

// refusal marks err, when it is one, as errResponseRefused without changing
// its text.
func refusal(err error) error {
	if err == nil {
		return nil
	}
	return refusedError{err}
}

type refusedError struct{ error }

func (e refusedError) Unwrap() error      { return e.error }
func (refusedError) Is(target error) bool { return target == errResponseRefused }
