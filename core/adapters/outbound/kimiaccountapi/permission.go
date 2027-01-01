package kimiaccountapi

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter this permission is declared on: Irrlicht has no adapter
// for a Kimi agent, and agent.AccountAPIPermissionKey's doc requires a provider's
// account permission on its own pseudo-adapter.
const Name = "kimi-account-api"

// PermissionDeclaration returns the one consent declaration for the Kimi Code plan,
// both hosts. It is separate from the endpoint-observation permission that finds the
// route: that one reads only ANTHROPIC_BASE_URL, and this one covers the key beside
// it and the request it is sent with.
//
// The quoted line is from Kimi's community guidelines
// (https://www.kimi.com/code/docs/en/kimi-code/community-guidelines.html, read
// 2026-12-25; docs/providers/catalog.md, "Kimi (Kimi Code)").
func PermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "Kimi Code plan quota"},
		Permissions: []agent.Permission{{
			Key:             agent.AccountAPIPermissionKey,
			Kind:            permission.KindObserve,
			Title:           "Read Kimi Code plan quota",
			FeatureUnlocked: "The 5-hour, weekly and monthly quota of a Kimi Code plan in the quota chip of a session whose Claude Code settings route it to api.kimi.com or api.kimi.ai",
			Touches: "Reads the Kimi key (env.ANTHROPIC_AUTH_TOKEN, else env.ANTHROPIC_API_KEY) from the " +
				"Claude Code settings file that routed a session to api.kimi.com or api.kimi.ai, and " +
				"sends it, once per poll, to GET " + UsagesURL + " or, for a session routed to api.kimi.ai, " +
				"to GET " + UsagesURLGlobal,
			Detail: "Kimi's own coding agent reads this address with its sign-in token, but that agent's " +
				"documentation does not name it. Kimi's guidelines say that \"Kimi Code subscriptions are for " +
				"interactive use only\", so Kimi may block this read or act against your account. It has not " +
				"been tried with a real plan yet: Kimi may refuse the key here, and the session then shows no " +
				"quota. Only a session whose observed route names the host api.kimi.com or api.kimi.ai is " +
				"polled. The key goes only to the host that route names, never to the other one. It is read " +
				"only from the settings file that set the route — managed-settings.json or a " +
				"managed-settings.d drop-in, .claude/settings.local.json, .claude/settings.json, or " +
				"~/.claude/settings.json (settings.json in CLAUDE_CONFIG_DIR when that is set) — and only " +
				"while that same file still names that host. A key that exists only in the process " +
				"environment is not read. The key is never stored, logged or shown. Toggling off stops every " +
				"further key read and every further request to both hosts immediately and discards cached " +
				"readings; a quota already shown on a session is removed at the next sweep, which runs once a " +
				"minute.",
			Apply:  apply,
			Remove: remove,
		}},
	}
}
