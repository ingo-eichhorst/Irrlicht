// Package accounts is the door to the limits of the user's accounts for other
// programs on the same machine (issue #2374): the permission that opens it, and
// the handler behind it.
package accounts

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter the permission is declared on: it belongs to no
// agent.
const Name = "herdr-accounts"

// PermissionKey is its one permission.
const PermissionKey = "accounts"

// PermissionDeclaration returns the consent declaration. Apply and Remove are
// nil, because there is nothing to start or stop: the handler asks for the grant
// on every request.
func PermissionDeclaration() agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "Account limits for Herdr"},
		Permissions: []agent.Permission{{
			Key:  PermissionKey,
			Kind: permission.KindObserve,
			// It passes on what Irrlicht knows, which grant-all must not decide for
			// a person.
			RequiresExplicitGrant: true,
			Title:                 "Tell other programs how full your accounts are",
			FeatureUnlocked:       "An orchestrator can see how much of each account's limits is used, and by which sessions, before it starts an agent",
			Touches: "Answers GET /api/v1/accounts on this machine, which the `accounts` action of Irrlicht's Herdr plugin asks. " +
				"Irrlicht reads nothing more for it and asks no provider.",
			Detail: "The answer has, for each account Irrlicht has seen limits of: the provider, the plan, each limit window with " +
				"how much of it is used and when it resets, when that was read, and the ids of the sessions that used it, each with its part. " +
				"An account is named by a code made from its id, never by the id or an email address. " +
				"The answer holds no prompt, no reply, no file name and no key. " +
				"Any program that runs on this machine can ask, not only Herdr. Other machines and web pages of other sites are refused. " +
				"Irrlicht counts these figures on this machine in any case, in account-usage.json in its data folder. " +
				"Turning this off stops the answers at once.",
		}},
	}
}
