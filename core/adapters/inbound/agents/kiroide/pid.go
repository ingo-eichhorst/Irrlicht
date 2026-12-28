package kiroide

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"irrlicht/core/adapters/inbound/agents/kirov3"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/domain/agent"
)

// kiroBundleMarker is the path component every Kiro IDE process carries in
// its argv: the main process is /Applications/Kiro.app/Contents/MacOS/Kiro,
// and the extension host that holds the leases is
// /Applications/Kiro.app/Contents/Frameworks/Kiro Helper (Plugin).app/... —
// both observed with `ps` while Kiro IDE 1.5.49 ran. kiro-cli's desktop
// bundle is "Kiro CLI.app", which does not contain it.
const kiroBundleMarker = "/Kiro.app/Contents/"

// DiscoverPID binds a session to the process holding its lease.
//
// The lease's pid is Kiro's extension host, which serves every chat in its
// window, so several sessions bind the same PID (see the shared-owner
// declaration in agent.go). The PID is trusted only while it is alive AND its
// argv still names a Kiro IDE process — a lease left behind by a crash can
// name a PID the OS has since reused. A session with no usable lease gets PID
// 0 and stays transcript-only, the antigravity IDE precedent: there is no
// process-scan fallback, because a scan cannot tell which of one window's
// sessions a process serves.
//
// A killed Kiro leaves its leases behind, and each stays until its chat is opened
// again (replaydata/agents/kiro-ide/prerequisites.md). Such a lease proves that
// the chat's process is gone, which is agent.ErrOwnerGone; see ownerGone.
func DiscoverPID(_, transcriptPath string, _ func([]int) int) (int, error) {
	lease := ideLease(transcriptPath)
	if lease == nil {
		return 0, nil
	}
	if isLiveKiroProcess(lease.PID) {
		return lease.PID, nil
	}
	if ownerGone(lease, transcriptPath) {
		return 0, agent.ErrOwnerGone
	}
	return 0, nil
}

// ownerGone reports whether lease proves that the process the chat belonged to
// has ended. Two things keep it from being a proof:
//
//   - The lease was written on another host, whose process ids are not ours.
//   - The transcript was written later than the lease's process can have written
//     it: more than two beats after its last one. Then another Kiro is at work
//     on the chat. Kiro puts its own lease in place of a dead one before it
//     writes to the chat, but goes on without a lease when it cannot write one
//     (both read in the 1.7.76 extension bundle).
func ownerGone(lease *kirov3.Lease, transcriptPath string) bool {
	if !lease.ThisHost {
		return false
	}
	fi, err := os.Stat(transcriptPath)
	if err != nil || fi.ModTime().After(lease.Beat.Add(2*kirov3.BeatInterval)) {
		return false
	}
	return processlifecycle.IsGone(lease.PID) || isOtherProgram(lease.PID)
}

// OwnsSharedPID reports whether the session at transcriptPath still holds a
// Kiro IDE lease naming pid. One extension host serves every chat in a Kiro
// window and leases each of them, so several root sessions legitimately share
// its PID; each keeps it only while its own lease says so.
func OwnsSharedPID(_, transcriptPath string, pid int) bool {
	lease := ideLease(transcriptPath)
	return pid > 0 && lease != nil && lease.PID == pid
}

// ideLease returns the Kiro IDE lease of the session at transcriptPath, or nil
// when there is none that can be read or another client wrote it. It is the one
// place this package reads a lease to find a process.
func ideLease(transcriptPath string) *kirov3.Lease {
	lease := kirov3.ReadLease(leaseDir(), filepath.Base(filepath.Dir(transcriptPath)))
	if lease == nil || lease.ClientName != kirov3.ClientNameIDE {
		return nil
	}
	return lease
}

// isLiveKiroProcess reports whether pid is alive and its argv names a Kiro
// IDE process. A test replaces it; production reads the process table.
var isLiveKiroProcess = func(pid int) bool {
	if !processlifecycle.IsAlive(pid) {
		return false
	}
	argv := processlifecycle.ReadArgv(pid) // nil when unreadable
	return len(argv) > 0 && strings.Contains(strings.Join(argv, " "), kiroBundleMarker)
}

// isOtherProgram reports whether pid is alive and provably no Kiro: the OS gave
// the id of an ended Kiro to another program. It asks for more than the absence
// of kiroBundleMarker, which a live Kiro lacks when its app was renamed or on
// Linux: a command line that can be read and does not have the word kiro
// anywhere. It answers only on macOS, the one system where Kiro's processes
// have been looked at.
func isOtherProgram(pid int) bool {
	if !kiroProcessesKnown {
		return false
	}
	argv := readArgv(pid) // nil when unreadable
	return len(argv) > 0 && !strings.Contains(strings.ToLower(strings.Join(argv, " ")), "kiro")
}

// kiroProcessesKnown and readArgv are variables for the tests.
var (
	kiroProcessesKnown = runtime.GOOS == "darwin"
	readArgv           = processlifecycle.ReadArgv
)
