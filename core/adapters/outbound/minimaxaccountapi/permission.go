package minimaxaccountapi

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter this permission is declared on: no coding agent
// is MiniMax the billing provider, and agent.AccountAPIPermissionKey's doc
// requires a provider's account permission on its own pseudo-adapter.
const Name = "minimax-account-api"

// PermissionDeclaration returns the one consent declaration for the MiniMax
// coding plan, both regions. It is separate from the endpoint-observation
// permission that finds the route: that one reads only ANTHROPIC_BASE_URL, and
// this one covers the key beside it and the request it is sent with.
func PermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "MiniMax coding plan quota"},
		Permissions: []agent.Permission{{
			Key:             agent.AccountAPIPermissionKey,
			Kind:            permission.KindObserve,
			Title:           "Read MiniMax coding plan quota",
			FeatureUnlocked: "The 5-hour and weekly quota of a MiniMax M Plan or Token Plan in the quota chip of a session whose Claude Code settings route it to api.minimax.io or api.minimax.cn",
			Touches: "Reads the MiniMax key (env.ANTHROPIC_AUTH_TOKEN, else env.ANTHROPIC_API_KEY) from the " +
				"Claude Code settings file that routed a session to api.minimax.io or api.minimax.cn, and " +
				"sends it, once per poll, to GET " + QuotaURL + " or, for a session routed to api.minimax.cn, " +
				"to GET " + QuotaURLChina,
			Detail: "Only a session whose observed route names the host api.minimax.io or api.minimax.cn is " +
				"polled. The key goes only to the host that route names, never to the other one. It is read " +
				"only from the settings file that set the route — managed-settings.json or a " +
				"managed-settings.d drop-in, .claude/settings.local.json, .claude/settings.json, or " +
				"~/.claude/settings.json (settings.json in CLAUDE_CONFIG_DIR when that is set) — and only " +
				"while that same file still names that host. A key that does not begin with " + PlanKeyPrefix +
				" is not a plan key and is never sent: MiniMax's pay-as-you-go API is a separate product, and " +
				"such a session shows no quota. A key that exists only in the process environment is not " +
				"read either. The key is never stored, logged or shown. Toggling off stops every further " +
				"key read and every further request to both hosts immediately and discards cached readings; " +
				"a quota already shown on a session is removed at the next sweep, which runs once a minute.",
			Apply:  apply,
			Remove: remove,
		}},
	}
}
