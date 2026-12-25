package openrouteraccountapi

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter this permission is declared on:
// agent.AccountAPIPermissionKey's doc requires a provider's account
// permission on its own pseudo-adapter.
const Name = "openrouter-account-api"

// PermissionDeclaration returns the consent declaration for the OpenRouter
// balance, separate from the endpoint-observation permission that finds the
// route: that one reads only ANTHROPIC_BASE_URL, and this one covers the key
// beside it and the two requests it is sent with.
func PermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "OpenRouter credits"},
		Permissions: []agent.Permission{{
			Key:   agent.AccountAPIPermissionKey,
			Kind:  permission.KindObserve,
			Title: "Read OpenRouter credits",
			FeatureUnlocked: "What an OpenRouter key can still spend, in the quota chip of a session whose Claude Code " +
				"settings route it to openrouter.ai",
			Touches: "Reads the OpenRouter key (env.ANTHROPIC_AUTH_TOKEN, else env.ANTHROPIC_API_KEY) from the " +
				"Claude Code settings file that routed a session to openrouter.ai, and sends it, once per poll " +
				"each, to GET https://openrouter.ai/api/v1/key and GET https://openrouter.ai/api/v1/credits",
			Detail: "Only a session whose observed route names the host openrouter.ai is polled, and its key is " +
				"read only from the settings file that set that route — managed-settings.json or a " +
				"managed-settings.d drop-in, .claude/settings.local.json, .claude/settings.json, or " +
				"~/.claude/settings.json (settings.json in CLAUDE_CONFIG_DIR when that is set) — and only " +
				"while that same file still names openrouter.ai. A key that exists only in the process " +
				"environment is not read, and such a session shows no balance. The chip shows the smallest " +
				"amount OpenRouter reports for the key: what is left of its own limit, of the budget that " +
				"blocks it first, or of the account's credits. OpenRouter gives the account's credits only to " +
				"some keys. A key that has also spent through your own provider key (BYOK) shows no balance. " +
				"The responses also name the key's label, its creator, organization and workspace; those are " +
				"dropped when the response is read. The key is never stored, logged or shown. An opaque " +
				"reference to it, made with a random value that is new at every daemon start, is kept with the " +
				"balance on the session, so that two sessions on one key share a reading and two keys never " +
				"do. Toggling off stops every further key read and every further request to openrouter.ai " +
				"immediately and discards cached readings; a balance already shown on a session is removed at " +
				"the next sweep, which runs once a minute.",
			Apply:  apply,
			Remove: remove,
		}},
	}
}
