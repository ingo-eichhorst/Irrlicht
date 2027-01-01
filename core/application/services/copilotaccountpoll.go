// copilotaccountpoll.go is issue #2011's composition of the AccountPoller with
// the GitHub Copilot plan endpoint (core/adapters/outbound/copilotaccountapi).
package services

import (
	"context"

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
// parses it. SampledAt is the time of the fetch, also for a cached reading. What
// it returns without a current reading is refreshPlan's to say.
func CopilotAccountRefresh(ctx context.Context, req CopilotAccountRefreshRequest) (*session.RateLimitSnapshot, error) {
	return refreshPlan(ctx, req.Poller, PollRequest{
		Key:            CopilotAccountQuotaKey(),
		SessionID:      req.SessionID,
		Granted:        req.Granted,
		Resolver:       req.Resolver,
		Transport:      req.Transport,
		DestinationKey: copilotaccountapi.DestinationKey,
		Auth:           copilotaccountapi.Auth(),
	}, "the Copilot plan", copilotaccountapi.BuildSnapshot)
}
