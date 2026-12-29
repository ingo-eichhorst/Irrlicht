package services

import "irrlicht/core/domain/session"

const (
	// HistoryBucketCount is the number of buckets retained per granularity per
	// session. At 1s granularity this is 60 s; at 60s it is 1 h.
	HistoryBucketCount = 60

	// The priority ladder, low to high. A wire code IS its priority here, which
	// keeps encodePriorities free of a translation table.
	//
	// It does NOT follow that the ladder is self-consistent across the wire.
	// Neither client merges over raw codes: both decode to a state NAME and then
	// re-derive a priority from their own table (historyPriorityForState, in
	// SessionManager+History.swift and irrlicht.js). So this order is held by
	// three hand-written tables plus one assertion per platform, not by
	// construction — HistoryWireFormatTests' upgrade-merge tests and
	// irrlicht.history.test.js are where the agreement is actually checked.
	//
	// `error` sits on top (#1805): one error in a bucket paints the whole
	// bucket red. That matches the macOS sort order, where .error already ranks
	// first as "the only state that needs you now" (SessionState.swift).
	statePriorityReady   = 0
	statePriorityWorking = 1
	statePriorityWaiting = 2
	statePriorityError   = 3

	// bucketNoData is the IN-MEMORY sentinel for a bucket with no renderable
	// state — an unfilled slot, or a state this build cannot encode (see
	// statePriority). Deliberately negative rather than reusing wireCodeNoData:
	// a negative value loses every max-merge in upgrade(), so an unencodable
	// transition can never overwrite activity the bucket already observed.
	bucketNoData = -1
)

// wireCodeNoData encodes empty/unfilled buckets on the wire. Stored in-memory
// as int8(bucketNoData); it only surfaces when encoding for transport.
//
// 255, not 4, and the gap is the point (#1805). The old 2-bit format spent its
// last code (3) on no-data, which put "absent" INSIDE the ladder and is why
// bucketNoData had to exist as a separate negative sentinel — otherwise no-data
// outranked waiting and blanked it. Parking absent at the top of the byte
// leaves 4..254 free for a fifth state to extend the ladder in order, without
// that trap reappearing.
const wireCodeNoData uint8 = 255

// statePriority maps a lifecycle state onto the wire code the history bar
// transports. It returns int8 because a priority IS one — the ring stores int8,
// wireCode takes int8, and returning `int` only forced a narrowing conversion at
// every call site (each one a gosec G115 that had to be read and dismissed). Anything without a code becomes bucketNoData — a blank slot on
// both clients, never green (#1807).
//
// The encodable set is now exactly session.CanonicalStates(). #1805 widened the
// field from 2 bits to a whole byte, so `error` — canonical since #1798 —
// finally has a code of its own, and the interim behaviour #1807 documented
// (an errored bucket blanks, because every 2-bit code was spent) is over.
//
// It stays an explicit switch rather than a session.IsCanonicalState check, and
// the reason changed: it is no longer that `error` must be excluded, but that
// each state needs a DISTINCT ORDERED rung, and CanonicalStates() is a set, not
// a ladder. A canonical state added later still lands on bucketNoData until
// someone gives it a rung here — the safe direction: blank, not a wrong colour.
//
// The preserve-don't-downgrade machinery #1807 built around this function stays
// (see ringBuffer.unencodable). `error` no longer needs it, but a state written
// by a NEWER daemon and read back by this build still does, and that is what
// keeps a downgrade from destroying the user's history.
func statePriority(s string) int8 {
	switch s {
	case session.StateError:
		return statePriorityError
	case session.StateWaiting:
		return statePriorityWaiting
	case session.StateWorking:
		return statePriorityWorking
	case session.StateReady:
		return statePriorityReady
	default:
		return bucketNoData
	}
}

// wireCode maps an in-memory bucket priority onto the code clients decode, so
// nothing past the ring buffer ever sees the negative sentinel.
//
// The SIGNATURE is the invariant (#1805): a signed in-memory priority in, an
// UNSIGNED wire code out, so "no negative reaches the wire" is enforced by the
// compiler. Before this both sides were int8, and neither the hub nor
// json.Marshal would have objected to a -1 going out — only
// TestHistoryTracker_NoNegativePriorityReachesTheWire stood in the way. That
// test still runs, now as a check on the whole path rather than the sole guard.
//
// A sign test rather than `== bucketNoData` on purpose: the wire contract is
// "a ladder rung or wireCodeNoData, and nothing else", so any negative belongs
// on the no-data code, including one a later sentinel might add.
//
// Worth stating because it defeats the obvious mutation test: wireCodeNoData
// (255) is exactly uint8(int8(-1)), so DELETING this branch changes nothing for
// the only negative that exists today, and every suite stays green. The branch
// is real for any OTHER negative — uint8(-2) is 254, not 255 — which is what
// TestHistoryTracker_WireCodeMapsEveryNegativeToNoData exercises.
func wireCode(p int8) uint8 {
	if p < 0 {
		return wireCodeNoData
	}
	return uint8(p)
}

// priorityToState is snapshot()'s half of the pair: it names the state a
// bucket's wire code stands for, and is used only to build the []string that
// save() persists and Snapshot() returns — never to decode the wire, which the
// Swift and JS clients do themselves.
//
// Everything that is not one of the four encodable codes — an unfilled slot,
// or a bucket whose unencodable string has already been consumed by snapshot()
// — yields "" (no data). It must NOT fall back to session.StateReady: that is
// the mirror half of #1807's bug, where a blank bucket was persisted as `ready`
// and came back green on the next Load. "" is the same no-data spelling both
// client decoders already use.
func priorityToState(p int8) string {
	switch p {
	case statePriorityError:
		return session.StateError
	case statePriorityWaiting:
		return session.StateWaiting
	case statePriorityWorking:
		return session.StateWorking
	case statePriorityReady:
		return session.StateReady
	default:
		return ""
	}
}
