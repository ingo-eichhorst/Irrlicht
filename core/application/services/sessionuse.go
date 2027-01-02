package services

import (
	"time"

	"irrlicht/core/domain/session"
)

// useWindow is how long after its last growth a session counts as in use. It is
// longer than pollFreshWindow, so that agy runs at least once more after the last
// turn.
const useWindow = 10 * time.Minute

// useLog knows which sessions were in use lately, for a sweep that runs a program of
// the user and must not do that for a session nobody uses (issues #2366 and #2380).
// It is touched only from the sweep's goroutine.
type useLog struct {
	// seen is every session of the last tick, nil before the first.
	seen map[string]sessionUse
}

// sessionUse is when a sweep saw a session's transcript grow. events is the
// session's EventCount then, which rises with each pass that found the transcript
// grown and with nothing else (finalizeActivityPass). UpdatedAt would not do: a
// start of the daemon renews it on an idle session (PIDManager.backfillRoute, while
// the endpoint permission is not granted).
type sessionUse struct {
	events int
	at     time.Time
}

// note compares each session's EventCount with the last tick's. A session that was
// not there then was just opened or begun, which is use. On the first tick nothing is:
// the daemon may have started long after the last turn.
func (u *useLog) note(sessions []*session.SessionState, now time.Time) {
	seen := make(map[string]sessionUse, len(sessions))
	for _, st := range sessions {
		use, known := u.seen[st.SessionID]
		if u.seen != nil && (!known || use.events != st.EventCount) {
			use.at = now
		}
		use.events = st.EventCount
		seen[st.SessionID] = use
	}
	u.seen = seen
}

// inUse reports whether st was in use within useWindow before now.
func (u *useLog) inUse(st *session.SessionState, now time.Time) bool {
	return now.Sub(u.seen[st.SessionID].at) < useWindow
}
