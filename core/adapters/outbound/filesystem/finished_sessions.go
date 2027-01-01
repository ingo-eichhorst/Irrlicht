package filesystem

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"irrlicht/core/domain/session"
)

// FinishedSessionsFileName is the store's file under the app-support dir (or
// under IRRLICHT_HOME, via the daemon's wiring).
const FinishedSessionsFileName = "finished-sessions.json"

const finishedSessionsFileVersion = 1

// finishedPaneRetention is how long a record whose usage has expired still
// names its pane, so an answer can say that a session ended there and when.
const finishedPaneRetention = 24 * time.Hour

// FinishedSessionStore persists session.FinishedSession records (#2374) in one
// file, so they survive a daemon restart. It implements
// outbound.FinishedSessionStore.
//
// A method that could not write the file returns the error. The daemon goes on
// with the records in memory, and the next call writes again.
type FinishedSessionStore struct {
	mu      sync.Mutex
	path    string
	records []session.FinishedSession
	unsaved bool // the last write failed, so the file may still hold more
	now     func() time.Time
}

type finishedSessionsFile struct {
	Version int                       `json:"version"`
	Records []session.FinishedSession `json:"records"`
}

// NewFinishedSessionStore returns the store under
// ~/Library/Application Support/Irrlicht.
func NewFinishedSessionStore() (*FinishedSessionStore, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return NewFinishedSessionStoreWithPath(filepath.Join(home, appSupportDir, FinishedSessionsFileName)), nil
}

// NewFinishedSessionStoreWithPath returns a store kept in the file at path,
// with the records a previous run left there. A file it cannot read, or one of
// another version, counts as empty and is replaced by the next write.
func NewFinishedSessionStoreWithPath(path string) *FinishedSessionStore {
	s := &FinishedSessionStore{path: path, now: time.Now}
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	var f finishedSessionsFile
	if json.Unmarshal(data, &f) == nil && f.Version == finishedSessionsFileVersion {
		s.records = f.Records
	}
	return s
}

// Retain records a session that just ended in a pane. Records of the same pane
// whose session had ended before this one was first seen are dropped: a usage
// answer names the last agent of a pane, not everyone who ran there. Two
// sessions that overlapped, as two roots of one process do, are both kept.
func (s *FinishedSessionStore) Retain(rec session.FinishedSession) error {
	if rec.SessionID == "" || rec.HerdrPaneID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pane := &session.Launcher{HerdrPaneID: rec.HerdrPaneID, HerdrSocketPath: rec.HerdrSocketPath}
	next := []session.FinishedSession{rec}
	for _, old := range s.records {
		if old.SessionID == rec.SessionID || old.InPane(pane) && old.FinishedAt <= rec.FirstSeen {
			continue
		}
		next = append(next, old)
	}
	return s.storeLocked(next)
}

// List returns the records to answer with beside live, the sessions of the same
// answer, most recently ended first.
//
// A record whose pane another live session runs in is dropped for good, not
// only left out. A reader that charges a run with what is new in a pane since
// the run began has then seen the live session alone; if the older record came
// back once that session is gone, its whole usage would look new (#2374).
//
// A session that is itself in live is being removed right now. That answer
// still shows it, whatever else live has in the pane, such as its subagents, so
// its record is kept.
func (s *FinishedSessionStore) List(live []*session.SessionState) ([]session.FinishedSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var next []session.FinishedSession
	for _, rec := range s.records {
		shown := slices.ContainsFunc(live, func(l *session.SessionState) bool {
			return l != nil && l.SessionID == rec.SessionID
		})
		hidden := slices.ContainsFunc(live, func(l *session.SessionState) bool {
			return l != nil && rec.InPane(l.Launcher)
		})
		if shown || !hidden {
			next = append(next, rec)
		}
	}
	err := s.storeLocked(next)
	return s.records, err // never written to again: storeLocked makes a new one
}

// Expire applies both retention times to what is held, and to the file.
func (s *FinishedSessionStore) Expire() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.storeLocked(s.records)
}

// storeLocked makes next, with both retention times applied, what the store
// holds, and writes the file when that is a change or the last write failed.
func (s *FinishedSessionStore) storeLocked(next []session.FinishedSession) error {
	now := s.now()
	held := make([]session.FinishedSession, 0, len(next))
	for _, rec := range next {
		age := now.Sub(time.Unix(rec.FinishedAt, 0))
		if age >= finishedPaneRetention {
			continue
		}
		if age >= session.FinishedSessionRetention {
			rec = rec.Expired()
		}
		held = append(held, rec)
	}
	unchanged := slices.Equal(held, s.records)
	s.records = held
	if unchanged && !s.unsaved {
		return nil
	}
	s.unsaved = true
	data, err := json.Marshal(finishedSessionsFile{Version: finishedSessionsFileVersion, Records: held})
	if err != nil {
		return fmt.Errorf("finished-session store: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("finished-session store: %w", err)
	}
	if err := writeFileAtomic(s.path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("finished-session store: %w", err)
	}
	s.unsaved = false
	return nil
}
