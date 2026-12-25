package main

import (
	"fmt"
	"sync/atomic"
	"time"

	"irrlicht/core/adapters/inbound/agents/copilot"
	"irrlicht/core/adapters/outbound/accountquota"
	"irrlicht/core/adapters/outbound/copilotaccountapi"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// copilotAccountAPIEffects builds the GitHub Copilot plan quota (issue #2011)
// once per daemon over its one AccountPoller: the login the GitHub CLI stores,
// the transport to the one reviewed destination, the grant and revoke effects
// of copilotaccountapi.PermissionDeclaration, and the sweep that polls through
// them. It is the one place that names the finder of the installed gh.
func copilotAccountAPIEffects(logger outbound.Logger, poller *services.AccountPoller) copilotAccountAPI {
	return newCopilotAccountAPI(logger, poller, copilotaccountapi.GHLogin{Find: copilotaccountapi.InstalledGH})
}

// newCopilotAccountAPI is copilotAccountAPIEffects over a given login reader,
// so a test never runs the real gh.
//
// The login is read once per grant and daemon run, and again after GitHub
// refused it (services.GrantCredentialCache). Start only drops the read an
// earlier grant kept. It reads nothing itself, because the daemon re-applies a
// persisted grant at every start: the first read is the sweep's, when there is
// a session that Copilot charged.
//
// Stop revokes the poller's Copilot entry, which cancels a request in flight
// and a run of gh with it, and then drops the login. The sweep takes the
// reading off the sessions on its next tick.
func newCopilotAccountAPI(logger outbound.Logger, poller *services.AccountPoller, login outbound.CredentialResolver) copilotAccountAPI {
	api := copilotAccountAPI{poller: poller, grants: new(atomic.Int64),
		login: services.NewGrantCredentialCache(login, copilotaccountapi.KeepFailure)}
	// The destination is a fixed literal, so an error here is a coding mistake.
	// It is logged once and leaves no transport, so sweeper returns nil.
	if t, err := accountquota.NewHTTPTransport([]outbound.FixedDestination{copilotaccountapi.Destination()}); err != nil {
		logger.LogError("permissions", "", fmt.Sprintf("copilotaccountapi: building the transport: %v", err))
	} else {
		api.transport = t
	}
	api.Start = func() error {
		api.login.Reset()
		api.grants.Add(1)
		return nil
	}
	api.Stop = func() error {
		poller.Revoke(session.ProviderGitHubCopilot)
		api.login.Reset()
		return nil
	}
	return api
}

// copilotAccountAPI is what copilotAccountAPIEffects builds.
type copilotAccountAPI struct {
	Start, Stop func() error

	poller    *services.AccountPoller
	login     *services.GrantCredentialCache
	grants    *atomic.Int64 // how often Start ran
	transport outbound.AccountQuotaTransport
}

// copilotAccountSweepInterval bounds how long a revoked reading stays on a
// session (the permission text says "within a minute"). It is not the request
// rate: the poller serves a reading for its 5-minute fresh window.
const copilotAccountSweepInterval = time.Minute

// sweeper builds the sweep over these parts, gated on the permission as perms
// reports it, or returns nil when the transport could not be built.
func (c copilotAccountAPI) sweeper(detector *services.SessionDetector, repo outbound.SessionRepository, perms *services.PermissionService, logger outbound.Logger) *services.CopilotAccountSweeper {
	if c.transport == nil {
		return nil
	}
	return services.NewCopilotAccountSweeper(services.CopilotAccountSweeperDeps{
		Sessions:  repo,
		Writer:    detector,
		Poller:    c.poller,
		Resolver:  c.login,
		Transport: c.transport,
		Granted: func() bool {
			return perms.Granted(copilotaccountapi.Name, agent.AccountAPIPermissionKey)
		},
		Grants:   c.grants.Load,
		Adapter:  copilot.AdapterName,
		Log:      logger,
		Interval: copilotAccountSweepInterval,
	})
}
