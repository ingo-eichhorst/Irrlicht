package kiroide

import (
	"path/filepath"
	"strings"

	"irrlicht/core/adapters/inbound/agents/kirov3"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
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
func DiscoverPID(_, transcriptPath string, _ func([]int) int) (int, error) {
	pid := ideLeasePID(transcriptPath)
	if pid <= 0 || !isLiveKiroProcess(pid) {
		return 0, nil
	}
	return pid, nil
}

// OwnsSharedPID reports whether the session at transcriptPath still holds a
// Kiro IDE lease naming pid. One extension host serves every chat in a Kiro
// window and leases each of them, so several root sessions legitimately share
// its PID; each keeps it only while its own lease says so.
func OwnsSharedPID(_, transcriptPath string, pid int) bool {
	return pid > 0 && ideLeasePID(transcriptPath) == pid
}

// ideLeasePID returns the pid named by the Kiro IDE lease of the session at
// transcriptPath, or 0 when there is no lease or it was written by another
// client. It is the one place both DiscoverPID and OwnsSharedPID read a lease.
func ideLeasePID(transcriptPath string) int {
	lease := kirov3.ReadLease(leaseDir(), filepath.Base(filepath.Dir(transcriptPath)))
	if lease == nil || lease.ClientName != kirov3.ClientNameIDE {
		return 0
	}
	return lease.PID
}

// isLiveKiroProcess reports whether pid is alive and its argv names a Kiro
// IDE process. A test replaces it; production reads the process table.
var isLiveKiroProcess = func(pid int) bool {
	if !processlifecycle.IsAlive(pid) {
		return false
	}
	argv, err := processlifecycle.Observer().ArgvOf(pid)
	if err != nil || len(argv) == 0 {
		return false
	}
	return strings.Contains(strings.Join(argv, " "), kiroBundleMarker)
}
