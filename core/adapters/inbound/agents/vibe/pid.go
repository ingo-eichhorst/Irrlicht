package vibe

import (
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
)

// DiscoverPID finds the Vibe process for a session by CWD match against the
// full command line (processCmdPattern), narrowed to the session by working
// directory: the session's process keeps the session's cwd as its OS cwd.
// For Vibe 2.x that process is the Python interpreter running the `vibe`
// console-script, whose OS process name is the interpreter, not "vibe"; for
// Vibe 3.x it is vibe-rs, which the `vibe` script execs in the same PID
// (#2188, measured).
//
// The transcript carries no cwd; when the caller has none yet (the first
// discovery attempt races sidecar enrichment), fall back to the session's
// meta.json (sidecarPath: beside a 2.x messages.jsonl, in the unified/<id>/
// folder above a 3.x segment).
//
// Vibe 3's helper processes are dropped by isHelperArgv, the same predicate
// the scanner applies: vibe-app-server shares the session's cwd and matches
// the pattern while it starts.
func DiscoverPID(cwd, transcriptPath string, disambiguate func([]int) int) (int, error) {
	if cwd == "" {
		cwd = cwdFromSidecar(transcriptPath)
	}
	return discoverByCWDAndCmdLine(processCmdPattern, cwd, disambiguate, isHelperArgv)
}

// discoverByCWDAndCmdLine is the OS-level cwd and command-line match with
// vibe-rs's helpers excluded by argv. A package variable so a test can stand
// in for the real pgrep call (geminicli's pid.go has the same seam).
var discoverByCWDAndCmdLine = processlifecycle.DiscoverPIDByCWDAndCmdLineExcludingArgv
