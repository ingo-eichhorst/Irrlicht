package copilotaccountapi

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter this permission is declared on, separate from the
// "copilot" coding agent: revoking the quota must not stop its transcripts
// (agent.AccountAPIPermissionKey's doc).
const Name = "github-copilot-account-api"

// Permission text. What it says is what the code does: the command is
// ghlogin.go's, the address is Destination's, the sessions that get the reading
// are session.AllowanceCovers', and the stop is the daemon's Stop effect.
const (
	permissionTitle   = "Read GitHub Copilot plan quota"
	permissionFeature = "Your Copilot plan and its monthly quota in the quota chip of Copilot CLI sessions"
	permissionTouches = "Reads the GitHub login that the GitHub CLI stores, by running " +
		"`gh auth token --hostname github.com` (gh from /usr/bin, /usr/local/bin, /opt/homebrew/bin or " +
		"another system folder, never from PATH), and sends it, once per poll, to GET " + UserURL +
		" and nowhere else. GH_TOKEN, GITHUB_TOKEN and COPILOT_GITHUB_TOKEN are not used."
	permissionDetail = "Grant this only if the Copilot CLI uses the same GitHub account as the GitHub CLI. " +
		"The answer names no account Irrlicht could check that with, so granting is your word for it: the " +
		"reading is recorded as user-asserted. Irrlicht reads the plan and the quota of that account and " +
		"drops everything else in the answer, your login name and your organizations included. The address " +
		"is one GitHub does not document. GitHub's terms do not name it either: GitHub may block this read, " +
		"or treat it as misuse of your account. " +
		"The quota is shown on a session only while its transcript shows that Copilot charged the model in " +
		"use, so a session on your own model key shows none, and neither does a new session before its first " +
		"answer, or while its first answers come with subagents. A plan that an organization or enterprise pays for is not shown at all. " +
		"The login can do on GitHub whatever you allowed gh to do; Irrlicht uses it for this one read. " +
		"It is read when a session first needs it after you grant this and after each start of Irrlicht, " +
		"and again after GitHub refused it. It is kept in memory, and never stored, logged or shown. If gh " +
		"keeps it in the macOS Keychain, macOS may ask you to allow each of these reads. After logging in to gh for " +
		"the first time, or as another user, turn this off and on again. Turning this off stops every " +
		"further read and every further request to api.github.com at once, cancels a request in flight, " +
		"and removes the quota from your sessions within a minute."
)

// PermissionDeclaration returns the one consent declaration: the credential
// read and the one destination together, with Apply and Remove built by the
// daemon's wiring (core/cmd/irrlichd/copilotaccountapi_effects.go).
func PermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "GitHub Copilot plan quota"},
		Permissions: []agent.Permission{{
			Key:  agent.AccountAPIPermissionKey,
			Kind: permission.KindObserve,
			// Granting is the user's assertion that both CLIs use one account,
			// and it runs a program that prints their GitHub login. grant-all
			// must do neither on a person's behalf.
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
