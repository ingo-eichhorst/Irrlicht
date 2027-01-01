package antigravityusage

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter this permission is declared on, separate from the
// "antigravity" coding agent: revoking the quota must not stop its transcripts
// (agent.AccountAPIPermissionKey's doc).
const Name = "antigravity-plan-quota"

// Permission text. What it says is what the code does: the command and its folders
// are program.go's and installed.go's, what is kept is answerJSON, the intervals are
// the AccountPoller's, what counts as use is AntigravityUsageSweeper.noteUse's, the
// sessions are its poolOf's, and the stop is the daemon's Stop effect.
const (
	permissionTitle   = "Read Antigravity plan quota"
	permissionFeature = "How much of your Antigravity plan's 5-hour and weekly limits is used, and when they reset, in the quota chip of agy sessions"
	permissionTouches = "Runs `agy --log-file /dev/null usage --json` in your home folder, which asks Google about your " +
		"plan with agy's own login. agy is taken from /opt/homebrew/bin, /usr/local/bin or another system folder, " +
		"or else from ~/.local/bin, never from PATH."
	permissionDetail = "agy runs only while a conversation in it is in use, which means until about 10 minutes after it was opened or last active: " +
		"at most every 5 minutes after a good answer, and after a failure again after about a minute, then less and less " +
		"often, down to every 30 minutes. For a conversation that is only open it runs once, after you allow this and after " +
		"each start of Irrlicht. " +
		"Irrlicht sends no request of its own and never reads your login. agy may renew its login and update its " +
		"own files below ~/.gemini while it runs. No prompt is sent. From the answer Irrlicht keeps the id of each " +
		"limit, the share that is left and the time it resets, and drops everything else. " +
		"The answer names no account, so granting is your word that agy's login pays for your agy sessions: the " +
		"reading is recorded as user-asserted. A session shows the limits of its own model (Gemini, or Claude and " +
		"GPT), and none before its first answer and in the turn after a switch with /model. Conversations in the Antigravity desktop app show none. " +
		"Google documents this command for scripts, and its terms allow running agy from another program. But in " +
		"November 2026 answers in Google's forum called reading the quota this way from an app unsupported and a risk, " +
		"so Google may object or act against your Antigravity access. " +
		"Turning this off ends a run that is going on, starts no other, and removes the quota from your sessions " +
		"within a minute."
)

// PermissionDeclaration returns the one consent declaration, with Apply and Remove
// built by the daemon's wiring (core/cmd/irrlichd/antigravityusage_effects.go).
func PermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "Antigravity plan quota"},
		Permissions: []agent.Permission{{
			Key:  agent.AccountAPIPermissionKey,
			Kind: permission.KindObserve,
			// Granting is the user's word about which account pays, and it runs a
			// program that uses their login. grant-all must do neither on a
			// person's behalf.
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
