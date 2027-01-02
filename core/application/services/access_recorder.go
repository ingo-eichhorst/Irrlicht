package services

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"irrlicht/core/domain/access"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// AccessRetention is how long the record of a session is kept after the last
// access in it.
const AccessRetention = 30 * 24 * time.Hour

const (
	accessExpireInterval = time.Hour
	// accessCacheSize bounds the records held in memory; the files have them all.
	accessCacheSize = 64
	logAccess       = "access"
)

// AccessRecorder keeps what the tool calls of each session touched (#2375). It
// observes and blocks nothing. Without the user's permission it keeps nothing,
// and without the second one no name of a target. A nil recorder does nothing.
type AccessRecorder struct {
	store outbound.AccessStore
	// reads is the set of adapters whose parsers say what a call touches.
	reads map[string]bool
	log   outbound.Logger
	now   func() time.Time

	mu sync.Mutex
	// mayCount and mayName ask for the two permissions. They are asked with mu
	// held, and a revoke deletes with mu held after its answer is in, so nothing
	// that was seen before the revoke is written after it.
	mayCount, mayName func() bool
	records           map[string]*access.Record
	expiredAt         time.Time
}

// NewAccessRecorder returns a recorder that may do nothing until SetGrants.
func NewAccessRecorder(store outbound.AccessStore, reads map[string]bool, log outbound.Logger, now func() time.Time) *AccessRecorder {
	no := func() bool { return false }
	return &AccessRecorder{store: store, reads: reads, log: log, now: now, mayCount: no, mayName: no, records: map[string]*access.Record{}}
}

// SetGrants says where to ask whether the user allows the record, and names in it.
func (r *AccessRecorder) SetGrants(mayCount, mayName func() bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mayCount, r.mayName = mayCount, mayName
}

// Settle brings what is stored in line with the permissions and the list of
// numbers-only folders as they are at start, because both can have changed since
// a session ended. numbersOnly reports whether a session is covered by that list.
func (r *AccessRecorder) Settle(numbersOnly func(sessionID, folder string) bool) error {
	r.mu.Lock()
	counts, names := r.mayCount(), r.mayName()
	r.mu.Unlock()
	switch {
	case !counts:
		return r.DeleteAll()
	case !names:
		return r.DropNames()
	}
	r.Expire()
	return r.dropCoveredNames(numbersOnly)
}

func (r *AccessRecorder) dropCoveredNames(numbersOnly func(sessionID, folder string) bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	all, readErr := r.store.All()
	covered := withSubagents(all, func(rec *access.Record) bool { return numbersOnly(rec.SessionID, rec.Folder) })
	errs := []error{readErr}
	for _, rec := range all {
		if covered[rec.SessionID] && !rec.NumbersOnly {
			rec.NumbersOnly = true
			rec.DropNames()
			delete(r.records, rec.SessionID)
			errs = append(errs, r.store.Save(rec))
		}
	}
	return errors.Join(errs...)
}

// Records reports whether passes of this adapter's sessions are recorded now.
func (r *AccessRecorder) Records(adapter string) bool {
	if r == nil || !r.reads[adapter] {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mayCount()
}

// Observe takes the accesses of the pass that just ended out of state and adds
// them to the session's record. Call it once state says whether it is
// numbers-only: such a session's record has no names.
func (r *AccessRecorder) Observe(state *session.SessionState) {
	if state == nil || state.Metrics == nil {
		return
	}
	pass := state.Metrics.PassAccess
	state.Metrics.PassAccess = nil
	if pass != nil {
		pass.File = filepath.Base(state.TranscriptPath)
	}
	if r == nil || !r.reads[state.Adapter] || state.TranscriptPath == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.mayCount() {
		return
	}
	now := r.now()
	rec := r.record(state.SessionID)
	changed := rec == nil
	if rec == nil {
		rec = access.NewRecord(access.Session{ID: state.SessionID, ParentID: state.ParentSessionID, Adapter: state.Adapter, Folder: state.CWD}, now)
		r.cache(rec)
	}
	if rec.ParentID == "" && state.ParentSessionID != "" { // either can become known later
		rec.ParentID, changed = state.ParentSessionID, true
	}
	if rec.Folder == "" && state.CWD != "" {
		rec.Folder, changed = state.CWD, true
	}
	if numbersOnly := state.NumbersOnly != ""; rec.NumbersOnly != numbersOnly {
		rec.NumbersOnly, changed = numbersOnly, true
	}
	if rec.NumbersOnly || !r.mayName() {
		pass = pass.WithoutNames()
		changed = rec.DropNames() || changed
	}
	if changed = rec.Add(pass, now) || changed; changed {
		r.save(rec)
	}
}

// record returns the record of a session, or nil. The caller holds mu.
func (r *AccessRecorder) record(sessionID string) *access.Record {
	if rec := r.records[sessionID]; rec != nil {
		return rec
	}
	rec, err := r.store.Load(sessionID)
	if err != nil {
		r.log.LogError(logAccess, sessionID, fmt.Sprintf("the stored record cannot be read: %v", err))
	}
	if rec == nil {
		return nil
	}
	r.cache(rec)
	return rec
}

func (r *AccessRecorder) cache(rec *access.Record) {
	if len(r.records) >= accessCacheSize {
		clear(r.records)
	}
	r.records[rec.SessionID] = rec
}

func (r *AccessRecorder) save(rec *access.Record) {
	if err := r.store.Save(rec); err != nil {
		r.log.LogError(logAccess, rec.SessionID, fmt.Sprintf("the record was not saved: %v", err))
	}
}

// Expire deletes the records whose last access is longer ago than
// AccessRetention. It looks at most once an hour.
func (r *AccessRecorder) Expire() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expire(r.now())
}

func (r *AccessRecorder) expire(now time.Time) {
	if now.Sub(r.expiredAt) < accessExpireInterval {
		return
	}
	r.expiredAt = now
	clear(r.records)
	if err := r.store.Expire(now.Add(-AccessRetention)); err != nil {
		r.log.LogError(logAccess, "", fmt.Sprintf("old records were not all deleted: %v", err))
	}
}

// NamesNotAllowed is why an answer that was asked for names has none.
const NamesNotAllowed = `not allowed: grant "Keep the names of what agents accessed" in Irrlicht's permissions`

// Document answers for sessions, in their order. ok is false while the user does
// not allow the record. know looks up a session that has none, so that the
// answer can say why; it may return nil.
func (r *AccessRecorder) Document(sessionIDs []string, names bool, know func(id string) *session.SessionState) (doc access.Document, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.mayCount() {
		return doc, false
	}
	now := r.now()
	r.expire(now)
	doc = access.Document{Schema: access.DocumentSchema, SampledAt: now.UTC().Format(time.RFC3339), Sessions: []access.SessionDocument{}}
	for _, id := range sessionIDs {
		rec := r.record(id)
		if rec == nil {
			doc.Sessions = append(doc.Sessions, r.notWatched(id, know(id)))
			continue
		}
		withheld := ""
		if !r.mayName() {
			withheld = NamesNotAllowed
		} else if s := know(id); rec.NumbersOnly || s != nil && s.NumbersOnly != "" {
			withheld = "Irrlicht keeps numbers only for the session's folder"
		}
		doc.Sessions = append(doc.Sessions, rec.Document(access.Names{Asked: names, Withheld: withheld}))
	}
	return doc, true
}

func (r *AccessRecorder) notWatched(id string, s *session.SessionState) access.SessionDocument {
	if s == nil {
		return access.NotWatched(access.Session{ID: id}, "Irrlicht has no record of accesses for this session")
	}
	reason := "Irrlicht has not read a tool call of this session since the user allowed the record"
	if !r.reads[s.Adapter] {
		reason = "Irrlicht does not read what the tool calls of this agent touch"
	}
	return access.NotWatched(access.Session{ID: id, ParentID: s.ParentSessionID, Adapter: s.Adapter}, reason)
}

// Delete forgets what was recorded for a session and its subagents, or, with a
// folder, for every session that ran in it or below it. It returns how many
// records that were. Only the session's id, its folder and the time stay, so that
// the same calls are not taken from the transcript again.
func (r *AccessRecorder) Delete(sessionID, folder string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	all, readErr := r.store.All()
	wanted := withSubagents(all, func(rec *access.Record) bool {
		return sessionID != "" && rec.SessionID == sessionID || folder != "" && within(rec.Folder, folder)
	})
	for _, rec := range all {
		if !wanted[rec.SessionID] {
			continue
		}
		delete(r.records, rec.SessionID)
		rec.Clear(r.now())
		if err := r.store.Save(rec); err != nil {
			return 0, err
		}
	}
	return len(wanted), readErr
}

// withSubagents returns the ids of the records pick chooses and of every subagent
// below them.
func withSubagents(all []*access.Record, pick func(*access.Record) bool) map[string]bool {
	ids := map[string]bool{}
	for range all { // each round finds the subagents of those found before
		found := len(ids)
		for _, rec := range all {
			if rec.ParentID != "" && ids[rec.ParentID] || pick(rec) {
				ids[rec.SessionID] = true
			}
		}
		if len(ids) == found {
			break
		}
	}
	return ids
}

func within(dir, folder string) bool {
	rel, err := filepath.Rel(folder, dir)
	return err == nil && dir != "" && rel != ".." && !strings.HasPrefix(rel, "../")
}

// DeleteAll removes every record. It is what taking the permission back does.
func (r *AccessRecorder) DeleteAll() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.records)
	return r.store.DeleteAll()
}

// DropNames removes every stored name and keeps the counts. A record that cannot
// be read is removed, because it may hold some.
func (r *AccessRecorder) DropNames() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.records)
	all, err := r.store.All()
	if err != nil {
		if err := r.store.DeleteAll(); err != nil {
			return err
		}
	}
	for _, rec := range all {
		if rec.DropNames() || err != nil {
			if err := r.store.Save(rec); err != nil {
				return err
			}
		}
	}
	return nil
}
