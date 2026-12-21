// Package probe implements `of probe` (#2226): it runs a new agent's CLI
// through a fixed script in an isolated HOME and records what each action
// wrote and which processes it ran, then smoke-tests the agent's driver
// primitives. Its report is what the create-agent skill reads instead of
// running the agent itself.
//
// The file watcher here is deliberately unprivileged. The root-only tracers
// (fs_usage, eslogger) refuse to run on the Factory host without root (the
// #2226 issue body records both refusals and `sudo -n true` asking for a
// password), so the watcher snapshots (path, size, mtime) under each watched
// root on a fixed interval and diffs consecutive snapshots. What that cannot
// see is listed in the report's blind spots.
package probe

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"time"
)

// Root is one directory tree the watcher snapshots.
type Root struct {
	// Name labels the root in the report: "home", "cwd" or "tmp".
	Name string
	Dir  string
}

type entryType uint8

const (
	typeFile entryType = iota
	typeDir
	typeSymlink
	typeOther
)

func (t entryType) String() string {
	switch t {
	case typeDir:
		return "dir"
	case typeSymlink:
		return "symlink"
	case typeOther:
		return "other"
	default:
		return "file"
	}
}

type entryKey struct{ root, path string }

type entry struct {
	typ   entryType
	size  int64
	mtime int64 // UnixNano
}

// snapshot is one poll: every entry under every root, and when the walk began
// and ended. A change first seen in snapshot k happened after snapshot k-1
// began and before snapshot k ended; those two instants bracket it.
type snapshot struct {
	entries    map[entryKey]entry
	unreadable []string
	start, end time.Time
}

// takeSnapshot walks every root. A root that cannot be read is an error: the
// probe would otherwise report "nothing written" for a tree it never saw. A
// path below a root that cannot be read is listed in unreadable and reported
// per action, never dropped. A path that vanishes between the directory read
// and its stat is simply absent — the next diff reports it as deleted, or
// never saw it.
func takeSnapshot(roots []Root) (snapshot, error) {
	s := snapshot{entries: map[entryKey]entry{}, start: time.Now()}
	for _, r := range roots {
		if err := walkRoot(r, &s); err != nil {
			return snapshot{}, err
		}
	}
	s.end = time.Now()
	return s, nil
}

func walkRoot(r Root, s *snapshot) error {
	return filepath.WalkDir(r.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == r.Dir {
				return fmt.Errorf("cannot read watched root %s (%s): %w", r.Name, r.Dir, err)
			}
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			s.unreadable = append(s.unreadable, r.Name+":"+relPath(r.Dir, path)+": "+err.Error())
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path == r.Dir {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				s.unreadable = append(s.unreadable, r.Name+":"+relPath(r.Dir, path)+": "+err.Error())
			}
			return nil
		}
		e := entry{typ: typeOther, size: info.Size(), mtime: info.ModTime().UnixNano()}
		switch {
		case info.Mode().IsRegular():
			e.typ = typeFile
		case info.IsDir():
			e.typ = typeDir
		case info.Mode()&fs.ModeSymlink != 0:
			e.typ = typeSymlink
		}
		s.entries[entryKey{r.Name, relPath(r.Dir, path)}] = e
		return nil
	})
}

func relPath(base, path string) string {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}

// Change kinds, as the report spells them.
const (
	KindCreated  = "created"
	KindModified = "modified"
	KindDeleted  = "deleted"
)

type change struct {
	key  entryKey
	kind string
	typ  entryType
	size int64
}

// diffSnapshots lists what changed from prev to cur: an entry only in cur was
// created, one only in prev was deleted, and a file, symlink or other entry
// whose size or mtime moved was modified. A directory's own mtime moves with
// every entry created or removed in it, so a directory is reported only when
// it appears or disappears — its contents carry the detail.
func diffSnapshots(prev, cur snapshot) []change {
	var out []change
	for k, e := range cur.entries {
		old, ok := prev.entries[k]
		switch {
		case !ok:
			out = append(out, change{key: k, kind: KindCreated, typ: e.typ, size: e.size})
		case e.typ != old.typ || (e.typ != typeDir && (e.size != old.size || e.mtime != old.mtime)):
			out = append(out, change{key: k, kind: KindModified, typ: e.typ, size: e.size})
		}
	}
	for k, e := range prev.entries {
		if _, ok := cur.entries[k]; !ok {
			out = append(out, change{key: k, kind: KindDeleted, typ: e.typ, size: e.size})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].key.root != out[j].key.root {
			return out[i].key.root < out[j].key.root
		}
		if out[i].key.path != out[j].key.path {
			return out[i].key.path < out[j].key.path
		}
		return out[i].kind < out[j].kind
	})
	return out
}

// Write is one path's change of one kind during one action. A path created and
// then appended to in the same action is two Writes: created once, modified
// Events times.
type Write struct {
	Root string `json:"root"`
	// Path is relative to its root: to the isolated HOME for root "home".
	Path string `json:"path"`
	Kind string `json:"kind"`
	Type string `json:"type"`
	// EarliestMS and LatencyMS bracket the first occurrence, in ms from the
	// action's start: the start of the last poll that did not see it, and the
	// end of the poll that did. EarliestMS can be negative for the first poll
	// of an action, when the write may have landed before the action began.
	EarliestMS int64 `json:"earliest_ms"`
	LatencyMS  int64 `json:"latency_ms"`
	// LastMS is when the poll that saw the last occurrence ended.
	LastMS int64 `json:"last_ms"`
	Events int   `json:"events"`
	Size   int64 `json:"size"`
}

// writeLog folds the changes of every poll in one action into Writes.
type writeLog struct {
	t0    time.Time
	index map[[3]string]int
	out   []Write
}

func newWriteLog(t0 time.Time) *writeLog {
	return &writeLog{t0: t0, index: map[[3]string]int{}}
}

func (w *writeLog) add(changes []change, prev, cur snapshot) {
	for _, c := range changes {
		k := [3]string{c.key.root, c.key.path, c.kind}
		if i, ok := w.index[k]; ok {
			w.out[i].Events++
			w.out[i].LastMS = ms(cur.end.Sub(w.t0))
			w.out[i].Size = c.size
			continue
		}
		w.index[k] = len(w.out)
		w.out = append(w.out, Write{
			Root: c.key.root, Path: c.key.path, Kind: c.kind, Type: c.typ.String(),
			EarliestMS: ms(prev.start.Sub(w.t0)), LatencyMS: ms(cur.end.Sub(w.t0)),
			LastMS: ms(cur.end.Sub(w.t0)), Events: 1, Size: c.size,
		})
	}
}

// writes is the action's writes, ordered by when each was seen; empty, not
// nil, when there were none, so probe.json says [] rather than null.
func (w *writeLog) writes() []Write {
	out := append([]Write{}, w.out...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].LatencyMS < out[j].LatencyMS })
	return out
}

func ms(d time.Duration) int64 { return d.Milliseconds() }
