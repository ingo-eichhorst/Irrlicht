package kimiaccountapi

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// NamePi is the pseudo-adapter of the permission for the login that Pi stores
// (issue #2396). It is not Name's: that permission names the files of Claude
// Code, and whoever granted it was not asked about Pi's.
const NamePi = "kimi-account-api-pi"

// PiPermissionDeclaration returns the consent declaration for the Kimi Code quota
// on Pi sessions. Like Name's it covers the login and the request it is sent
// with. It names one host only: Pi's provider kimi-coding is on api.kimi.com.
func PiPermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: NamePi, DisplayName: "Kimi Code plan quota on Pi"},
		Permissions: []agent.Permission{{
			Key:             agent.AccountAPIPermissionKey,
			Kind:            permission.KindObserve,
			Title:           "Read Kimi Code plan quota for Pi",
			FeatureUnlocked: "The 5-hour, weekly and monthly quota of a Kimi Code plan in the quota chip of a Pi session on the provider kimi-coding",
			Touches: "Reads the key or the access token of the kimi-coding entry in Pi's auth.json and the " +
				"addresses and headers of kimi-coding in the models.json beside it (~/.pi/agent/), and sends the " +
				"login, once per poll, to GET " +
				UsagesURL,
			Detail: "Only a Pi session whose own transcript names the provider kimi-coding is polled. Its login " +
				"is read from auth.json in the Pi directory that holds the session, and no other entry of that " +
				"file is decoded. Irrlicht never renews a login: an access token that has expired shows no quota " +
				"until Pi has renewed it. models.json is read to see whether you send kimi-coding or one of its " +
				"models to another address, or set a header that replaces the login; if you do, the login is not sent and no quota is shown. A key that is " +
				"a command or names an environment variable is not used. Irrlicht cannot see a provider address " +
				"that a Pi extension sets in its code, or a key given with --api-key: the quota shown is then the " +
				"one of the stored login. It has not been tried with a real plan yet, and Kimi may refuse the " +
				"login here. Kimi's own coding agent reads this address, but that agent's documentation does not " +
				"name it. Kimi's guidelines say that \"Kimi Code subscriptions are for interactive use only\", so " +
				"Kimi may block this read or act against your account. The login is never stored, logged or " +
				"shown, and Irrlicht never changes either file. Toggling off stops every further login read and " +
				"every further request for Pi sessions immediately and discards cached readings; a quota already " +
				"shown on a session is removed at the next sweep, which runs once a minute.",
			Apply:  apply,
			Remove: remove,
		}},
	}
}
