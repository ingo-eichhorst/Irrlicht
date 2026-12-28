package kiroide

import (
	"regexp"

	"irrlicht/core/adapters/inbound/agents/kirov3"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
)

// PermissionKeyTranscripts gates all Kiro IDE monitoring.
const PermissionKeyTranscripts = "transcripts"

// processCmdPattern matches Kiro IDE's main process and nothing else:
// /Applications/Kiro.app/Contents/MacOS/Kiro, optionally followed by
// arguments (a workspace path when launched from a shell). It must not match
// the "Kiro Helper*" processes (their binaries live under Contents/Frameworks/),
// kiro-cli's "/Applications/Kiro CLI.app/..." bundle, or a bare Electron. All
// four shapes are pinned by TestProcessCmdRegex.
const processCmdPattern = `(^|/)Kiro\.app/Contents/MacOS/Kiro( |$)`

var processCmdRegex = regexp.MustCompile(processCmdPattern)

// isKiroMainArgv reports whether argv is Kiro IDE's main process. A nil argv
// (unreadable) does not match.
func isKiroMainArgv(argv []string) bool {
	return len(argv) > 0 && processCmdRegex.MatchString(argv[0])
}

// Source is the adapter's transcript-tree declaration.
func Source() agent.Source {
	return agent.FilesUnderRoot{
		Dir:                     sessionsDir(),
		SessionIDFromPath:       sessionIDFromPath,
		ParentSessionIDFromPath: parentSessionIDFromPath,
		Parser: agent.JSONLineParser{
			NewParser: func() agent.LineParser { return &kirov3.Parser{} },
		},
	}
}

// Agent returns the Kiro IDE adapter registration.
//
// Kiro IDE exposes no hook system the daemon can use, so the adapter is
// observe-only (the junie pattern): one transcripts permission and no hooks.
func Agent() agent.Agent {
	return agent.Agent{
		Usage: usageCoverage(),
		Identity: agent.Identity{
			Name:         AdapterName,
			DisplayName:  "Kiro IDE",
			IconSVGLight: iconSVGLight,
			IconSVGDark:  iconSVGDark,
		},
		Process: agent.Process{
			Match:         agent.CommandPattern{Regex: processCmdRegex},
			PIDForSession: DiscoverPID,
			// Every chat in a Kiro window binds to the window's one extension
			// host (the lease pid), so the roots share that PID (the
			// opencode 2.x precedent).
			SharedPIDOwner: OwnsSharedPID,
			// The main Kiro process hosts sessions rather than being one: the
			// scanner mints no pre-session for it. Sessions bind to the
			// extension host, whose argv this does not match, so the
			// host-bound idle TTL (PIDManager.onSessionHost) does not apply to
			// them: a chat stays while its window's extension host lives.
			SessionHostArgv: isKiroMainArgv,
		},
		Source: Source(),
		Permissions: []agent.Permission{
			{
				Key:             PermissionKeyTranscripts,
				Kind:            permission.KindObserve,
				Title:           "Read session transcripts",
				FeatureUnlocked: "Session list, timeline, state, model & context-window usage",
				Touches: "Reads Kiro session files under ~/.kiro/sessions/ and session " +
					"leases under ~/.kiro/session-leases/ (or under $KIRO_HOME if KIRO_HOME is set)",
				Detail: "Tails messages.jsonl files under ~/.kiro/sessions/<workspace>/<session>/ " +
					"to derive session state and activity, and reads the session.json " +
					"beside each for the model, its context window, the working directory " +
					"and status. Reads the " +
					"lease files under ~/.kiro/session-leases/ to tell Kiro IDE sessions " +
					"from kiro-cli ones in the same store, to bind a session to the " +
					"Kiro process serving it, and to remove a session whose Kiro process " +
					"has ended. Read-only — no file is ever modified. " +
					"Toggling off stops all reading immediately.",
			},
		},
	}
}

// usageCoverage declares what this adapter counts (#2061): nothing. A V3
// session reports no token counts at all — its usage_summary rows carry Kiro
// credits, a billing unit that is not converted to dollars (the copilot
// precedent, #1256: vendor billing units are not reconstructed into cost).
func usageCoverage() *session.UsageCoverage {
	return &session.UsageCoverage{}
}
