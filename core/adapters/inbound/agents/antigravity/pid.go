package antigravity

import (
	"path/filepath"
	"strings"

	"irrlicht/core/adapters/inbound/agents/processlifecycle"
)

// DiscoverPID finds the `agy` CLI process owning a session by matching the
// session's working directory against the running CLI processes. The cwd is the
// one a run_command tool call, history.jsonl or the conversation store names
// (see Parser.launchFolder).
//
// PID binding is optional enrichment for the CLI surface only — it adds process
// liveness and terminal-jump. IDE sessions have no per-conversation process and
// simply never bind (PID stays 0), which transcript-first discovery treats as
// first-class.
//
// agy is a standalone native binary (1 process ↔ 1 conversation), so its name
// and cwd suffice. The name is read from argv because the CLI has two
// (isOtherProcess). When two sessions share a cwd the
// caller's claimed-aware disambiguator picks the highest unclaimed PID; with no
// disambiguator (nil caller) we fall back to the lowest PID.
func DiscoverPID(cwd, transcriptPath string, disambiguate func([]int) int) (int, error) {
	if disambiguate == nil {
		disambiguate = lowestPID
	}
	return discoverByCWD(processCmdPattern, cwd, disambiguate, isOtherProcess)
}

// processCmdPattern lists the processes isOtherProcess then judges. It reads the
// whole command line, so it also lists the IDE and an editor with a file called
// agy open. `( |$)` and not `\s`: macOS pgrep knows no `\s` (see opencode's
// processCmdPattern).
const processCmdPattern = `(^|/)(` + ProcessName + `|` + brewProcessName + `)( |$)`

// isOtherProcess reports whether argv is not the CLI's: argv[0] is neither
// `agy` nor Homebrew's `antigravity` below its cask directory. An argv that
// cannot be read is not excluded, as Process.ExcludeArgv's contract asks.
func isOtherProcess(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	switch filepath.Base(argv[0]) {
	case ProcessName:
		return false
	case brewProcessName:
		return !strings.Contains(argv[0], "/"+brewCaskDir+"/")
	}
	return true
}

// discoverByCWD is the OS-level command-line + cwd match. A package variable so
// tests can stub it in place of the real process listing.
var discoverByCWD = processlifecycle.DiscoverPIDByCWDAndCmdLineExcludingArgv

// lowestPID picks the smallest PID among matches — the default when the caller
// supplies no claimed-aware disambiguator.
func lowestPID(pids []int) int {
	best := 0
	for _, p := range pids {
		if best == 0 || p < best {
			best = p
		}
	}
	return best
}
