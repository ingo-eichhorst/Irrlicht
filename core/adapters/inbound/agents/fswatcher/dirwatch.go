package fswatcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/fsnotify/fsnotify"
)

// waitForRoot polls until the root directory exists or ctx is cancelled.
// If root already exists, returns immediately.
func (w *Watcher) waitForRoot(ctx context.Context) error {
	if _, err := os.Stat(w.root); err == nil {
		return nil
	}

	// Watch the parent directory for the root dir to be created.
	parent := filepath.Dir(w.root)
	if _, err := os.Stat(parent); err != nil {
		// Even the parent doesn't exist — wait for it by polling
		// the grandparent. Agent CLIs create these on first use.
		grandparent := filepath.Dir(parent)
		return w.waitForDir(ctx, grandparent, w.root)
	}

	return w.waitForDir(ctx, parent, w.root)
}

// waitForDir watches parentDir with fsnotify and returns when targetDir exists.
func (w *Watcher) waitForDir(ctx context.Context, watchDir, targetDir string) error {
	// Ensure the watch directory exists.
	if _, err := os.Stat(watchDir); err != nil {
		// Fall back to blocking — the dir structure doesn't exist at all.
		<-ctx.Done()
		return ctx.Err()
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()

	if err := watcher.Add(watchDir); err != nil {
		return err
	}

	// Double-check after adding watch (race window).
	if _, err := os.Stat(targetDir); err == nil {
		return nil
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if ev.Op&fsnotify.Create != 0 {
				if _, err := os.Stat(targetDir); err == nil {
					return nil
				}
			}
		case _, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
		}
	}
}

// addExistingDirs adds fsnotify watches for all subdirectories under root and
// emits EventNewSession for any transcript files that already exist. Without
// the emit step, transcript files that were written before the daemon
// started and receive no further writes would stay invisible until the next
// write event — e.g. an idle Codex session that the user hasn't typed into
// since before a daemon restart.
//
// Root's direct children are visited newest-mtime-first rather than in
// filepath.WalkDir's lexical order: several adapters (e.g. mistral-vibe) name
// session directories with a sortable timestamp prefix, so a brand-new
// directory always sorts last lexically — on a machine with a large backlog
// of old sessions that pushed discovery of a directory that already existed
// when this scan began out by however long the rest of the backlog took to
// scan (issue #998). Newest-first bounds that cost independent of backlog
// size.
//
// Between each directory, drainPendingEvents processes any fsnotify events
// already queued for the live root watch Watch armed before calling this
// method. kqueue's Events channel is unbuffered (fsnotify's default buffer
// size on this platform is 0), so without this step a directory created
// elsewhere while this scan is still running would simply block undelivered
// until the scan's for-loop below finishes and Watch's own select loop
// regains control — i.e. still bounded by total backlog size, the exact
// defect this method exists to fix. Draining between directories instead
// bounds that wait to roughly one directory's worth of scan work.
//
// ctx is checked between directories (not mid-directory) so a cancelled
// Watch exits promptly without waiting out a large remaining backlog, while
// keeping the loop body simple.
func (w *Watcher) addExistingDirs(ctx context.Context, watcher *fsnotify.Watcher) error {
	entries, err := os.ReadDir(w.root)
	if err != nil {
		return nil // root existence already confirmed by waitForRoot; treat as empty
	}
	// Root's own transcript files, before descending. The root is watched but
	// is never itself a WalkDir start point below, so without this a flat
	// layout — kiro-cli keeps <uuid>.jsonl directly under sessions/cli with no
	// project directory — has its entire pre-existing backlog skipped, and
	// Ready()'s "every pre-existing transcript file has already been emitted"
	// is false for that adapter. The reconcile sweep applies the same rule on
	// a timer; this is what makes that a schedule rather than a special case.
	w.emitExistingFiles(w.root)
	for _, dir := range newestFirst(w.root, entries) {
		if ctx.Err() != nil {
			return nil // Watch's own select loop will observe ctx.Done() and return
		}
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil // skip unreadable dirs
			}
			if d.IsDir() {
				w.addWatch(watcher, path)
				w.emitExistingFiles(path)
			}
			return nil
		})
		w.drainPendingEvents(watcher)
	}
	w.reportWatchFailureTotal()
	return nil
}

// addWatch registers dir with the fsnotify watcher. The single place either
// tree scan (addExistingDirs at startup, addSubtree at runtime) arms a
// directory, so the two can't drift apart in how they treat a rejected
// registration.
//
// A failure — FD exhaustion (EMFILE), a permissions change, Linux's inotify
// watch limit — leaves that directory unwatched while the rest of the tree
// carries on, and every transcript written under it is then simply never
// observed. It deliberately does not abort the scan (one unreadable
// directory must not strand the whole watcher, which is why the error was
// originally discarded), but it is reported through the Logger per Key
// Conventions' logged-not-propagated rule, so the blind spot leaves a trace
// instead of none at all (#1255).
// A rejected directory is retried by the next reconcile sweep, because only a
// successful registration is recorded in watched — so a watch lost to a
// transient condition recovers on its own instead of staying blind for the
// daemon's lifetime. The rejection is reported once per directory rather than
// once per retry (watchFailed), so a genuinely unreadable directory leaves a
// trace without repeating it every sweep; clearing the entry on success means
// a later failure is reported again.
func (w *Watcher) addWatch(watcher *fsnotify.Watcher, dir string) {
	if _, ok := w.watched[dir]; ok {
		return // already armed — re-registering every sweep would be churn
	}
	err := watcher.Add(dir)
	if err == nil {
		if w.watched == nil {
			w.watched = make(map[string]struct{})
		}
		w.watched[dir] = struct{}{}
		delete(w.watchFailed, dir)
		return
	}
	// A directory that vanished between being enumerated and being armed is
	// not a blind spot — there is nothing left under it to observe — so it
	// is neither counted nor reported, and it is deliberately not recorded in
	// watchFailed either: should the path come back, the next sweep treats it
	// as new rather than as an already-reported failure. Both backends surface
	// the bare errno here (inotify_add_watch's, and kqueue's from os.Open), so
	// this matches on either platform. The window is real on both scan paths:
	// the startup walk and handleDirCreate's Stat each precede this call.
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	// Counting and logging are both gated on watchFailed, so a directory that
	// keeps failing contributes one failure and at most one line for the
	// daemon's lifetime rather than one per reconcile sweep.
	if _, reported := w.watchFailed[dir]; reported {
		return
	}
	if w.watchFailed == nil {
		w.watchFailed = make(map[string]struct{})
	}
	w.watchFailed[dir] = struct{}{}
	w.watchFailures++
	if w.logger == nil || w.loggedWatchFailures >= maxLoggedWatchFailures {
		return
	}
	w.loggedWatchFailures++
	w.logger.LogError("fswatcher", "", fmt.Sprintf(
		"%s: failed to watch %s — transcript changes under it will not be observed: %v",
		w.adapter, dir, err))
}

// reportWatchFailureTotal emits one summary line when the tree scan hit more
// rejections than addWatch reported individually, so the true size of the
// blind spot stays visible even though the per-directory lines were capped.
// Silent when nothing was capped — the individual lines already say it all.
func (w *Watcher) reportWatchFailureTotal() {
	if w.logger == nil || w.watchFailures <= w.loggedWatchFailures {
		return
	}
	w.logger.LogError("fswatcher", "", fmt.Sprintf(
		"%s: %d directories under %s could not be watched (%d reported individually above) — transcript changes under them will not be observed",
		w.adapter, w.watchFailures, w.root, w.loggedWatchFailures))
}

// newestFirst returns the absolute paths of root's directory entries, sorted
// by modification time descending (newest first). Non-directory entries are
// skipped — a flat layout's transcripts (kiro-cli) are handled by the caller
// before it descends, not here; an entry whose mtime can't be read sorts as if
// it were the oldest rather than aborting the scan.
//
// Only the startup scan uses this. The ordering exists to bound *first*
// discovery latency over a one-shot backlog (#998); the reconcile sweep visits
// every directory unconditionally and repeats, so ordering changes nothing
// observable there and it walks entries directly instead.
func newestFirst(root string, entries []os.DirEntry) []string {
	type dirMtime struct {
		path  string
		mtime time.Time
	}
	dirs := make([]dirMtime, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		var mtime time.Time
		if info, err := e.Info(); err == nil {
			mtime = info.ModTime()
		}
		dirs = append(dirs, dirMtime{path: filepath.Join(root, e.Name()), mtime: mtime})
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].mtime.After(dirs[j].mtime) })
	paths := make([]string, len(dirs))
	for i, d := range dirs {
		paths[i] = d.path
	}
	return paths
}

// addSubtree recursively adds fsnotify watches for dir and every
// subdirectory already beneath it, and emits EventNewSession for every
// existing transcript file it finds. Used from handleEvent when a new
// directory appears at runtime; covers the case where the new dir was
// created together with nested subdirs and files that already exist by
// the time our handler processes the fsnotify Create event.
func (w *Watcher) addSubtree(watcher *fsnotify.Watcher, dir string) {
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			w.addWatch(watcher, path)
			w.emitExistingFiles(path)
		}
		return nil
	})
}
