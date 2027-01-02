package services

import (
	"fmt"
	"strings"

	"irrlicht/core/domain/session"
)

// retainFinishedSession keeps the final usage of a root session that ended in
// a herdr pane (#2374), so the herdr usage action still finds it when it is
// asked just after the agent's process ended.
//
// A session removed while the daemon is starting is not kept: it ended while no
// daemon ran, and the record would say that it ended now. Nothing is kept
// without the launcher permission, which the pane comes from.
func (d *SessionDetector) retainFinishedSession(state *session.SessionState) {
	if d.finishedSessions == nil || !d.seeded.Load() || !isPaneRoot(state) || !d.pidMgr.launcherGranted() {
		return
	}
	err := d.finishedSessions.Retain(session.FinishedSession{
		HerdrPaneID:     state.Launcher.HerdrPaneID,
		HerdrSocketPath: state.Launcher.HerdrSocketPath,
		FinishedAt:      d.nowFn().Unix(),
		SessionID:       state.SessionID,
		Adapter:         state.Adapter,
		FirstSeen:       state.FirstSeen,
		Usage:           session.UsageSnapshot(d.finalMetrics(state)),
	})
	if err != nil {
		d.log.LogError(logComponentSessionDetector, state.SessionID,
			fmt.Sprintf("failed to keep the ended session's usage: %v", err))
	}
}

// isPaneRoot reports whether state is a root session with a known herdr pane.
// A proc-<pid> row stands for a process without a transcript yet, so it has no
// usage to keep.
func isPaneRoot(state *session.SessionState) bool {
	if state == nil || state.ParentSessionID != "" || strings.HasPrefix(state.SessionID, "proc-") {
		return false
	}
	return state.Launcher != nil && state.Launcher.HerdrPaneID != ""
}

// expireRecords drops what is kept of sessions for a time only, so it leaves the
// disk also when nobody asks for it.
func (d *SessionDetector) expireRecords() {
	d.expireFinishedSessions()
	d.enricher.access.Expire()
}

// RunRecordExpiryForTest runs one expireRecords pass.
func (d *SessionDetector) RunRecordExpiryForTest() { d.expireRecords() }

// expireFinishedSessions drops the ended sessions' usage that is older than the
// store keeps it, so it leaves the disk in time also when nobody asks.
func (d *SessionDetector) expireFinishedSessions() {
	if d.finishedSessions == nil {
		return
	}
	if err := d.finishedSessions.Expire(); err != nil {
		d.log.LogError(logComponentSessionDetector, "", fmt.Sprintf("finished-session expiry: %v", err))
	}
}
