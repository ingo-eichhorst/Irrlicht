package antigravity

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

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
//
// The answer may be a process another conversation in the folder holds; mayClaimPID
// then decides which one has it.
func DiscoverPID(cwd, transcriptPath string, disambiguate func([]int) int) (int, error) {
	if disambiguate == nil {
		disambiguate = lowestPID
	}
	return discoverByCWD(processCmdPattern, cwd, disambiguate, isOtherProcess)
}

// hostGatePID finds the process the host gate (#784) judges: only one called
// `agy`. The gate never judged the Homebrew CLI, because it was looked up by that
// name alone, so its sessions are shown in every terminal. Judging it would hide
// them in each one the gate does not know, such as zellij (#2330).
func hostGatePID(cwd, _ string, disambiguate func([]int) int) (int, error) {
	return processlifecycle.DiscoverPIDByCWD(ProcessName, cwd, disambiguate)
}

// mayClaimPID decides whether a conversation may have the process DiscoverPID
// found in its folder, which can be another conversation's. holderPath is the
// transcript of the conversation that has the process, "" when none does.
//
//   - An IDE conversation has no process of its own, so it gets none.
//   - A free process is refused to a conversation whose agy ended.
//   - A held one goes only to a conversation that is open and not older than the
//     holder: the one a running agy moved on to (/new) is both when its first line
//     is written. An idle one can be refused here, because its store is closed
//     like that of one that ended; its next prompt opens the store again.
//
// A store that is not there or cannot be looked at decides nothing.
func mayClaimPID(transcriptPath, holderPath string) bool {
	if isIDEConversation(transcriptPath) {
		return false
	}
	closed, ended := storeClosed(transcriptPath)
	if holderPath == "" {
		return !ended
	}
	return !closed && !startedBefore(transcriptPath, holderPath)
}

// storeClosed reports that no agy has the conversation's store open, and whether
// that is because agy ended. The running CLI keeps the store open in WAL mode, and
// the last one to close it removes the -wal file. Looked at with agy 1.6.4: the
// file was there with the first transcript line and was gone after agy ended by
// SIGHUP, SIGTERM, SIGINT or its window's closing. A killed agy (SIGKILL) leaves
// the file, so its conversation counts as open.
//
// A running agy closes the store of an idle conversation too, 30 s after the last
// transcript line. idleClose tells the two apart.
//
// An empty -wal file counts as none, because opening a closed store read-only,
// as dbmetrics.go and storefolder.go do, leaves one behind.
func storeClosed(transcriptPath string) (closed, ended bool) {
	dbPath := storePathForTranscript(transcriptPath) // "" fails the first Stat
	store, err := os.Stat(dbPath)
	if err != nil {
		return false, false
	}
	wal, err := os.Stat(dbPath + "-wal")
	if gone := errors.Is(err, fs.ErrNotExist) || err == nil && wal.Size() == 0; !gone {
		return false, false
	}
	lines, err := os.Stat(transcriptPath)
	return true, err == nil && store.ModTime().Sub(lines.ModTime()) < idleClose
}

// idleClose separates the last write to the store of a conversation whose agy
// ended from that of an idle one. With agy 1.6.4 it came 0.04 to 2.2 s after the
// last transcript line in seven that ended, and 30.0 s after it in five that a
// running agy closed while no daemon read them. While one did it also came
// sooner, 0.1 s in one case; such a conversation was looked up long before.
const idleClose = 15 * time.Second

// startedBefore reports whether conversation a began before b, by the created_at
// of their first lines, which agy writes to the second. False when either cannot
// be read. The daemon's own FirstSeen is no substitute: at a daemon start it
// follows the order the transcripts are scanned in, newest first.
func startedBefore(a, b string) bool {
	begunA, begunB := firstLineTime(a), firstLineTime(b)
	return !begunA.IsZero() && !begunB.IsZero() && begunA.Before(begunB)
}

func firstLineTime(transcriptPath string) time.Time {
	f, err := os.Open(transcriptPath)
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	var line struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if json.NewDecoder(f).Decode(&line) != nil {
		return time.Time{}
	}
	return line.CreatedAt
}

// isIDEConversation reports whether the transcript is from the IDE's store.
func isIDEConversation(transcriptPath string) bool {
	return strings.Contains(transcriptPath, "/"+ideBrainDir+"/")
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
