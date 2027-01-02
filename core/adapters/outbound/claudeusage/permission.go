package claudeusage

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter this permission is declared on, separate from the
// "claude-code" coding agent: revoking it must not stop its transcripts
// (agent.AccountAPIPermissionKey's doc).
const Name = "claude-code-model-limits"

// Permission text. What it says is what the code does: the command and the
// environment are program.go's, the folders installed.go's, what is kept is
// keptJSON, and the intervals, what counts as use, which sessions show a limit and
// for how long are ClaudeModelLimitsSweeper's and session.ModelLimitsOf's.
const (
	permissionTitle   = "Read Claude's weekly limits per model"
	permissionFeature = "The weekly limit that your Claude plan has for a single model, such as Fable, next to the 5-hour and the weekly limit"
	permissionTouches = "Runs your own Claude Code in an empty folder of Irrlicht's, which asks Anthropic about your plan's " +
		"limits with Claude Code's own login. claude is taken from /opt/homebrew/bin, /usr/local/bin or another " +
		"system folder, or else from ~/.local/bin, never from PATH."
	permissionDetail = "The command is `claude -p --input-format stream-json --output-format stream-json --verbose " +
		"--no-session-persistence --setting-sources \"\" --strict-mcp-config --tools \"\"`, and it gets one question, `get_usage`. " +
		"No prompt is sent, so it uses nothing of your plan, and it leaves no transcript, loads none of your settings and " +
		"runs none of your hooks. " +
		"claude runs at most every 5 minutes for each account, also after a failure, and only while a session of that " +
		"account is in use, which means until 10 minutes after its transcript last grew. " +
		"Irrlicht sends no request of its own and never sees your login. Claude Code may renew its login and update its own " +
		"files, such as ~/.claude.json, while it runs. From the answer Irrlicht keeps the name of each model that has a " +
		"limit of its own, the share that is used and the time it resets, and drops everything else. " +
		"A session shows the limit of the model it runs on, if there is one, and no other. That needs two more permissions: " +
		"`Install statusline feed`, which shows that the subscription pays for the session, and `Identify the Claude Code " +
		"account`, which shows whose it is. Without them claude is not run. " +
		"Anthropic calls this request experimental, so a new version of Claude Code can change or remove it. Then the limit " +
		"disappears after a day at the latest, and Irrlicht's log says why. " +
		"Turning this off ends a run that is going on, starts no other, and removes the limit from your sessions within a minute."
)

// PermissionDeclaration returns the one consent declaration, with Apply and Remove
// built by the daemon's wiring (core/cmd/irrlichd/claudeusage_effects.go).
func PermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "Claude's weekly limits per model"},
		Permissions: []agent.Permission{{
			Key:  agent.AccountAPIPermissionKey,
			Kind: permission.KindObserve,
			// It runs a program that uses the person's login, which grant-all must not
			// do on their behalf.
			RequiresExplicitGrant: true,
			Title:                 permissionTitle,
			FeatureUnlocked:       permissionFeature,
			Touches:               permissionTouches,
			Detail:                permissionDetail,
			Apply:                 apply,
			Remove:                remove,
		}},
	}
}
