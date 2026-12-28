package kirov3

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// LeaseDirName is the directory, beside the sessions root, where a running
// Kiro client holds one lease file per open session:
// <kiro-home>/session-leases/<session-id>.lease. Captured live while Kiro IDE
// 1.5.49 ran (2026-11-30); the file was removed when Kiro quit.
const LeaseDirName = "session-leases"

// leaseSuffix is the lease file's extension.
const leaseSuffix = ".lease"

// The clientName a lease carries, observed in leases of Kiro IDE 1.5.49 to
// 1.7.76 and of kiro-cli 3.14.0.
const (
	ClientNameIDE = "kiro-ide"
	ClientNameCLI = "kiro-cli"
)

// Lease is the part of a lease file the monitor reads. The observed file is
//
//	{"v":1,"pid":57826,"parentPid":57475,"instanceId":"…","hostId":"…",
//	 "acquiredAt":"…","token":"…","clientName":"kiro-ide"}
//
// where pid was the extension host ("Kiro Helper (Plugin)") and parentPid the
// main Kiro process. Only what the monitor uses is kept; the token is not
// decoded and the host id only compared, because a value it never holds is one
// it can never log or expose.
type Lease struct {
	PID        int    `json:"pid"`
	ClientName string `json:"clientName"`
	// ThisHost reports whether the lease was written on this host. PID says
	// nothing about this host's processes otherwise: a Kiro home can be shared
	// with another machine or a container. Kiro writes os.hostname() there and
	// compares it the same way (read in the 1.7.76 extension bundle).
	ThisHost bool `json:"-"`
	// Beat is the file's mtime, the last sign of life of the process that holds
	// the lease: Kiro touches the file every BeatInterval.
	Beat time.Time `json:"-"`
}

// BeatInterval is how often Kiro touches a lease it holds, 30000 ms in the
// 1.7.76 extension bundle.
const BeatInterval = 30 * time.Second

// LeaseDir returns the lease directory for a sessions root:
// <kiro-home>/sessions → <kiro-home>/session-leases.
func LeaseDir(sessionsRoot string) string {
	return filepath.Join(filepath.Dir(sessionsRoot), LeaseDirName)
}

// ReadLease reads the lease for sessionID from leaseDir. It returns nil when
// there is no lease (the client is not running, or never leased the session)
// or the file does not parse.
func ReadLease(leaseDir, sessionID string) *Lease {
	if leaseDir == "" || sessionID == "" {
		return nil
	}
	path := filepath.Join(leaseDir, sessionID+leaseSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil
	}
	var file struct {
		Lease
		HostID string `json:"hostId"`
	}
	if json.Unmarshal(data, &file) != nil {
		return nil
	}
	host, _ := os.Hostname() // "" when it cannot be read
	file.ThisHost = sameHost(file.HostID, host)
	file.Beat = fi.ModTime()
	return &file.Lease
}

// sameHost reports whether a lease's host id is host. Two unknown names are not
// the same host.
func sameHost(hostID, host string) bool {
	return host != "" && hostID == host
}
