package kirov3

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// LeaseDirName is the directory, beside the sessions root, where a running
// Kiro client holds one lease file per open session:
// <kiro-home>/session-leases/<session-id>.lease. Captured live while Kiro IDE
// 1.5.49 ran (2026-11-30); the file was removed when Kiro quit.
const LeaseDirName = "session-leases"

// leaseSuffix is the lease file's extension.
const leaseSuffix = ".lease"

// ClientNameIDE is the clientName a Kiro IDE lease carries (observed live).
const ClientNameIDE = "kiro-ide"

// Lease is the part of a lease file the monitor reads. The observed file is
//
//	{"v":1,"pid":57826,"parentPid":57475,"instanceId":"…","hostId":"…",
//	 "acquiredAt":"…","token":"…","clientName":"kiro-ide"}
//
// where pid was the extension host ("Kiro Helper (Plugin)") and parentPid the
// main Kiro process. The lease's token and host id are deliberately not
// decoded: the monitor needs neither, and a value it never holds is one it
// can never log or expose.
type Lease struct {
	PID        int    `json:"pid"`
	ParentPID  int    `json:"parentPid"`
	ClientName string `json:"clientName"`
}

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
	data, err := os.ReadFile(filepath.Join(leaseDir, sessionID+leaseSuffix))
	if err != nil {
		return nil
	}
	var l Lease
	if json.Unmarshal(data, &l) != nil {
		return nil
	}
	return &l
}
