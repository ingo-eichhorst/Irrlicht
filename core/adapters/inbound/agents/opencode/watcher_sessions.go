package opencode

import (
	"database/sql"
	"log"
	"path/filepath"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/pkg/sqlitero"
)

// sessionRow is a single row read from the `session` table by querySessions.
type sessionRow struct {
	id          string
	directory   string
	timeUpdated int64
	parentID    string // empty string if NULL
}

// scanSessions queries the DB for session and part updates, emitting events
// to all subscribers. Debounced: calls closer together than minScanGap are
// dropped to prevent a feedback loop where our own read-only DB open triggers
// fsnotify Write events on the shared-memory file (.db-shm).
func (w *Watcher) scanSessions() {
	if !w.shouldScan() {
		return
	}
	w.scanMu.Lock()
	w.lastScan = time.Now()
	w.scanMu.Unlock()

	db, err := sqlitero.Open(w.dbPath)
	if err != nil {
		log.Printf("opencode: open store read-only: %v", err)
		return
	}
	defer db.Close()

	isV2, ok := w.storeSchema(db)
	if !ok {
		return
	}
	if isV2 {
		w.scanV2(db)
		return
	}

	sessions, err := w.querySessions(db, v1SessionsQuery)
	if err != nil {
		log.Printf("opencode: db.Query(session): %v", err)
		return
	}

	// Gate EventNewSession on a live opencode process owning the session's
	// CWD — otherwise every non-archived row in the DB would be re-emitted
	// as live on each daemon start.
	live := w.liveCWDs()

	w.mu.Lock()
	defer w.mu.Unlock()

	scanWallClock := time.Now()
	for _, s := range sessions {
		cur := w.sessionCursorFor(s, scanWallClock)
		w.maybeEmitNewSession(s, cur, live)
		w.scanParts(db, s.id, s.directory, cur)
	}

	w.emitRemovedForArchivedSessions(db)
	w.gcExpiredCursors()
}

// storeSchema reports which reader this scan runs — the 2.x reader when the
// store carries `session_v2`, the 1.x reader otherwise — logging only when
// that answer changes. ok is false when the schema could not be read.
//
// The 1.x reader never runs against a 2.x store (#2105): a FRESH 2.x store has
// no `session`, `message` or `part` table, and a MIGRATED one keeps them
// frozen, so 1.x queries there either fail on every scan or admit 1.x rows as
// live whenever an `opencode` process sits in their directory. The schema is
// read on every scan because a running daemon sees a 1.x store become a 2.x
// one when opencode 2.x first opens it.
//
// A schema lookup that fails skips this scan rather than guessing: a store the
// watcher cannot classify is the last one to run either reader against. The
// next WAL write scans again.
func (w *Watcher) storeSchema(db *sql.DB) (isV2, ok bool) {
	isV2, err := storeIsV2(db)
	if err != nil {
		log.Printf("opencode: read store schema: %v — skipping this scan", err)
		return false, false
	}
	if isV2 != w.sawV2Store {
		w.sawV2Store = isV2
		if isV2 {
			log.Printf("opencode: %s has session_v2 (an opencode 2.x store) — reading it with the 2.x reader", w.dbPath)
		} else {
			log.Printf("opencode: %s no longer has session_v2 — the 1.x reader resumes", w.dbPath)
		}
		// A cursor is a position in one reader's tables; carried across a
		// switch it would read the other reader's rows against it.
		w.mu.Lock()
		w.cursors = make(map[string]*sessionCursor)
		w.mu.Unlock()
	}
	return isV2, true
}

// storeIsV2 reports whether the opencode store behind db was written by
// opencode 2.x, which is the one fact the 1.x reader needs: whether its tables
// still mean what it thinks. `session_v2` is the table 2.x introduced; it is
// present in a fresh 2.x store and in a 1.x store 2.x migrated in place, and
// absent from every 1.x store.
func storeIsV2(db *sql.DB) (bool, error) {
	var n int
	err := db.QueryRow(
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'session_v2'`,
	).Scan(&n)
	return n > 0, err
}

// shouldScan reports whether enough time has passed since the last scan to
// run another one, debouncing the fsnotify feedback loop described in
// scanSessions' doc comment.
func (w *Watcher) shouldScan() bool {
	w.scanMu.Lock()
	defer w.scanMu.Unlock()
	return time.Since(w.lastScan) >= w.minScanGap
}

// v1SessionsQuery lists the 1.x sessions updated at or after its one
// argument, a cutoff in epoch ms (0 for no limit).
const v1SessionsQuery = `
	SELECT id, directory, time_updated, parent_id
	FROM session
	WHERE time_archived IS NULL
	  AND time_updated >= ?
	ORDER BY time_updated DESC
	LIMIT 200
`

// querySessions runs a sessions query — v1SessionsQuery or v2SessionsQuery —
// with the maxAge cutoff (none when maxAge is 0) and scans the matching rows.
// time_updated finds both new sessions and recently active ones.
func (w *Watcher) querySessions(db *sql.DB, query string) ([]sessionRow, error) {
	cutoff := int64(0)
	if w.maxAge > 0 {
		cutoff = time.Now().Add(-w.maxAge).UnixMilli()
	}
	rows, err := db.Query(query, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []sessionRow
	for rows.Next() {
		if s, ok := w.scanSessionRow(rows); ok {
			sessions = append(sessions, s)
		}
	}
	return sessions, rows.Err()
}

// scanSessionRow reads one session row. Applies the maxAge cutoff a second
// time per-row (time_updated can have advanced since the query ran, and a
// zero maxAge means "no limit" so the query itself has no cutoff to apply).
// Returns ok=false on a scan error or a row that has aged out.
func (w *Watcher) scanSessionRow(rows *sql.Rows) (sessionRow, bool) {
	var s sessionRow
	var parentID sql.NullString
	if err := rows.Scan(&s.id, &s.directory, &s.timeUpdated, &parentID); err != nil {
		log.Printf("opencode: rows.Scan(session): %v", err)
		return sessionRow{}, false
	}
	if parentID.Valid {
		s.parentID = parentID.String
	}
	if w.maxAge > 0 && time.Since(time.UnixMilli(s.timeUpdated)) > w.maxAge {
		return sessionRow{}, false
	}
	return s, true
}

// sessionCursorFor returns the cursor tracking session s, creating and
// seeding one on first sight so a later live-transition's scanParts doesn't
// back-fill historical parts as fresh activity.
func (w *Watcher) sessionCursorFor(s sessionRow, observedAt time.Time) *sessionCursor {
	cur, known := w.cursors[s.id]
	if !known {
		cur = &sessionCursor{
			lastTS:  s.timeUpdated,
			seenIDs: make(map[string]struct{}),
		}
		w.cursors[s.id] = cur
	}
	cur.lastObserved = observedAt
	return cur
}

// maybeEmitNewSession broadcasts EventNewSession the first time session s is
// seen owned by a live opencode process.
func (w *Watcher) maybeEmitNewSession(s sessionRow, cur *sessionCursor, live map[string]struct{}) {
	if cur.emitted {
		return
	}
	if _, alive := live[s.directory]; !alive {
		cur.lastTS = s.timeUpdated
		return
	}
	w.emitNewSession(s)
	cur.emitted = true
}

// emitNewSession, emitActivity and emitRemoved build the three events both
// readers emit, so the payload has one spelling. TranscriptPath encodes the
// session ID so MetricsProvider (opencode/metrics.go ComputeMetrics) can
// extract it via parseTranscriptPath; its WAL suffix routes
// isStaleTranscript() at the WAL (updated on every write), not the
// checkpoint-only main DB.
func (w *Watcher) emitNewSession(s sessionRow) {
	w.broadcast(agent.Event{
		Type:            agent.EventNewSession,
		SessionID:       s.id,
		ProjectDir:      filepath.Base(s.directory),
		TranscriptPath:  w.transcriptPathFor(s.id),
		CWD:             s.directory,
		ParentSessionID: s.parentID,
	})
}

func (w *Watcher) emitActivity(sessionID, directory string, terminal bool) {
	w.broadcast(agent.Event{
		Type:           agent.EventActivity,
		SessionID:      sessionID,
		ProjectDir:     filepath.Base(directory),
		TranscriptPath: w.transcriptPathFor(sessionID),
		CWD:            directory,
		Terminal:       terminal,
	})
}

func (w *Watcher) emitRemoved(sessionID string) {
	w.broadcast(agent.Event{
		Type:           agent.EventRemoved,
		SessionID:      sessionID,
		TranscriptPath: w.transcriptPathFor(sessionID),
	})
}

// gcExpiredCursors drops cursor entries whose most recent observation
// predates the maxAge window — those sessions cannot reappear in the
// SQL query, so retaining the cursor is pure waste. Bounds map growth
// for users who accumulate many OpenCode sessions over time.
func (w *Watcher) gcExpiredCursors() {
	if w.maxAge <= 0 {
		return
	}
	cutoff := time.Now().Add(-w.maxAge)
	for id, cur := range w.cursors {
		if !cur.lastObserved.IsZero() && cur.lastObserved.Before(cutoff) {
			delete(w.cursors, id)
		}
	}
}

// emitRemovedForArchivedSessions queries for sessions whose time_archived
// column was set since the last check and emits EventRemoved for those
// that are tracked in our cursors map.
//
// On the first call after daemon start, the cutoff is seeded to "now" and we
// return early — pre-startup archives are intentionally ignored here because
// the cursors map is empty at that point (every emit gates on `if !known`).
// Carryover archives from a previous daemon run are handled separately by
// the DB-backed-orphan branch in PIDManager.CleanupZombies, which operates
// on persisted state files rather than this in-memory cursor set.
func (w *Watcher) emitRemovedForArchivedSessions(db *sql.DB) {
	if w.lastArchivedCheck.IsZero() {
		w.lastArchivedCheck = time.Now()
		return
	}
	cutoff := w.lastArchivedCheck.UnixMilli()
	w.lastArchivedCheck = time.Now()

	rows, err := db.Query(`
		SELECT id FROM session
		WHERE time_archived IS NOT NULL
		  AND time_archived > ?
		ORDER BY time_archived DESC
		LIMIT 200
	`, cutoff)
	if err != nil {
		return
	}
	defer rows.Close()

	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			continue
		}
		_, known := w.cursors[id]
		if !known {
			continue
		}
		w.emitRemoved(id)
		delete(w.cursors, id)
	}
}
