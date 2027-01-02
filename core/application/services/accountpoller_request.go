package services

import (
	"errors"
	"math"
	"time"

	"irrlicht/core/ports/outbound"
)

// AccountQuotaKey identifies one account-quota polling bucket. It mirrors
// quotainherit.go's own (differently-scoped) AccountKey — Provider plus a
// confirmed account id — with one addition, Scope: issue #2003 §1.4 requires
// deduplication "by confirmed account AND quota scope" because a single
// account can carry more than one billable product (a base plan and a
// metered add-on, for example), and those must never share one poll result.
// Named distinctly (not AccountKey) only because that identifier is already
// taken in this package by quotainherit.go's rate-limit-inheritance key,
// which this type shares no fields or call sites with.
//
// There is no empty-Account sentinel, for the same reason quotainherit.go's
// AccountKey has none: an empty Account is simply unconfirmed, and Poll
// refuses to act on it rather than treating it as a key any two unconfirmed
// callers could collide on.
type AccountQuotaKey struct {
	Provider string
	Account  string
	Scope    string
}

// CredentialIdentifier is implemented by a CredentialResolver that can name
// the credential it resolves with an opaque reference that is no part of the
// secret (routedkey.Credential.Ref).
type CredentialIdentifier interface {
	CredentialRef() string
}

var (
	// errUnknownAccount is returned when Poll is asked to act on a key with
	// no confirmed account — #2003 §6's "a session whose account identity is
	// unknown: no poll, and no shared result". No cache entry is read or
	// written for this key.
	errUnknownAccount = errors.New("accountpoller: refusing to poll — no confirmed account")

	// errNotGranted is returned whenever the caller's permission is not
	// currently granted (pending, denied, or revoked look identical to Poll
	// — #2003 §1.1: "a pending permission permits nothing; a denied
	// permission permits nothing"). No credential is read and no request is
	// sent.
	errNotGranted = errors.New("accountpoller: permission not granted — no credential read, no request sent")

	// errRevokedBeforePublish is returned when a fetch that started while
	// granted completed successfully, but the permission was no longer
	// granted by the time the result would have been published. The result
	// is discarded — see doFetch's final Granted() check, which is what
	// tools/lib/provapi-revoke-blocks-publish-mutations_test.sh mutates away.
	errRevokedBeforePublish = errors.New("accountpoller: permission revoked before the result could be published — discarded")

	// errMisconfiguredRequest is returned when req.Resolver or req.Transport
	// is nil — a caller wiring bug, not a network condition. Checked
	// explicitly (found by review, #2003) rather than left to surface as a
	// nil-pointer panic inside doFetch, even though runDoFetch's recover
	// would also catch that: this is the cheap, immediate case, distinct
	// from a genuine panic inside a real Resolver/Transport implementation.
	errMisconfiguredRequest = errors.New("accountpoller: PollRequest.Resolver and PollRequest.Transport must both be set")
)

// PollRequest is one caller's ask to poll AccountQuotaKey Key, bundling exactly
// the axes #2003 §1.3 requires kept separate: a credential resolver
// (location), a transport (destination + wire format), and Auth
// (authentication method) are independent, swappable inputs — a provider
// ticket assembles them, the poller never constructs any of them itself.
type PollRequest struct {
	Key AccountQuotaKey

	// SessionID is the CALLING session's id, carried through to
	// outbound.AccountQuotaRequest for attribution/logging only. It plays no
	// part in Key and must never be used to key the cache — that is exactly
	// what tools/lib/provapi-cache-key-account-mutations_test.sh mutates
	// Poll's key construction to do, and the "ten sessions, one poll" test is
	// what catches it.
	SessionID string

	// Granted reports whether the caller's permission is CURRENTLY granted.
	// Poll calls it at admission (before any credential read) and again
	// immediately before publishing a successful result, so a revoke that
	// lands after admission but before the response arrives still stops the
	// publish. Required; a nil Granted is treated as "never granted".
	Granted func() bool

	Resolver       outbound.CredentialResolver
	Transport      outbound.AccountQuotaTransport
	DestinationKey string
	Auth           outbound.AuthMethod

	// CheckBody, when set, says whether a 2xx answer is one, for a provider
	// that reports a refusal in the body of a 200 (MiniMax, issue #2010). An
	// error is that fetch's failure, exactly as if Transport had returned it:
	// it backs off, keeps the earlier value and carries the
	// outbound.QuotaError's reason. nil takes every 2xx as a success. The
	// error's text must repeat nothing from the body but a status code.
	CheckBody func(body []byte) error

	// MinInterval is the least time between two fetches, whether the first one
	// worked or not, for a source that is asked less often than pollFreshWindow and
	// the backoff would (issues #2366 and #2380). Within it Poll serves what it has,
	// however old. Zero leaves those two alone in charge.
	MinInterval time.Duration
}

// onlyOnce is the MinInterval of an account that nobody uses at the moment: Poll
// fetches if it has not tried yet since the daemon started or the key was revoked or
// forgotten, and not again.
const onlyOnce = time.Duration(math.MaxInt64)

// cacheKeyFor is the ONLY place that decides what key admits req into the
// cache/dedup map — every call in Poll and doFetch threads its RESULT
// through rather than re-deriving one, so there is exactly one place this
// property can break. It returns req.Key (the confirmed account/scope the
// caller was ADMITTED under) verbatim, never req.SessionID, which
// PollRequest carries for attribution/logging only (issue #2003 §1.4: "more
// sessions ... must not multiply account API calls" — that only holds if the
// cache is keyed by account, not by the session asking). Keying by session
// instead is exactly
// tools/lib/provapi-cache-key-account-mutations_test.sh's mutation, caught
// by TestAccountPoller_TenSessionsOneConfirmedAccountIsOnePoll (ten distinct
// sessions would then produce ten distinct keys instead of one).
func cacheKeyFor(req PollRequest) AccountQuotaKey {
	return req.Key
}
