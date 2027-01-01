package main

import (
	"fmt"

	"irrlicht/core/adapters/inbound/agents/claudesettings"
	"irrlicht/core/adapters/outbound/accountquota"
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/ports/outbound"
)

// routedAccountProviders is every provider whose account reading is bound to
// a session by its observed route. The daemon builds their effects, consent
// rows and sweeps from this one list, in this order, so adding a provider is
// one entry here and its declaration in <provider>accountapi_effects.go.
var routedAccountProviders = []routedAccountProvider{
	zaiAccountProvider,
	minimaxAccountProvider,
	kimiAccountProvider,
	deepSeekAccountProvider,
	openRouterAccountProvider,
}

// routedAccountProvider declares one entry of routedAccountProviders: what
// the daemon needs, beyond the services sweep, to run it.
type routedAccountProvider struct {
	key routedkey.Provider
	// permission is the pseudo-adapter the provider's
	// agent.AccountAPIPermissionKey permission is declared on.
	permission string
	// declaration builds that permission's consent row.
	declaration func(apply, remove func() error) agent.Agent
	// destinations are every reviewed address the transport may reach.
	destinations []outbound.FixedDestination
	newReader    func(routedkey.EnvFileReader) (services.RoutedCredentialReader, error)
	newSweeper   func(services.RoutedAccountSweeperDeps) *services.RoutedAccountSweeper
}

// routedAccountAPI is one routed provider's daemon-side parts: the
// permission's effects and the poller, credential reader and transport its
// sweep polls through (museAccountAPI's shape).
type routedAccountAPI struct {
	Start, Stop func() error

	provider    routedAccountProvider
	poller      *services.AccountPoller
	credentials services.RoutedCredentialReader
	transport   outbound.AccountQuotaTransport
}

// routedAccountAPIs builds the production parts of every routed provider over
// the daemon's one poller.
func routedAccountAPIs(logger outbound.Logger, poller *services.AccountPoller) []routedAccountAPI {
	apis := make([]routedAccountAPI, 0, len(routedAccountProviders))
	for _, provider := range routedAccountProviders {
		apis = append(apis, routedAccountAPIEffects(provider, logger, poller))
	}
	return apis
}

// routedAccountSweepers builds the sweep of every one of apis; an entry is
// nil when that provider's parts could not be built.
func routedAccountSweepers(apis []routedAccountAPI, detector services.ProviderRateLimitWriter, repo outbound.SessionRepository, perms *services.PermissionService, logger outbound.Logger) []*services.RoutedAccountSweeper {
	sweepers := make([]*services.RoutedAccountSweeper, 0, len(apis))
	for _, api := range apis {
		sweepers = append(sweepers, api.sweeper(detector, repo, perms, logger))
	}
	return sweepers
}

// routedAccountAPIEffects builds the production parts over the daemon's
// shared poller: the reviewed transport to provider's destinations only, and
// a credential reader over claudesettings.ReadEnv with a fresh per-daemon
// fingerprint salt. A construction failure is a coding mistake (a fixed
// destination) or a failed random read; it is logged once and leaves the
// parts nil, so no sweep starts.
func routedAccountAPIEffects(provider routedAccountProvider, logger outbound.Logger, poller *services.AccountPoller) routedAccountAPI {
	var transport outbound.AccountQuotaTransport
	var credentials services.RoutedCredentialReader
	t, terr := accountquota.NewHTTPTransport(provider.destinations)
	reader, rerr := provider.newReader(claudesettings.ReadEnv)
	switch {
	case terr != nil:
		logger.LogError("permissions", "", fmt.Sprintf("%s: building the account-quota transport: %v", provider.key.Package, terr))
	case rerr != nil:
		logger.LogError("permissions", "", rerr.Error())
	default:
		transport = t
		credentials = reader
	}
	return newRoutedAccountAPI(provider, poller, transport, credentials)
}

// newRoutedAccountAPI is routedAccountAPIEffects over given parts, so a test
// can hand it a transport that never leaves the machine.
//
// Apply has nothing to warm: unlike Muse's one daemon-wide credential, a
// routed provider's key is read per session from the settings file that
// routed it, and only by the sweep, after it has checked the grant. Remove
// revokes every poll key of the provider: AccountPoller.Revoke deletes by
// AccountQuotaKey.Provider, which services.routedAccountQuotaKey stamps from
// the same routedkey.Provider.ID. The readings already on sessions are
// cleared by the sweep's next tick, at most routedAccountSweepInterval later.
// Before #2161's QA fix a transcript pass could save a cleared reading back,
// and the live trials saw it survive to the following tick in 2 of 3 revokes;
// processActivity now loads under the lock the clear takes. A clear lost to
// one of the remaining unlocked writers (SetProviderRateLimit's doc names
// them) is re-applied a tick later.
func newRoutedAccountAPI(provider routedAccountProvider, poller *services.AccountPoller, transport outbound.AccountQuotaTransport, credentials services.RoutedCredentialReader) routedAccountAPI {
	return routedAccountAPI{
		Start: func() error { return nil },
		Stop: func() error {
			poller.Revoke(provider.key.ID)
			return nil
		},
		provider:    provider,
		poller:      poller,
		credentials: credentials,
		transport:   transport,
	}
}

// routedAccountSweepInterval is museAccountSweepInterval: it bounds how long a
// revoke or a lost write takes to settle, not the account-API call rate,
// which AccountPoller's fresh window bounds. Every routed permission text
// promises it as "once a minute".
const routedAccountSweepInterval = museAccountSweepInterval

// sweeper builds the per-session sweep, gated on the provider's own
// account-API permission, or nil when the parts could not be built.
func (a routedAccountAPI) sweeper(detector services.ProviderRateLimitWriter, repo outbound.SessionRepository, perms *services.PermissionService, logger outbound.Logger) *services.RoutedAccountSweeper {
	if a.transport == nil || a.credentials == nil {
		return nil
	}
	return a.provider.newSweeper(services.RoutedAccountSweeperDeps{
		Sessions:    repo,
		Writer:      detector,
		Poller:      a.poller,
		Credentials: a.credentials,
		Transport:   a.transport,
		Granted: func() bool {
			return perms.Granted(a.provider.permission, agent.AccountAPIPermissionKey)
		},
		Log:      logger,
		Interval: routedAccountSweepInterval,
	})
}
