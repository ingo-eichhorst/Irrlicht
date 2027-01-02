package services

import (
	"maps"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// SetSessionRefs makes refs the labels sessionID has from source (#2373). Those
// from other sources stay.
//
// A session's cost rows carry its refs, and the cost since its last row is
// charged to the next one. So with closeOld the cost so far is written under the
// refs the session had before they change. Without it that cost goes to the new
// ones, which is right for a session whose labels are read for the first time.
//
// Like SetProviderRateLimit it loads and saves under the session-state lock,
// leaves UpdatedAt alone, and expects its caller to come back: a save from a copy
// that was listed earlier can undo it.
func (d *SessionDetector) SetSessionRefs(sessionID, source string, refs session.Refs, closeOld bool) {
	var saved *session.SessionState
	d.pidMgr.WithSessionStateLock(func() {
		state, err := d.repo.Load(sessionID)
		if err != nil || state == nil {
			return
		}
		next := state.Refs.WithSource(source, refs)
		if maps.Equal(state.Refs, next) {
			return
		}
		if closeOld && d.costTracker != nil {
			if err := d.costTracker.FlushSnapshot(state); err != nil {
				d.log.LogError("cost-tracker", sessionID, err.Error())
			}
		}
		state.Refs = next
		if err := d.repo.Save(state); err != nil {
			d.log.LogError(logComponentSessionDetector, sessionID, "saving the session's labels: "+err.Error())
			return
		}
		saved = state
	})
	if saved != nil {
		d.broadcast(outbound.PushTypeUpdated, saved)
	}
}

// parentRefs are the labels a new subagent starts with. PaneLabelSweeper keeps
// them the same afterwards; a short one may end before its first sweep.
func (d *SessionDetector) parentRefs(parentID string) session.Refs {
	if parentID == "" {
		return nil
	}
	parent, err := d.repo.Load(parentID)
	if err != nil || parent == nil {
		return nil
	}
	return parent.Refs
}
