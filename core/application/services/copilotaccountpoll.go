// copilotaccountpoll.go is issue #2011's composition of the AccountPoller with
// the GitHub Copilot plan endpoint (core/adapters/outbound/copilotaccountapi).
package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"irrlicht/core/adapters/outbound/copilotaccountapi"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// CopilotAccountQuotaKey is the one key the Copilot plan is polled under, so a
// daemon makes one poll however many sessions it watches. The account is "the
// login gh stores": the credential is read once per grant and daemon run
// (again only after a refused login) and names no account,
// and a revoke drops both it and the reading (copilotaccountapi_effects.go).
func CopilotAccountQuotaKey() AccountQuotaKey {
	return AccountQuotaKey{
		Provider: session.ProviderGitHubCopilot,
		Account:  "gh-login",
		Scope:    copilotaccountapi.DestinationKey,
	}
}

// CopilotAccountRefreshRequest is one CopilotAccountRefresh call. SessionID is
// the session it is made for, carried for attribution only.
type CopilotAccountRefreshRequest struct {
	Poller    *AccountPoller
	Resolver  outbound.CredentialResolver
	Transport outbound.AccountQuotaTransport
	Granted   func() bool
	SessionID string
}

// CopilotAccountRefresh polls the plan, or serves the cached reading, and
// parses it. SampledAt is the time of the fetch, also for a cached reading.
//
// With nothing to serve it returns (nil, err), never a zero reading. An answer
// the parser refuses is such an error, marked errResponseRefused. A fetch that
// fails after an earlier success returns that reading with RetrievalFailure set,
// beside the error.
func CopilotAccountRefresh(ctx context.Context, req CopilotAccountRefreshRequest) (*session.RateLimitSnapshot, error) {
	const what = "the Copilot plan"
	obs, err := req.Poller.Poll(ctx, PollRequest{
		Key:            CopilotAccountQuotaKey(),
		SessionID:      req.SessionID,
		Granted:        req.Granted,
		Resolver:       req.Resolver,
		Transport:      req.Transport,
		DestinationKey: copilotaccountapi.DestinationKey,
		Auth:           copilotaccountapi.Auth(),
	})
	// A revoke during the fetch hands back the reading the poller held
	// (AccountPoller.notPublished). A revoked refresh returns nothing.
	if !req.Granted() {
		return nil, errors.New("services: " + what + ": the permission is not granted")
	}
	if !obs.HasValue {
		switch {
		case err != nil:
			return nil, fmt.Errorf("services: polling %s: %w", what, err)
		case obs.FailureReason != "":
			return nil, fmt.Errorf("services: %s is not available: %s", what, obs.FailureReason)
		default:
			return nil, errors.New("services: " + what + " is not available yet")
		}
	}
	return snapshotFromObservation(obs, err, what, func(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
		snap, err := copilotaccountapi.BuildSnapshot(body, fetchedAt)
		return snap, refusal(err)
	})
}
