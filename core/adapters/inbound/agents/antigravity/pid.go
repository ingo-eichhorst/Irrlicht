package antigravity

import (
	"path/filepath"
	"strings"

	"irrlicht/core/adapters/inbound/agents/processlifecycle"
)

// DiscoverPID finds the `agy` CLI process a conversation runs in (runsIn). The
// working directory decides only where that cannot: when no process has the files
// open, and when a shared server has them (isServer), which does not tell whose
// terminal it is. It is the directory a run_command tool call, history.jsonl or
// the conversation store names (see Parser.launchFolder). When several processes
// share it the caller's claimed-aware disambiguator picks the highest unclaimed
// PID; with no disambiguator (nil caller) we fall back to the lowest PID.
//
// PID binding is optional enrichment for the CLI surface only — it adds process
// liveness and terminal-jump. IDE sessions have no per-conversation process and
// simply never bind (PID stays 0), which transcript-first discovery treats as
// first-class.
//
// The answer may be a process another conversation holds; mayClaimPID then
// decides which one has it.
func DiscoverPID(cwd, transcriptPath string, disambiguate func([]int) int) (int, error) {
	if isIDEConversation(transcriptPath) {
		return 0, nil
	}
	pid, _, err := runsIn(transcriptPath)
	if err != nil || pid != 0 && !isServer(processlifecycle.ReadArgv(pid)) {
		return pid, err
	}
	if disambiguate == nil {
		disambiguate = lowestPID
	}
	return discoverByCWD(processCmdPattern, cwd, disambiguate, isOtherProcess)
}

// runsIn returns the process that has the conversation open, 0 for none, and
// whether it is on the screen there. By the presence lock agy itself knows that a
// conversation is open ("Conversation already open", since 1.1.10). Looked at with
// agy 1.6.4 on macOS:
//
//   - A process has the lock of the conversation on its screen open and no other:
//     from before the transcript exists, also while it is idle, until it shows
//     another one (/new, /resume, /fork) or ends, also by SIGKILL.
//   - It has the store open only while the conversation is in use and about 30 s
//     longer, so for a while it has the stores of two. The store answers for a
//     conversation opened by a second agy, which never gets the lock, and for a
//     subagent, which has none.
func runsIn(transcriptPath string) (pid int, onScreen bool, err error) {
	if pid, err = writerOf(presenceLockPath(transcriptPath)); err != nil || pid != 0 {
		return pid, true, err
	}
	pid, err = writerOf(storePathForTranscript(transcriptPath))
	return pid, false, err
}

// hostGatePID finds the process the host gate (#784) judges: only one called
// `agy`. The gate never judged the Homebrew CLI, because it was looked up by that
// name alone, so its sessions are shown in every terminal. Judging it would hide
// them in each one the gate does not know, such as zellij (#2330). An `agy usage`
// in the same folder is not judged in the CLI's place.
func hostGatePID(cwd, _ string, disambiguate func([]int) int) (int, error) {
	return processlifecycle.DiscoverPIDByCWDExcludingArgv(ProcessName, cwd, disambiguate, isUsageRun)
}

// mayClaimPID decides whether a conversation may have pid, which was found for it.
// holderPath is the transcript of the conversation that has the process now, and
// whose row goes if this one gets it; "" when none does.
//
//   - A conversation that is on pid's screen keeps pid.
//   - Otherwise one that runs in pid gets it, and one that runs in another process
//     does not.
//   - Where only the folder named pid, it is a guess: it is given when it is free,
//     and by a holder that is on no screen to a conversation on the screen of a
//     shared server's terminal.
//   - An IDE conversation gets none. It could take that of a CLI in its folder.
//
// When it cannot be looked up, the answer is no.
func mayClaimPID(pid int, transcriptPath, holderPath string) bool {
	if isIDEConversation(transcriptPath) {
		return false
	}
	holderShownBy, err := writerOf(presenceLockPath(holderPath))
	if err != nil || holderShownBy == pid {
		return false
	}
	runs, onScreen, err := runsIn(transcriptPath)
	switch {
	case err != nil:
		return false
	case runs == pid:
		return true
	case runs == 0:
		return holderPath == ""
	}
	return holderShownBy == 0 && onScreen && isServer(processlifecycle.ReadArgv(runs))
}

// presenceLockPath is the file an agy has open while the conversation is on its
// screen, or "" when the path is no transcript.
func presenceLockPath(transcriptPath string) string {
	conv := sessionIDFromPath(transcriptPath)
	if conv == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(storePathForTranscript(transcriptPath)), "..", "presence", conv+".lock")
}

// isIDEConversation reports whether the transcript is from the IDE's store.
func isIDEConversation(transcriptPath string) bool {
	return strings.Contains(transcriptPath, "/"+ideBrainDir+"/")
}

// IsCLIConversation reports whether the transcript is from the agy CLI's store.
func IsCLIConversation(transcriptPath string) bool {
	return strings.Contains(transcriptPath, "/"+cliBrainDir+"/")
}

// processCmdPattern lists the processes isOtherProcess then judges. It reads the
// whole command line, so it also lists the IDE and an editor with a file called
// agy open. `( |$)` and not `\s`: macOS pgrep knows no `\s` (see opencode's
// processCmdPattern).
const processCmdPattern = `(^|/)(` + ProcessName + `|` + brewProcessName + `)( |$)`

// isOtherProcess reports whether argv is not that of a CLI someone sits at:
// argv[0] is neither `agy` nor Homebrew's `antigravity` below its cask directory,
// or it is a server or an `agy usage`. An argv that cannot be read is not excluded,
// as Process.ExcludeArgv's contract asks.
func isOtherProcess(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if isServer(argv) || isUsageRun(argv) {
		return true
	}
	switch filepath.Base(argv[0]) {
	case ProcessName:
		return false
	case brewProcessName:
		return !strings.Contains(argv[0], "/"+brewCaskDir+"/")
	}
	return true
}

// isServer reports whether argv is that of an agy that runs the conversations of
// other terminals and has their files open: `agy server run`, as seen with 1.6.4.
// `agy remote-control` is named by agy's help text; it was not run.
func isServer(argv []string) bool {
	return len(argv) > 1 && (argv[1] == "server" || argv[1] == "remote-control")
}

// isUsageRun reports whether argv is that of `agy usage`, which prints the plan's
// quota and ends, so nobody sits at it. Irrlicht itself runs one every few minutes
// while the plan quota is switched on (core/adapters/outbound/antigravityusage,
// issue #2366); one that somebody else runs is no session either. Only
// --log-file may stand before the command: after any other option, `usage` can be
// that option's value, such as the prompt of `agy -p usage`.
func isUsageRun(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	args := argv[1:]
	switch {
	case len(args) > 1 && args[0] == "--log-file":
		args = args[2:]
	case len(args) > 0 && strings.HasPrefix(args[0], "--log-file="):
		args = args[1:]
	}
	return len(args) > 0 && args[0] == "usage"
}

// discoverByCWD is the OS-level command-line + cwd match, and writerOf names the
// process that has a file open for writing (0 for none, and for the path "").
// Package variables so tests can stub them.
var (
	discoverByCWD = processlifecycle.DiscoverPIDByCWDAndCmdLineExcludingArgv
	writerOf      = processlifecycle.DiscoverPIDByTranscriptWriter
)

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
