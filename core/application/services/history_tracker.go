package services

import (
	"context"
	"encoding/base64"
	"strconv"
	"sync"
	"time"
)

// HistoryEventKind identifies the wire-message type a HistoryEvent maps to.
type HistoryEventKind int

const (
	// HistoryEventSnapshot carries the encoded history for one session.
	// Emitted on demand when a session is created or a client connects.
	HistoryEventSnapshot HistoryEventKind = iota
	// HistoryEventTick is a bulk per-granularity message: one map entry per
	// session with the priority of the bucket that just rolled. Emitted
	// once per granularity-second by the internal ticker.
	HistoryEventTick
	// HistoryEventUpgrade is a single-session transition that mutates the
	// current bucket of all three rings (the client merges with `max`).
	HistoryEventUpgrade
)

// HistoryEvent is the tagged event delivered to a HistoryTracker.EmitFunc.
// Only the fields matching Kind are populated.
type HistoryEvent struct {
	Kind HistoryEventKind
	// Snapshot
	SessionID   string
	History     map[string]string // granularity → base64
	Generations map[string]uint64 // granularity → tick generation that produced History
	// Tick
	GranularitySec    int
	Buckets           map[string]uint8  // sessionID → wire code of the bucket that just rolled
	BucketGenerations map[string]uint64 // sessionID → tick generation after this roll
	// Upgrade
	Priority uint8
}

// HistoryTracker maintains per-session rolling state buffers in memory.
// Three granularities (1 s / 10 s / 60 s) are kept in parallel; within each
// bucket priority aggregation (waiting > working > ready) determines the state.
// When saveDir is non-empty the tracker persists state to history.json in that
// directory so history survives daemon restarts.
type HistoryTracker struct {
	mu       sync.Mutex
	sessions map[string]*sessionBuffers
	saveDir  string
	emit     func(HistoryEvent)
}

// NewHistoryTracker creates a HistoryTracker without persistence.
func NewHistoryTracker() *HistoryTracker {
	return &HistoryTracker{sessions: make(map[string]*sessionBuffers)}
}

// NewHistoryTrackerWithDir creates a HistoryTracker that persists state to
// saveDir/history.json. Call Load() to restore a previous run's state.
func NewHistoryTrackerWithDir(saveDir string) *HistoryTracker {
	return &HistoryTracker{
		sessions: make(map[string]*sessionBuffers),
		saveDir:  saveDir,
	}
}

// SetEmitFunc installs a callback that receives history events (snapshots,
// ticks, upgrades) for fan-out over the WebSocket hub. Set to nil to disable
// emission. Must be called before Run() or any OnTransition() to avoid
// missing the early events of a session.
func (h *HistoryTracker) SetEmitFunc(fn func(HistoryEvent)) {
	h.mu.Lock()
	h.emit = fn
	h.mu.Unlock()
}

// EmitSnapshot ships the current encoded history for one session through
// the emit callback. Lazy-creates an empty session entry on first call so a
// brand-new session yields an all-no-data snapshot instead of being silently
// skipped — call alongside session_created broadcasts so newly-attached
// clients see a placeholder history bar before the first tick.
func (h *HistoryTracker) EmitSnapshot(sessionID string) {
	h.mu.Lock()
	if _, ok := h.sessions[sessionID]; !ok {
		h.sessions[sessionID] = newSessionBuffers()
	}
	emit := h.emit
	h.mu.Unlock()
	if emit == nil {
		return
	}
	enc, ok := h.Encode(sessionID)
	if !ok {
		return
	}
	emit(HistoryEvent{
		Kind:        HistoryEventSnapshot,
		SessionID:   sessionID,
		History:     enc.History,
		Generations: enc.Generations,
	})
}

func (h *HistoryTracker) OnTransition(sessionID, newState string, _ time.Time) {
	h.mu.Lock()
	sb, ok := h.sessions[sessionID]
	if !ok {
		sb = newSessionBuffers()
		h.sessions[sessionID] = sb
	}
	emit := h.emit
	h.mu.Unlock()

	sb.mu.Lock()
	for _, rb := range sb.bufs {
		rb.upgrade(newState)
	}
	sb.mu.Unlock()

	// An unencodable state produces no upgrade message. Both clients merge an
	// upgrade by priority and no-data is their lowest, so such a message could
	// only ever be discarded — and the ring above kept whatever it held, for
	// the same reason (see upgrade()). Sending nothing keeps client and server
	// in step without putting a value on the wire that means "downgrade this
	// bucket", which the wire contract has no way to say (#1807).
	//
	// The guard is a SIGN test and the conversion goes through wireCode, so this
	// site obeys the same contract as tick(). It previously compared against
	// bucketNoData by equality and converted with a bare uint8(), which made it
	// the one emit path wireCode's "no negative reaches the wire" promise did not
	// actually cover: a SECOND negative sentinel — the case wireCode's own
	// comment anticipates — would have wrapped to 254 and shipped as a code that
	// is neither a ladder rung nor no-data. Unreachable today; free to close.
	p := statePriority(newState)
	if emit != nil && p >= 0 {
		emit(HistoryEvent{
			Kind:      HistoryEventUpgrade,
			SessionID: sessionID,
			Priority:  wireCode(p),
		})
	}
}

// EncodedHistory is one session's encoded history together with the
// per-granularity tick generations that produced it. Both are read under the
// session's lock so a client receiving a snapshot+tick pair can dedupe by
// generation: see SessionManager.swift / index.html for the apply-or-skip
// logic.
type EncodedHistory struct {
	History     map[string]string // granularity ("1"/"10"/"60") → 80-char base64
	Generations map[string]uint64 // same keys as History
}

// Encode encodes the session's three rolling buffers and captures the
// matching tick generations atomically under the session lock. Returns false
// if the session is unknown.
func (h *HistoryTracker) Encode(sessionID string) (EncodedHistory, bool) {
	h.mu.Lock()
	sb, ok := h.sessions[sessionID]
	h.mu.Unlock()
	if !ok {
		return EncodedHistory{}, false
	}
	sb.mu.Lock()
	defer sb.mu.Unlock()
	out := EncodedHistory{
		History:     make(map[string]string, 3),
		Generations: make(map[string]uint64, 3),
	}
	for _, g := range validGranularities {
		gi := granularityIndex(g)
		codes := sb.bufs[gi].encodePriorities()
		key := strconv.Itoa(g)
		out.History[key] = base64.StdEncoding.EncodeToString(codes[:])
		out.Generations[key] = sb.tickGen[gi]
	}
	return out, true
}

// EncodeAll returns the encoded history for every known session.
func (h *HistoryTracker) EncodeAll() map[string]EncodedHistory {
	h.mu.Lock()
	sids := make([]string, 0, len(h.sessions))
	for sid := range h.sessions {
		sids = append(sids, sid)
	}
	h.mu.Unlock()
	out := make(map[string]EncodedHistory, len(sids))
	for _, sid := range sids {
		if enc, ok := h.Encode(sid); ok {
			out[sid] = enc
		}
	}
	return out
}

func (h *HistoryTracker) Snapshot(sessionID string, granularitySec int) ([]string, bool) {
	h.mu.Lock()
	sb, ok := h.sessions[sessionID]
	h.mu.Unlock()
	if !ok {
		return nil, false
	}

	sb.mu.Lock()
	defer sb.mu.Unlock()
	idx := granularityIndex(granularitySec)
	return sb.bufs[idx].snapshot(), true
}

func (h *HistoryTracker) Remove(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions, sessionID)
}

// Run starts the internal 1-second ticker. Saves state every 60 ticks and on
// shutdown. Blocks until ctx is cancelled.
func (h *HistoryTracker) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	tickCount := 0
	for {
		select {
		case <-ctx.Done():
			h.save()
			return
		case <-ticker.C:
			h.tick()
			tickCount++
			if tickCount%60 == 0 {
				h.save()
			}
		}
	}
}

func (h *HistoryTracker) tick() {
	h.mu.Lock()
	type entry struct {
		sid string
		sb  *sessionBuffers
	}
	entries := make([]entry, 0, len(h.sessions))
	for sid, sb := range h.sessions {
		entries = append(entries, entry{sid, sb})
	}
	emit := h.emit
	h.mu.Unlock()

	// Per-granularity buckets that rolled this tick (and the tick generation
	// at which each session's bucket rolled). Index matches granularityIndex
	// (0=1s, 1=10s, 2=60s). The generation is captured under sb.mu in the
	// same critical section that mutates the ring, so a concurrent Encode
	// either observes pre-tick (gen=N-1, pre-mutated buckets) or post-tick
	// (gen=N, post-mutated buckets) — never a mismatched pair.
	var rolled [3]map[string]uint8
	var rolledGens [3]map[string]uint64
	for _, e := range entries {
		e.sb.mu.Lock()
		for gi, rb := range e.sb.bufs {
			ok, p := rb.tick()
			if !ok {
				continue
			}
			e.sb.tickGen[gi]++
			if rolled[gi] == nil {
				rolled[gi] = make(map[string]uint8)
				rolledGens[gi] = make(map[string]uint64)
			}
			rolled[gi][e.sid] = p
			rolledGens[gi][e.sid] = e.sb.tickGen[gi]
		}
		e.sb.mu.Unlock()
	}

	if emit == nil {
		return
	}
	for gi, m := range rolled {
		if len(m) == 0 {
			continue
		}
		emit(HistoryEvent{
			Kind:              HistoryEventTick,
			GranularitySec:    validGranularities[gi],
			Buckets:           m,
			BucketGenerations: rolledGens[gi],
		})
	}
}
