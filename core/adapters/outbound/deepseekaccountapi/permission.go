package deepseekaccountapi

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter this permission is declared on. The dsh
// coding-agent adapter is not DeepSeek the billing provider, and
// agent.AccountAPIPermissionKey's doc requires a provider's account
// permission on its own pseudo-adapter.
const Name = "deepseek-account-api"

// PermissionDeclaration returns the consent declaration for the DeepSeek
// balance, separate from the endpoint-observation permission that finds the
// route: that one reads only ANTHROPIC_BASE_URL, and this one covers the key
// beside it and the request it is sent with.
func PermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "DeepSeek prepaid balance"},
		Permissions: []agent.Permission{{
			Key:             agent.AccountAPIPermissionKey,
			Kind:            permission.KindObserve,
			Title:           "Read DeepSeek prepaid balance",
			FeatureUnlocked: "The remaining DeepSeek balance in the quota chip of a session whose Claude Code settings route it to api.deepseek.com",
			Touches: "Reads the DeepSeek key (env.ANTHROPIC_AUTH_TOKEN, else env.ANTHROPIC_API_KEY) from the " +
				"Claude Code settings file that routed a session to api.deepseek.com, and sends it, once per " +
				"poll, to GET https://api.deepseek.com/user/balance",
			Detail: "Only a session whose observed route names the host api.deepseek.com is polled, and its " +
				"key is read only from the settings file that set that route — managed-settings.json or a " +
				"managed-settings.d drop-in, .claude/settings.local.json, .claude/settings.json, or " +
				"~/.claude/settings.json (settings.json in CLAUDE_CONFIG_DIR when that is set) — and only " +
				"while that same file still names api.deepseek.com. A key that exists only in the process " +
				"environment is not read, and such a session shows no balance. The key is never stored, " +
				"logged or shown. An opaque reference to it, made with a random value that is new at every " +
				"daemon start, is kept with the balance on the session, so that two sessions on one key " +
				"share a reading and two keys never do. Toggling off stops every further key read and " +
				"every further request to api.deepseek.com immediately and discards cached readings; a " +
				"balance already shown on a session is removed at the next sweep, which runs once a minute.",
			Apply:  apply,
			Remove: remove,
		}},
	}
}
