// Package access is the door to the record of what agents accessed (#2375): the
// two permissions that allow the record and the names in it, and the handler
// that answers from it and deletes it.
package access

import (
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// Name is the pseudo-adapter the permissions are declared on: they belong to no
// agent.
const Name = "access-record"

// The permissions.
const (
	PermissionKeyCounts = "counts"
	PermissionKeyNames  = "names"
)

// PermissionDeclaration returns the consent declarations. Granting one needs no
// effect, because the recorder asks for it at every step. Taking one back deletes
// what it allowed.
func PermissionDeclaration(deleteAll, dropNames func() error) agent.Agent {
	return agent.Agent{
		Identity: agent.Identity{Name: Name, DisplayName: "What agents accessed"},
		Permissions: []agent.Permission{{
			Key:                   PermissionKeyCounts,
			Kind:                  permission.KindObserve,
			RequiresExplicitGrant: true,
			Title:                 "Keep a record of what agents accessed",
			FeatureUnlocked:       "Shows how often a session used each tool, files, the network, databases and secrets, and what was refused",
			Touches: "Keeps counts from the tool calls in the transcripts of Claude Code, Codex and Pi in the folder `access` of Irrlicht's data folder, " +
				"and answers GET /api/v1/access on this machine with them.",
			Detail: "For each session Irrlicht counts the calls of each tool, how many files, hosts, databases and secrets they named, " +
				"how many were refused, and when the last one was. It takes them from the transcripts it reads anyway, and reads the end of one " +
				"once more when its session is gone. It blocks nothing. " +
				"It never keeps what a file or an answer holds, a command, a search text, a web address or a secret's value. " +
				"What a shell command touches is worked out from its text, so it shows what was asked for, and a command that cannot be read with " +
				"confidence is counted as unknown. Any program that runs on this machine can ask for the record. " +
				"Other machines and web pages of other sites are refused, and the record is in no session list, relay, recording or diagnostics file. " +
				"A session's record is deleted 30 days after its last access. Turning this off deletes the whole record at once.",
			Remove: deleteAll,
		}, {
			Key:                   PermissionKeyNames,
			Kind:                  permission.KindObserve,
			RequiresExplicitGrant: true,
			Title:                 "Keep the names of what agents accessed",
			FeatureUnlocked:       "Shows which files, hosts, databases and secrets a session used, by name",
			Touches:               "Adds the names to the record of what agents accessed. It does nothing without that permission.",
			Detail: "Irrlicht keeps the path of each file, the name of each host and database, and the name, never the value, of each secret that a " +
				"tool call named, with how often and when it was used. Of a web address only the host is kept. At most 2000 names are kept for a session. " +
				"In a folder for which Irrlicht keeps numbers only, no names are kept. " +
				"Any program that runs on this machine can ask for the names. Turning this off deletes every name and keeps the counts.",
			Remove: dropNames,
		}},
	}
}
