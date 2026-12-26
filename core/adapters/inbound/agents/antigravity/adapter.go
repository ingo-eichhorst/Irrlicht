// Package antigravity provides an inbound adapter that watches Google
// Antigravity session transcripts. Antigravity ships two surfaces on one agent
// harness — the `agy` CLI and the Antigravity IDE — that write a byte-compatible
// transcript format into sibling stores:
//
//	CLI: ~/.gemini/antigravity-cli/brain/<conv-id>/.system_generated/logs/transcript.jsonl
//	IDE: ~/.gemini/antigravity/brain/<conv-id>/.system_generated/logs/transcript.jsonl
//
// Discovery is transcript-first, so one adapter covers both surfaces: each
// transcript file is one session regardless of how many OS processes exist. The
// IDE hosts N conversations in one Electron process (no per-conversation PID),
// which is fine — sessions with PID==0 are first-class, with state derived
// entirely from transcript activity. The `agy` CLI is a standalone native
// binary (1 process ↔ 1 conversation), so the ExactName matcher adds optional
// liveness + terminal-jump enrichment for CLI sessions only. Homebrew installs
// that binary under the name `antigravity`; DiscoverPID finds both (pid.go),
// the host gate (#784) judges and the matcher finds only `agy`. So a Homebrew CLI
// is not judged by what started it, gets no row before its first prompt, does
// not make the permission wizard list Antigravity as running, and does not
// keep an old transcript in its folder from being skipped as an orphan (#576).
//
// Two layout wrinkles drive the Source declaration (see agent.go):
//   - the CLI and IDE brain stores are sibling-but-separate, so the Source
//     declares the IDE store via ExtraDirs (rooting at the shared ~/.gemini
//     parent would collide with the Gemini CLI adapter's ~/.gemini/tmp);
//   - the transcript filename is the constant transcript.jsonl, so the session
//     ID comes from the <conv-id> directory via SessionIDFromPath, which also
//     skips the sibling transcript_full.jsonl (the unfiltered view).
package antigravity

import "path/filepath"

// AdapterName identifies sessions originating from Antigravity (CLI or IDE).
const AdapterName = "antigravity"

// ProcessName is the CLI's command name. Antigravity's `agy` is a standalone
// native binary, so ExactName{agy} matches it directly (no Node wrapper, unlike
// Gemini CLI). The IDE has no per-conversation process and is covered
// transcript-only.
const ProcessName = "agy"

// brewProcessName is the CLI's process name when Homebrew's antigravity-cli cask
// installed it: `agy` is then a script that execs
// <prefix>/Caskroom/antigravity-cli/<version>/antigravity (seen with 1.6.4).
// brewCaskDir is the directory in that path that tells the CLI from the IDE,
// whose own binary may be called `antigravity` too.
const (
	brewProcessName = "antigravity"
	brewCaskDir     = "antigravity-cli"
)

// transcriptFilename is the constant basename of the filtered transcript view.
// The sibling transcript_full.jsonl (unfiltered) is ignored — see
// sessionIDFromPath.
const transcriptFilename = "transcript.jsonl"

// cliBrainDir / ideBrainDir are the two $HOME-relative brain stores. The CLI
// writes under antigravity-cli/, the IDE under antigravity/ (same layout).
const (
	cliBrainDir = ".gemini/antigravity-cli/brain"
	ideBrainDir = ".gemini/antigravity/brain"
)

// systemGeneratedDirName / logsDirName are the two directories between a
// conversation directory and its transcript. Named rather than spelled inline
// because since #1723 there are two readers of the layout that must agree:
// sessionIDFromPath walks UP it to derive a session id, and the hook
// receiver's conversationTranscriptPath (hooks.go) composes DOWN it from a
// conversation id the hook payload delivers. A drift between the two would
// mint a second session per conversation, which is the exact failure
// sessionIDFromPath's transcript_full.jsonl exclusion exists to prevent.
// TestTranscriptPathForRoundTripsThroughSessionIDFromPath pins the pair.
const (
	systemGeneratedDirName = ".system_generated"
	logsDirName            = "logs"
)

// sessionIDFromPath derives the conversation ID from a transcript path and
// reports "" for any file the adapter does not own. Antigravity writes
//
//	<brain>/<conv-id>/.system_generated/logs/transcript.jsonl
//
// so the session ID is the <conv-id> directory three levels above the file.
// Only the filtered transcript.jsonl is accepted; the sibling
// transcript_full.jsonl (and anything else) returns "" so the watcher skips it,
// minting exactly one session per conversation.
func sessionIDFromPath(path string) string {
	if filepath.Base(path) != transcriptFilename {
		return ""
	}
	logs := filepath.Dir(path)
	if filepath.Base(logs) != logsDirName {
		return ""
	}
	sysGen := filepath.Dir(logs)
	if filepath.Base(sysGen) != systemGeneratedDirName {
		return ""
	}
	conv := filepath.Base(filepath.Dir(sysGen))
	if conv == "" || conv == "." || conv == string(filepath.Separator) {
		return ""
	}
	return conv
}
