package codexresets

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter this permission is declared on, separate from the
// "codex" coding agent: revoking it must not stop Codex's transcripts
// (agent.AccountAPIPermissionKey's doc).
const Name = "codex-limit-resets"

// Permission text. What it says is what the code does: the command and its folders
// are program.go's and installed.go's, what can be sent is messages.go's, what is
// kept is keptJSON, the intervals are services.CodexResetsSweeper's, and the stop is
// the daemon's Stop effect.
const (
	permissionTitle   = "Read open Codex limit resets"
	permissionFeature = "How many limit resets your Codex subscription has open, and when they expire, in its quota chip"
	permissionTouches = "Runs `codex app-server` in your home folder, which asks OpenAI about your usage with Codex's own login. " +
		"codex is taken from /opt/homebrew/bin, /usr/local/bin or another system folder, or else from ~/.local/bin, never from PATH. " +
		"Its CODEX_HOME is the folder of your Codex sessions (default ~/.codex)."
	permissionDetail = "Irrlicht cannot use a reset: it can send codex four fixed messages, which say hello and read the usage, and none of them uses one. " +
		"codex runs for each ChatGPT account that a listed Codex session has shown usage of: once after you allow this and after each start of Irrlicht, " +
		"then at most once an hour while a session of the account was active in the last 10 minutes, and otherwise at most every 12 hours. " +
		"The same goes after a failure. It never runs for a folder that is not signed in with ChatGPT. " +
		"One run takes a second or two: codex asks OpenAI for your usage, and asks a second time for the expiry dates if a reset is open. " +
		"Irrlicht sends no request of its own. Of Codex's login file it reads only which account is signed in, as the permission to read " +
		"Codex's session transcripts says, and never a token. codex may renew its login and update its own files in CODEX_HOME while it runs. " +
		"No prompt is sent and no session is started. " +
		"Of the answer Irrlicht keeps the number of open resets and the status, title and expiry date of each, and drops everything else. " +
		"The account id in the answer is compared with the one of your session, and an answer about another account is refused. " +
		"The last good answer is shown for up to 24 hours. " +
		"OpenAI documents the app-server for use inside other products. Its terms also forbid extracting data automatically, and do not say whether " +
		"this read is meant, so OpenAI may object. " +
		"Turning this off ends a run that is going on, starts no other, and removes the resets from your sessions within a minute."
)

// PermissionDeclaration returns the one consent declaration, with Apply and Remove
// built by the daemon's wiring (core/cmd/irrlichd/codexresets_effects.go).
func PermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "Codex limit resets"},
		Permissions: []agent.Permission{{
			Key:  agent.AccountAPIPermissionKey,
			Kind: permission.KindObserve,
			// It runs a program that uses the user's login. grant-all must not do
			// that on a person's behalf.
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
