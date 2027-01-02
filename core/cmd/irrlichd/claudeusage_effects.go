package main

import (
	"path/filepath"
	"sync/atomic"
	"time"

	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/outbound/claudeusage"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// claudeUsageEffects builds Claude's weekly limits per model (issue #2410) once per
// daemon over its one AccountPoller: the run of claude, the grant and revoke effects of
// claudeusage.PermissionDeclaration, and the sweep that polls through them. data is
// the daemon's data folder. It is the one place that names the finder of the installed
// claude.
func claudeUsageEffects(poller *services.AccountPoller, data string) claudeUsage {
	return newClaudeUsage(poller, claudeusage.Program{Find: claudeusage.InstalledClaude, WorkDir: filepath.Join(data, claudeRunFolder)})
}

// claudeRunFolder is the empty folder that claude is started in.
const claudeRunFolder = "claude-usage-run"

// newClaudeUsage is claudeUsageEffects over a given program, so a test never runs the
// real claude.
//
// Start runs nothing: the first run is the sweep's, when a session is in use. Stop
// revokes the poller's Anthropic entries, which drops the answers and ends a run that
// is going on. The sweep takes the limits off the sessions on its next tick.
func newClaudeUsage(poller *services.AccountPoller, claude claudeusage.Program) claudeUsage {
	u := claudeUsage{poller: poller, claude: claude, grants: new(atomic.Int64)}
	u.Start = func() error {
		u.grants.Add(1)
		return nil
	}
	u.Stop = func() error {
		poller.Revoke(session.ProviderAnthropic)
		return nil
	}
	return u
}

// claudeUsage is what claudeUsageEffects builds.
type claudeUsage struct {
	Start, Stop func() error

	poller *services.AccountPoller
	claude claudeusage.Program
	grants *atomic.Int64 // how often Start ran
}

// withLoginOf is claude with the login that identityFile names.
func (u claudeUsage) withLoginOf(identityFile string) outbound.AccountQuotaTransport {
	claude := u.claude
	claude.ConfigDir = claudecode.ConfigDirOf(identityFile)
	return claude
}

// claudeModelLimitsSweepInterval bounds how long a revoked limit stays on a session
// (the permission text says "within a minute"). It is not how often claude runs.
const claudeModelLimitsSweepInterval = time.Minute

// sweeper builds the sweep over these parts, gated on the permission as perms reports
// it, and on the one for the status line, whose readings show who pays: a session keeps
// its last reading when that is turned off. logins has a gate of its own, the consent to
// identify the account.
func (u claudeUsage) sweeper(detector *services.SessionDetector, repo outbound.SessionRepository, logins outbound.SessionAccountReader, perms *services.PermissionService, logger outbound.Logger) *services.ClaudeModelLimitsSweeper {
	return services.NewClaudeModelLimitsSweeper(services.ClaudeModelLimitsSweeperDeps{
		Sessions: repo,
		Writer:   detector,
		Poller:   u.poller,
		Logins:   logins,
		Program:  u.withLoginOf,
		Granted: func() bool {
			return perms.Granted(claudeusage.Name, agent.AccountAPIPermissionKey) &&
				perms.Granted(claudecode.AdapterName, claudecode.PermissionKeyStatusline)
		},
		Grants:   u.grants.Load,
		Adapter:  claudecode.AdapterName,
		Log:      logger,
		Interval: claudeModelLimitsSweepInterval,
	})
}
