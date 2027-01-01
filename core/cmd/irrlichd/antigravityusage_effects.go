package main

import (
	"sync/atomic"
	"time"

	"irrlicht/core/adapters/inbound/agents/antigravity"
	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// antigravityUsageEffects builds the Antigravity plan quota (issue #2366) once per
// daemon over its one AccountPoller: the run of `agy usage`, the grant and revoke
// effects of antigravityusage.PermissionDeclaration, and the sweep that polls
// through them. It is the one place that names the finder of the installed agy.
func antigravityUsageEffects(poller *services.AccountPoller) antigravityUsage {
	return newAntigravityUsage(poller, antigravityusage.Program{Find: antigravityusage.InstalledAgy})
}

// newAntigravityUsage is antigravityUsageEffects over a given program, so a test
// never runs the real agy.
//
// Start runs nothing: the first run is the sweep's, when a conversation is open in
// agy. Stop revokes the poller's Google entry, which drops the reading and ends a
// run that is going on. The sweep takes the reading off the sessions on its next
// tick.
func newAntigravityUsage(poller *services.AccountPoller, agy outbound.AccountQuotaTransport) antigravityUsage {
	u := antigravityUsage{poller: poller, agy: agy, grants: new(atomic.Int64)}
	u.Start = func() error {
		u.grants.Add(1)
		return nil
	}
	u.Stop = func() error {
		poller.Revoke(session.ProviderGoogle)
		return nil
	}
	return u
}

// antigravityUsage is what antigravityUsageEffects builds.
type antigravityUsage struct {
	Start, Stop func() error

	poller *services.AccountPoller
	agy    outbound.AccountQuotaTransport
	grants *atomic.Int64 // how often Start ran
}

// antigravityUsageSweepInterval bounds how long a revoked reading stays on a
// session (the permission text says "within a minute"). It is not how often agy
// runs: the poller serves a reading for its 5-minute fresh window, and for longer
// while no conversation is in use.
const antigravityUsageSweepInterval = time.Minute

// sweeper builds the sweep over these parts, gated on the permission as perms
// reports it.
func (u antigravityUsage) sweeper(detector *services.SessionDetector, repo outbound.SessionRepository, perms *services.PermissionService, logger outbound.Logger) *services.AntigravityUsageSweeper {
	return services.NewAntigravityUsageSweeper(services.AntigravityUsageSweeperDeps{
		Sessions:  repo,
		Writer:    detector,
		Poller:    u.poller,
		Transport: u.agy,
		Granted: func() bool {
			return perms.Granted(antigravityusage.Name, agent.AccountAPIPermissionKey)
		},
		Grants:   u.grants.Load,
		Adapter:  antigravity.AdapterName,
		IsCLI:    antigravity.IsCLIConversation,
		Log:      logger,
		Interval: antigravityUsageSweepInterval,
	})
}
