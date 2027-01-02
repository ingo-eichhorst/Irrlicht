package main

import (
	"irrlicht/core/adapters/inbound/access"
	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	gastownadapter "irrlicht/core/adapters/inbound/orchestrators/gastown"
	"irrlicht/core/adapters/inbound/orchestrators/workerlist"
	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/adapters/outbound/claudeusage"
	"irrlicht/core/adapters/outbound/copilotaccountapi"
	"irrlicht/core/adapters/outbound/mistralvibe"
	"irrlicht/core/adapters/outbound/museaccountapi"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// consentCatalog returns every declaration the permission wizard offers: the
// agent adapters in agents.All() plus the daemon-wide entries with no
// Source/Process axes — the Gas Town orchestrator (reads ~/gt), launcher-identity
// capture (reads whitelisted env vars from agent processes for click-to-focus),
// the kitty remote-control config patch (writes kitty.conf for tab-precise
// click-to-focus, #425), endpoint-route observation (reads a base-URL
// override env var for #1994's resolver, #2002), and Muse's account-quota
// permission (issue #2007 — the credential read plus the api.meta.ai egress,
// covered together per agent.AccountAPIPermissionKey's own doc comment), and
// Claude Code's account-identity read (issue #2095 — a pseudo-adapter, not a
// second permission on claude-code, whose revoke would stop transcript watching),
// and the worker-list orchestrator (issue #2148 — reads one status file),
// one row per entry of routedAccountProviders (Z.ai's and MiniMax's
// coding-plan quotas, issue #2010; the Kimi Code plan quota, issue #2367;
// DeepSeek's prepaid balance and OpenRouter's credits, issue #2009 — each
// covers the key from the settings file that routed a session to the provider,
// plus the egress to that provider) and one per login of those providers that an
// agent stores itself (Pi's for Z.ai and Kimi, issue #2396), and Mistral Vibe's
// browser-session permission (issue #2012 — the Chrome cookie and Keychain
// read plus the console.mistral.ai egress), and the GitHub Copilot plan quota
// (issue #2011 — the read of the GitHub CLI's login plus the api.github.com
// egress), the Antigravity plan quota (issue #2366 — the run of `agy usage`), and
// the two for herdr panes (issue #2373 — reading labels, writing session state),
// Claude's weekly limits per model (issue #2410 — the run of claude), and the two
// for the record of what agents accessed (issue #2375 — the counts, and the names
// in it).
//
// It exists so the composition lives in ONE place (#1383). This list is what
// IRRLICHT_PERMISSION_MODE=grant-all grants, so it is also the set whose Apply
// closures a recording daemon runs against the user's real $HOME — which makes
// it the correct input to agents.ManagedUserFiles. Building it separately in
// setupPermissionService and in the flag paths is how the kitty config patch
// came to be offered by the wizard while being invisible to both `--uninstall-hooks`
// and the recorder's protected file set.
//
// Package agents cannot compose this itself: processlifecycle imports agents,
// so agents importing processlifecycle back would be an import cycle. This is
// the lowest package that already sees all of them.
//
// fx carries the grant/revoke effects only the daemon's runtime wiring can
// build. Callers that read declarations rather than exercise them pass no-ops
// — see declaredConsentCatalog.
func consentCatalog(all []agent.Agent, fx consentEffects) []agent.Agent {
	catalog := append(append([]agent.Agent{}, all...),
		gastownadapter.PermissionDeclaration(fx.StartGastown, fx.StopGastown),
		processlifecycle.LauncherPermissionDeclaration(),
		processlifecycle.KittyPermissionDeclaration(),
		processlifecycle.EndpointPermissionDeclaration(),
		museaccountapi.PermissionDeclaration(fx.StartMuseAccountAPI, fx.StopMuseAccountAPI),
		claudecode.AccountPermissionDeclaration(),
		workerlist.PermissionDeclaration(fx.StartWorkerlist, fx.StopWorkerlist))
	for _, api := range fx.RoutedAccounts {
		catalog = append(catalog, api.provider.declarations(api.Start, api.Stop)...)
	}
	catalog = append(catalog, claudeusage.PermissionDeclaration(fx.StartClaudeUsage, fx.StopClaudeUsage))
	return append(catalog,
		mistralvibe.PermissionDeclaration(fx.StartMistralVibe, fx.StopMistralVibe),
		copilotaccountapi.PermissionDeclaration(fx.StartCopilotAccount, fx.StopCopilotAccount),
		antigravityusage.PermissionDeclaration(fx.StartAntigravityUsage, fx.StopAntigravityUsage),
		processlifecycle.HerdrPermissionDeclaration(fx.RefPrefixes),
		access.PermissionDeclaration(fx.DeleteAccessRecord, fx.DropAccessNames))
}

// consentEffects are the grant/revoke effects of the daemon-wide permissions
// whose effects need daemon-only state: Gas Town's and the worker list's
// (startup_orchestrators.go's gastownEffects/workerlistEffects — the session repository and
// the orchestrator monitor) and Muse's account-quota permission
// (museaccountapi_effects.go's museAccountAPIEffects — the daemon-wide
// AccountPoller), and the routed providers' (routedaccountapi_effects.go —
// the same poller).
type consentEffects struct {
	StartGastown, StopGastown               func() error
	StartMuseAccountAPI, StopMuseAccountAPI func() error
	StartWorkerlist, StopWorkerlist         func() error
	// RoutedAccounts carries one entry per routed provider, and so its consent
	// rows (routedAccountProvider.declarations).
	RoutedAccounts []routedAccountAPI
	// Mistral Vibe's browser-session permission (mistralvibe_effects.go).
	StartMistralVibe, StopMistralVibe func() error
	// The GitHub Copilot plan quota (copilotaccountapi_effects.go).
	StartCopilotAccount, StopCopilotAccount func() error
	// The Antigravity plan quota (antigravityusage_effects.go).
	StartAntigravityUsage, StopAntigravityUsage func() error
	// Claude's weekly limits per model (claudeusage_effects.go).
	StartClaudeUsage, StopClaudeUsage func() error
	// RefPrefixes are the label names the herdr permission's text has to name.
	// That permission has no effect of its own: the sweep and the reporter ask
	// for it at every tick (herdrpanes.go).
	RefPrefixes session.RefPrefixes
	// What taking back the permissions of the access record deletes (access.go).
	DeleteAccessRecord, DropAccessNames func() error
}

// accountQuotaConsentEffects is the consentEffects of the account-quota
// providers runDaemon builds over its one AccountPoller: Muse's account API,
// the routed providers, Mistral Vibe's browser session, the GitHub Copilot plan
// and the Antigravity plan. runDaemon adds the orchestrator watchers' effects to
// it.
func accountQuotaConsentEffects(muse museAccountAPI, routed []routedAccountAPI, vibe mistralVibeAPI, copilot copilotAccountAPI, antigravity antigravityUsage) consentEffects {
	return consentEffects{
		StartMuseAccountAPI: muse.Start, StopMuseAccountAPI: muse.Stop,
		RoutedAccounts:   routed,
		StartMistralVibe: vibe.Start, StopMistralVibe: vibe.Stop,
		StartCopilotAccount: copilot.Start, StopCopilotAccount: copilot.Stop,
		StartAntigravityUsage: antigravity.Start, StopAntigravityUsage: antigravity.Stop,
	}
}

// declaredConsentCatalog is consentCatalog for the flag paths, which read the
// DECLARATIONS — paths, keys, uninstallers — and never exercise the
// consentEffects. Those closures need daemon-only state, none of which
// `--print-managed-files` or `--uninstall-hooks` builds; passing no-ops keeps
// the catalog they project identical to the one the wizard offers without
// standing a daemon up.
func declaredConsentCatalog() []agent.Agent {
	noop := func() error { return nil }
	var routed []routedAccountAPI
	for _, provider := range routedAccountProviders {
		routed = append(routed, routedAccountAPI{Start: noop, Stop: noop, provider: provider})
	}
	return consentCatalog(agents.All(), consentEffects{
		StartGastown: noop, StopGastown: noop,
		StartMuseAccountAPI: noop, StopMuseAccountAPI: noop,
		StartWorkerlist: noop, StopWorkerlist: noop,
		RoutedAccounts:   routed,
		StartMistralVibe: noop, StopMistralVibe: noop,
		StartCopilotAccount: noop, StopCopilotAccount: noop,
		StartAntigravityUsage: noop, StopAntigravityUsage: noop,
		StartClaudeUsage: noop, StopClaudeUsage: noop,
		RefPrefixes:        session.DefaultRefPrefixes(),
		DeleteAccessRecord: noop, DropAccessNames: noop,
	})
}
