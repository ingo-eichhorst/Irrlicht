package processlifecycle

import (
	"strings"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// HerdrName identifies the herdr pseudo-entry in the permission store and the
// wizard (#2373). Like the launcher and endpoint entries it is no coding agent.
// The launcher entry already asks herdr which pane an agent is in; what others
// wrote on that pane, and writing on it, are not what that one promises.
const HerdrName = "herdr"

// PermissionKeyPaneLabels gates reading the labels of a pane, and
// PermissionKeyPaneState writing irrlicht's own tokens to it.
const (
	PermissionKeyPaneLabels = "pane-labels"
	PermissionKeyPaneState  = "pane-state"
)

// HerdrPermissionDeclaration returns the consent declaration for both. prefixes
// are the beginnings of the label names irrlicht takes over, for the text.
func HerdrPermissionDeclaration(prefixes []string) agent.Agent {
	names := "none, because the list in refs.json is empty or cannot be read"
	if len(prefixes) > 0 {
		names = strings.Join(prefixes, ", ")
	}
	return agent.Agent{
		Identity: agent.Identity{Name: HerdrName, DisplayName: "Herdr panes"},
		Permissions: []agent.Permission{{
			Key:                   PermissionKeyPaneLabels,
			Kind:                  permission.KindObserve,
			RequiresExplicitGrant: true,
			Title:                 "Read labels from Herdr panes",
			FeatureUnlocked:       "Shows which agent, project or run a session belongs to, and filters costs by it",
			Touches:               "Reads the tokens of Herdr panes whose names begin with: " + names,
			Detail: "Every 5 seconds irrlicht asks each Herdr server that one of its sessions runs on " +
				"for its list of panes (pane.list on the control socket under ~/.config/herdr). From a " +
				"pane with a session it keeps the tokens whose names begin with: " + names + ". At most " +
				"16 per session, each at most 80 characters. They are stored with the session and with " +
				"its cost history, which is kept for 400 days, and go wherever the session goes: to the " +
				"dashboard, the macOS app, the local API and, if you publish to one, the relay. " +
				"Herdr does not say who wrote a token. To change the list, put " +
				"{\"prefixes\": [\"owner_\"]} in refs.json in irrlicht's data directory and restart it. " +
				"Turning this off removes the labels from the sessions. The cost history keeps them.",
		}, {
			Key:                   PermissionKeyPaneState,
			Kind:                  permission.KindModify,
			RequiresExplicitGrant: true,
			Title:                 "Show session state on Herdr panes",
			FeatureUnlocked:       "Herdr, its plugins and scripts can read a session's state, cost and quota from its pane",
			Touches:               "Writes tokens whose names begin with irr_ to the Herdr panes of sessions",
			Detail: "Irrlicht writes up to seven tokens to the pane of a session (pane.report_metadata on " +
				"the control socket under ~/.config/herdr): irr_state, irr_reason, irr_since, " +
				"irr_cost_usd, irr_tokens, irr_quota and irr_quota_reset. The reason is a word from a " +
				"fixed list, never text from the conversation. Every program that can talk to that Herdr " +
				"server can read them. Nothing else on the pane is changed and no file is written. The " +
				"tokens end by themselves 60 seconds after irrlicht stops renewing them. Turning this " +
				"off removes them.",
		}},
	}
}
