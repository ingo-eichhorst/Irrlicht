// numbers_only_folders.go reads the user's list of numbers-only folders
// (#2372) from privacy.json in the daemon's data directory and answers which
// directories it covers. No file, or an empty list, means the mode is off. A
// file that is there and cannot be read covers everything: a privacy setting
// that fails must not show what it was written to hide.
package filesystem

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"irrlicht/core/domain/session"
)

// PrivacyFile is the name of the settings file in the data directory.
const PrivacyFile = "privacy.json"

// privacySettings is the shape of privacy.json. A key that is not here is an
// error, so a misspelled setting does not pass for one that is off.
type privacySettings struct {
	NumbersOnlyFolders []string `json:"numbers_only_folders"`
}

// NumbersOnlyFolders implements outbound.NumbersOnlyFolders. Safe for
// concurrent use.
type NumbersOnlyFolders struct {
	unreadable bool
	listed     []listedFolder
	stat       func(path string) (os.FileInfo, error) // os.Stat, except in tests

	mu sync.Mutex
	// cleared holds the directories judged to be in no listed folder while
	// they existed. A deleted one can no longer be looked at, and keeps its
	// answer.
	cleared map[string]struct{}
}

// listedFolder is one folder of the list: its path and, when it exists, its
// identity. The identity read last is kept, so a folder that is renamed while
// the daemon runs still covers the sessions in it.
type listedFolder struct {
	path string
	info os.FileInfo
	// looking is the look at the folder that has not been taken in yet, or nil.
	looking chan os.FileInfo
}

// lookLimit is how long the looks at the listed folders may hold up the caller.
const lookLimit = 200 * time.Millisecond

// LoadNumbersOnlyFolders reads dir/privacy.json. It returns nil when no folder
// is listed. An error comes with a non-nil value that covers every directory.
func LoadNumbersOnlyFolders(dir, home string) (*NumbersOnlyFolders, error) {
	path := filepath.Join(dir, PrivacyFile)
	paths, err := readListedFolders(path, home)
	if err != nil {
		return &NumbersOnlyFolders{unreadable: true}, fmt.Errorf("%s: %w", path, err)
	}
	if len(paths) == 0 {
		return nil, nil
	}
	f := &NumbersOnlyFolders{cleared: map[string]struct{}{}, stat: os.Stat}
	for _, p := range paths {
		f.listed = append(f.listed, listedFolder{path: p})
	}
	return f, nil
}

func readListedFolders(path, home string) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		// A dangling link reads as "not there" and is not: someone put it.
		if _, lerr := os.Lstat(path); lerr == nil {
			return nil, err
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s privacySettings
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more text after the settings")
	}
	out := make([]string, 0, len(s.NumbersOnlyFolders))
	for i, p := range s.NumbersOnlyFolders {
		if p == "~" || strings.HasPrefix(p, "~/") {
			if home == "" {
				return nil, fmt.Errorf("numbers_only_folders[%d]: the home directory is not known", i)
			}
			p = filepath.Join(home, p[1:])
		}
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("numbers_only_folders[%d] is not an absolute path", i)
		}
		out = append(out, filepath.Clean(p))
	}
	return out, nil
}

// Missing lists the folders of the list that are not found, for a warning: the
// likely cause is a typing error, and then the folder that was meant is not
// covered.
func (f *NumbersOnlyFolders) Missing() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	f.refresh()
	for _, l := range f.listed {
		if l.info == nil {
			out = append(out, l.path)
		}
	}
	return out
}

// refresh looks the listed folders up again. A folder on a network share whose
// server is gone can block for as long as it likes, and this runs for every
// session, so a look that takes too long is left alone until it ends. Until
// then the folder is covered by its path and by the identity it had before. The
// caller holds f.mu.
func (f *NumbersOnlyFolders) refresh() {
	started := make([]bool, len(f.listed))
	for i := range f.listed {
		if l := &f.listed[i]; l.looking == nil {
			looking, path := make(chan os.FileInfo, 1), l.path
			l.looking, started[i] = looking, true
			go func() {
				info, _ := f.stat(path)
				looking <- info
			}()
		}
	}
	limit, cancel := context.WithTimeout(context.Background(), lookLimit)
	defer cancel()
	for i := range f.listed {
		l := &f.listed[i]
		if started[i] {
			select {
			case info := <-l.looking:
				l.takeIn(info)
				continue
			case <-limit.Done():
			}
		}
		select {
		case info := <-l.looking:
			l.takeIn(info)
		default:
		}
	}
}

// takeIn ends a look at the folder. info is nil when it was not found.
func (l *listedFolder) takeIn(info os.FileInfo) {
	l.looking = nil
	if info != nil {
		l.info = info
	}
}

// Judge implements outbound.NumbersOnlyFolders.
func (f *NumbersOnlyFolders) Judge(dir string) string {
	if f.unreadable {
		return session.NumbersOnlySettings
	}
	if !filepath.IsAbs(dir) {
		return session.NumbersOnlyUnknown
	}
	dir = filepath.Clean(dir)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refresh()
	covered, known := f.covers(dir, maxWorktreeHops)
	switch {
	case covered:
		return session.NumbersOnlyFolder
	case known:
		f.cleared[dir] = struct{}{}
		return ""
	}
	if _, was := f.cleared[dir]; was {
		return ""
	}
	return session.NumbersOnlyUnknown
}

// maxWorktreeHops bounds how often covers goes on from a worktree to its main
// checkout. The checkout can be in a worktree too, when it is a submodule.
const maxWorktreeHops = 4

// covers reports whether dir, or the same directory in the main checkout when
// dir is in a linked git worktree, is in a listed folder. known is false when
// that could not be settled; covered is then only what was found anyway.
func (f *NumbersOnlyFolders) covers(dir string, hops int) (covered, known bool) {
	inside, resolved, exists := f.holds(dir)
	if inside {
		return true, true
	}
	known = exists
	for p := resolved; ; p = filepath.Dir(p) {
		repo, linked, err := mainCheckout(p)
		if err != nil {
			known = false
		}
		switch {
		case linked && hops == 0:
			known = false
		case linked:
			// The repository itself may be listed, or only a folder in it. In
			// the second case the worktree is covered from that folder down,
			// as the main checkout is. That the folder is only in the worktree
			// does not make it unknown.
			rel, _ := filepath.Rel(p, resolved)
			if in, _ := f.covers(filepath.Join(repo, rel), hops-1); in {
				return true, true
			}
		}
		if p == filepath.Dir(p) {
			return false, known
		}
	}
}

// holds reports whether dir is a listed folder or below one. It compares the
// paths as written and, on the way up from dir, file identity, which also
// answers for links and for letter case. A directory that does not exist is
// judged by the nearest one above it that does; resolved is dir with its links
// followed as far as it exists.
func (f *NumbersOnlyFolders) holds(dir string) (inside bool, resolved string, exists bool) {
	for _, l := range f.listed {
		if within(l.path, dir) {
			return true, dir, false // without a look at the disk, which may not answer
		}
	}
	resolved, exists = resolveExisting(dir)
	for p := resolved; ; p = filepath.Dir(p) {
		if info, err := os.Stat(p); err == nil {
			for _, l := range f.listed {
				if l.info != nil && os.SameFile(info, l.info) {
					return true, resolved, exists
				}
			}
		}
		if p == filepath.Dir(p) {
			return false, resolved, exists
		}
	}
}

// resolveExisting follows the links in dir. When dir does not exist it follows
// those of the nearest directory above it that does and puts the rest behind.
func resolveExisting(dir string) (resolved string, exists bool) {
	rest := ""
	for p := dir; ; p = filepath.Dir(p) {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest), rest == ""
		}
		if p == filepath.Dir(p) {
			return dir, false
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// within reports whether path is root or below it, by name alone.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

// mainCheckout returns the directory of the main checkout when dir is the top
// of a linked git worktree. It reads the files git keeps for that and does not
// run git, so it can answer on every activity of a session. linked is false for
// an ordinary checkout, for a submodule and for a directory that is none of
// these. An error means that dir looks like a worktree and cannot be followed
// to its checkout; main is then the repository's git directory, when that much
// is known.
func mainCheckout(dir string) (main string, linked bool, err error) {
	link := filepath.Join(dir, ".git")
	info, err := os.Stat(link) // #nosec G703 -- a session's own directory and those above it; only whether the file is there is used
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, nil
	}
	data, err := readGitFile(link)
	if err != nil {
		return "", false, err
	}
	gitDir, ok := strings.CutPrefix(data, "gitdir:")
	if !ok {
		return "", false, fmt.Errorf("%s names no git directory", link)
	}
	gitDir = against(dir, strings.TrimSpace(gitDir))
	if _, err := os.Stat(gitDir); err != nil { // #nosec G703 -- named by the .git file of a session's own directory; only whether it is there is used
		return "", false, err
	}
	data, err = readGitFile(filepath.Join(gitDir, "commondir"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil // a submodule
	}
	if err != nil {
		return "", false, err
	}
	main, err = checkoutOf(against(gitDir, data))
	return main, true, err
}

// checkoutOf returns the directory of the checkout that the git directory
// gitDir belongs to, and gitDir itself for a bare repository. A git directory
// that is not called .git is that of a submodule, which names its checkout, of
// a bare repository, which says so, or one put elsewhere with
// --separate-git-dir. Nothing leads back from the last, so gitDir comes with an
// error.
func checkoutOf(gitDir string) (string, error) {
	if filepath.Base(gitDir) == ".git" {
		return filepath.Dir(gitDir), nil
	}
	core := map[string]string{}
	for _, name := range []string{"config", "config.worktree"} {
		data, err := readGitFile(filepath.Join(gitDir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return gitDir, err
		}
		readCoreSection(data, core)
	}
	// A quoted value, or one with a comment, is more than this reads.
	if checkout := core["worktree"]; checkout != "" && !strings.ContainsAny(checkout, `"\#;`) {
		return against(gitDir, checkout), nil
	}
	if core["worktree"] == "" && core["bare"] == "true" {
		return gitDir, nil
	}
	return gitDir, fmt.Errorf("%s does not say where its checkout is", gitDir)
}

// readCoreSection puts the settings of the [core] sections of a git
// configuration file into core, as far as they are written one to a line.
func readCoreSection(config string, core map[string]string) {
	inCore := false
	for line := range strings.Lines(config) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			inCore = strings.EqualFold(line, "[core]")
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok && inCore {
			core[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
		}
	}
}

// readGitFile reads one of the small files that link a git worktree with its
// repository, without the white space around its text.
func readGitFile(path string) (string, error) {
	data, err := os.ReadFile(path) // #nosec G304 G703 -- path starts at a session's own directory; what the file says is only compared with the listed folders, never served or logged
	return strings.TrimSpace(string(data)), err
}

// against resolves p relative to base unless it is absolute.
func against(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(base, p)
}
