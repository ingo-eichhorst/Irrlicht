package main

import (
	"sync/atomic"
	"time"

	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/outbound/codexresets"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// codexProgram is codex, asked about account with the login in identityFile.
type codexProgram func(identityFile, account string) outbound.AccountQuotaTransport

// codexResetsEffects builds the limit resets of Codex subscriptions (issue #2380)
// once per daemon over its one AccountPoller: the run of `codex app-server`, the
// grant and revoke effects of codexresets.PermissionDeclaration, and the sweep that
// polls through them. It is the one place that names the finder of the installed
// codex.
func codexResetsEffects(poller *services.AccountPoller) codexResets {
	return newCodexResets(poller, func(identityFile, account string) outbound.AccountQuotaTransport {
		return codexresets.Program{Find: codexresets.InstalledCodex, Home: codex.HomeOf(identityFile), Account: account}
	})
}

// newCodexResets is codexResetsEffects over a given program, so a test never runs the
// real codex.
//
// Start runs nothing: the first run is the sweep's, for an account that a listed
// Codex session has a reading of. Stop revokes the poller's OpenAI entries, which ends
// a run that is going on. The sweep forgets the answers and takes the resets off the
// sessions on its next tick, also when Start ran again before it.
func newCodexResets(poller *services.AccountPoller, program codexProgram) codexResets {
	r := codexResets{poller: poller, program: program, grants: new(atomic.Int64)}
	r.Start = func() error {
		r.grants.Add(1)
		return nil
	}
	r.Stop = func() error {
		poller.Revoke(session.ProviderOpenAI)
		return nil
	}
	return r
}

// codexResets is what codexResetsEffects builds.
type codexResets struct {
	Start, Stop func() error

	poller  *services.AccountPoller
	program codexProgram
	grants  *atomic.Int64 // how often Start ran
}

// codexResetsSweepInterval bounds how long a revoked or expired reset stays on a
// session (the permission text says "within a minute"). It is not how often codex
// runs: that is services.CodexResetsSweeper's.
const codexResetsSweepInterval = time.Minute

// sweeper builds the sweep over these parts and has detector put what it learns on
// the sessions, so it must be called before the first transcript pass. Both are gated on
// the permission as perms reports it, and on the one to read Codex's sessions: without
// that, nobody looks any more which account a session is on.
func (r codexResets) sweeper(detector *services.SessionDetector, repo outbound.SessionRepository, perms *services.PermissionService, logger outbound.Logger) *services.CodexResetsSweeper {
	granted := func() bool {
		return perms.Granted(codexresets.Name, agent.AccountAPIPermissionKey) && perms.ObserveGranted(codex.AdapterName)
	}
	resets := services.NewAccountLimitResets(granted)
	detector.SetAccountLimitResets(resets)
	return services.NewCodexResetsSweeper(services.CodexResetsSweeperDeps{
		Sessions: repo,
		Writer:   detector,
		Poller:   r.poller,
		Logins:   codex.NewAccountReader(func() bool { return perms.ObserveGranted(codex.AdapterName) }),
		Program:  r.program,
		Resets:   resets,
		Granted:  granted,
		Grants:   r.grants.Load,
		Adapter:  codex.AdapterName,
		Log:      logger,
		Interval: codexResetsSweepInterval,
	})
}
