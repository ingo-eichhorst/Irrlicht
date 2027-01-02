package zaiaccountapi

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// NamePi is the pseudo-adapter of the permission for the key that Pi stores
// (issue #2396). It is not Name's: that permission names the files of Claude
// Code, and whoever granted it was not asked about Pi's.
const NamePi = "zai-account-api-pi"

// PiPermissionDeclaration returns the consent declaration for the GLM Coding Plan
// quota on Pi sessions. Like Name's it covers the key and the request it is sent
// with.
func PiPermissionDeclaration(apply, remove func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: NamePi, DisplayName: "Z.ai coding plan quota on Pi"},
		Permissions: []agent.Permission{{
			Key:             agent.AccountAPIPermissionKey,
			Kind:            permission.KindObserve,
			Title:           "Read Z.ai coding plan quota for Pi",
			FeatureUnlocked: "GLM Coding Plan usage in the quota chip of a Pi session on the provider zai",
			Touches: "Reads the key of the zai entry in Pi's auth.json and the addresses and headers of zai in " +
				"the models.json beside it (~/.pi/agent/), and sends the key, once per poll, to GET " + QuotaURL,
			Detail: "Only a Pi session whose own transcript names the provider zai is polled. Its key is read " +
				"from auth.json in the Pi directory that holds the session, and no other entry of that file is " +
				"decoded. models.json is read to see whether you send zai or one of its models to another " +
				"address, or set a header that replaces the key; if you do, the key is not sent and no quota is " +
				"shown. A key that is a command or " +
				"names an environment variable is not used. Irrlicht cannot see a provider address that a Pi " +
				"extension sets in its code, or a key given with --api-key: the quota shown is then the one of " +
				"the stored key. It has not been tried with a real plan on Pi yet. The key is never stored, " +
				"logged or shown, and Irrlicht never changes either file. Z.ai's own usage plugin for Claude " +
				"Code reads this address too, but Z.ai's documentation does not list it, and its terms limit the " +
				"GLM Coding Plan to supported tools, so Z.ai may block this read or act against your account. " +
				"Toggling off stops every further key read and every further request for Pi sessions " +
				"immediately and discards cached readings; a reading already shown on a session is removed at " +
				"the next sweep, which runs once a minute.",
			Apply:  apply,
			Remove: remove,
		}},
	}
}
