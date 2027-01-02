package filesystem

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

// numbersOnlyTree returns a resolved temp directory and a function that makes
// directories below it.
func numbersOnlyTree(t *testing.T) (string, func(...string) string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root, func(parts ...string) string {
		dir := filepath.Join(append([]string{root}, parts...)...)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
}

func listFolders(t *testing.T, home string, folders ...string) *NumbersOnlyFolders {
	t.Helper()
	dir := t.TempDir()
	body, err := json.Marshal(map[string][]string{"numbers_only_folders": folders})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, PrivacyFile), body, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := LoadNumbersOnlyFolders(dir, home)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func requireJudged(t *testing.T, f *NumbersOnlyFolders, dir, want string) {
	t.Helper()
	if got := f.Judge(dir); got != want {
		t.Errorf("Judge(%s) = %q, want %q", dir, got, want)
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

func TestNumbersOnlyFolders_Directories(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	listed := mkdir("work", "clients")
	deep := mkdir("work", "clients", "app", "src")
	similar := mkdir("work", "clients-old")
	parent := mkdir("work")
	link(t, filepath.Join(listed, "app"), filepath.Join(root, "shortcut"))
	link(t, similar, filepath.Join(listed, "way-out"))
	f := listFolders(t, "", listed)

	for dir, want := range map[string]string{
		listed:                                 session.NumbersOnlyFolder,
		listed + "/":                           session.NumbersOnlyFolder,
		deep:                                   session.NumbersOnlyFolder,
		filepath.Join(listed, "deleted"):       session.NumbersOnlyFolder, // gone, and its place is known
		filepath.Join(root, "shortcut", "src"): session.NumbersOnlyFolder, // a link into the folder
		filepath.Join(root, "shortcut", "deleted"): session.NumbersOnlyFolder,
		filepath.Join(listed, "way-out"):           session.NumbersOnlyFolder, // named through the folder
		similar:                                    "",
		parent:                                     "",
		"":                                         session.NumbersOnlyUnknown,
		"app/src":                                  session.NumbersOnlyUnknown,
		filepath.Join(root, "never", "was"):        session.NumbersOnlyUnknown,
	} {
		requireJudged(t, f, dir, want)
	}
}

func TestNumbersOnlyFolders_ListedByLink(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	app := mkdir("disk", "clients", "app")
	link(t, filepath.Join(root, "disk", "clients"), filepath.Join(root, "clients"))
	requireJudged(t, listFolders(t, "", filepath.Join(root, "clients")), app, session.NumbersOnlyFolder)
}

func TestNumbersOnlyFolders_LetterCase(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	mkdir("Clients", "app")
	other := filepath.Join(root, "clients", "app")
	if _, err := os.Stat(other); err != nil {
		t.Skip("this file system tells letter case apart, so the two names are two folders")
	}
	requireJudged(t, listFolders(t, "", filepath.Join(root, "Clients")), other, session.NumbersOnlyFolder)
}

func TestNumbersOnlyFolders_Home(t *testing.T) {
	home, mkdir := numbersOnlyTree(t)
	f := listFolders(t, home, "~/clients")
	requireJudged(t, f, mkdir("clients", "app"), session.NumbersOnlyFolder)
	requireJudged(t, f, mkdir("open"), "")
	requireJudged(t, listFolders(t, home, "~"), mkdir("open"), session.NumbersOnlyFolder)
}

// A verdict outlives what it was made from: a deleted directory keeps the one
// it had, and a listed folder that is renamed still covers what is in it.
func TestNumbersOnlyFolders_LaterChanges(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	listed, open := mkdir("clients"), mkdir("open")
	f := listFolders(t, "", listed)
	requireJudged(t, f, open, "")
	requireJudged(t, f, listed, session.NumbersOnlyFolder)
	if err := os.Remove(open); err != nil {
		t.Fatal(err)
	}
	requireJudged(t, f, open, "")

	moved := filepath.Join(root, "moved")
	if err := os.Rename(listed, moved); err != nil {
		t.Fatal(err)
	}
	requireJudged(t, f, moved, session.NumbersOnlyFolder)

	// The name alone is not remembered: a link to the folder is judged anew.
	link(t, moved, open)
	requireJudged(t, f, open, session.NumbersOnlyFolder)
}

func TestNumbersOnlyFolders_Missing(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	typo := filepath.Join(root, "cleints")
	got := listFolders(t, "", mkdir("clients"), typo).Missing()
	if len(got) != 1 || got[0] != typo {
		t.Errorf("Missing() = %v, want only %s", got, typo)
	}
}

// runGit runs the real git: the files that link a worktree are git's to define.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func TestNumbersOnlyFolders_GitWorktrees(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	repo := mkdir("clients", "repo")
	part := mkdir("clients", "repo", "part")
	if err := os.WriteFile(filepath.Join(part, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "one")
	tree := filepath.Join(root, "trees", "feature")
	runGit(t, repo, "worktree", "add", "-q", tree)
	onlyThere := mkdir("trees", "feature", "part", "new")

	whole := listFolders(t, "", filepath.Join(root, "clients"))
	requireJudged(t, whole, tree, session.NumbersOnlyFolder)
	requireJudged(t, whole, filepath.Join(tree, "part"), session.NumbersOnlyFolder)

	onePart := listFolders(t, "", part)
	requireJudged(t, onePart, filepath.Join(tree, "part"), session.NumbersOnlyFolder)
	requireJudged(t, onePart, onlyThere, session.NumbersOnlyFolder)
	requireJudged(t, onePart, tree, "")
	requireJudged(t, onePart, repo, "")

	requireJudged(t, listFolders(t, "", mkdir("elsewhere")), tree, "")

	// A worktree whose repository is gone can no longer be followed.
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}
	requireJudged(t, whole, tree, session.NumbersOnlyUnknown)
}

func TestNumbersOnlyFolders_BareRepositoryWorktree(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	seed := mkdir("seed")
	runGit(t, seed, "init", "-q")
	runGit(t, seed, "commit", "-qm", "one", "--allow-empty")
	mkdir("clients")
	bare := filepath.Join(root, "clients", "repo.git")
	runGit(t, root, "clone", "-q", "--bare", seed, bare)
	tree := filepath.Join(root, "trees", "feature")
	runGit(t, bare, "worktree", "add", "-q", "-b", "feature", tree)
	requireJudged(t, listFolders(t, "", filepath.Join(root, "clients")), tree, session.NumbersOnlyFolder)
	requireJudged(t, listFolders(t, "", seed), tree, "")
}

func TestLoadNumbersOnlyFolders_Off(t *testing.T) {
	for name, body := range map[string]string{
		"no file": "", "no list": `{}`, "empty list": `{"numbers_only_folders": []}`, "null": `{"numbers_only_folders": null}`,
	} {
		dir := t.TempDir()
		if body != "" {
			if err := os.WriteFile(filepath.Join(dir, PrivacyFile), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if f, err := LoadNumbersOnlyFolders(dir, "/home/me"); f != nil || err != nil {
			t.Errorf("%s: got %v, %v, want the mode off", name, f, err)
		}
	}
}

// A setting that cannot be read covers everything.
func TestLoadNumbersOnlyFolders_BrokenCoversAll(t *testing.T) {
	_, mkdir := numbersOnlyTree(t)
	open := mkdir("open")
	bodies := map[string]string{
		"cut off":       `{"numbers_only_folders": ["/a"`,
		"empty file":    ``,
		"wrong type":    `{"numbers_only_folders": "/a"}`,
		"misspelled":    `{"numbers_only_folder": ["/a"]}`,
		"relative path": `{"numbers_only_folders": ["/a", "clients"]}`,
		"empty path":    `{"numbers_only_folders": [""]}`,
		"other user":    `{"numbers_only_folders": ["~you/clients"]}`,
		"second value":  `{"numbers_only_folders": []} {"numbers_only_folders": ["/a"]}`,
	}
	check := func(name, dir, home string) {
		f, err := LoadNumbersOnlyFolders(dir, home)
		if err == nil || f == nil {
			t.Errorf("%s: got %v, %v, want an error and a list that covers all", name, f, err)
			return
		}
		requireJudged(t, f, open, session.NumbersOnlySettings)
	}
	for name, body := range bodies {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, PrivacyFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		check(name, dir, "/home/me")
	}

	homeless := t.TempDir()
	if err := os.WriteFile(filepath.Join(homeless, PrivacyFile), []byte(`{"numbers_only_folders": ["~/clients"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	check("home not known", homeless, "")

	dangling := t.TempDir()
	link(t, filepath.Join(dangling, "gone.json"), filepath.Join(dangling, PrivacyFile))
	check("dangling link", dangling, "/home/me")

	directory := t.TempDir()
	if err := os.Mkdir(filepath.Join(directory, PrivacyFile), 0o755); err != nil {
		t.Fatal(err)
	}
	check("a directory", directory, "/home/me")
}

// Git does not always keep a repository's own directory in its checkout. A
// submodule's is in the repository around it, and names the checkout.
func TestNumbersOnlyFolders_SubmoduleWorktree(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	source, super := mkdir("source"), mkdir("super")
	for _, repo := range []string{source, super} {
		runGit(t, repo, "init", "-q")
		runGit(t, repo, "commit", "-qm", "one", "--allow-empty")
	}
	runGit(t, super, "-c", "protocol.file.allow=always", "submodule", "add", "-q", source, "client")
	runGit(t, super, "commit", "-qm", "two")
	client := filepath.Join(super, "client")
	tree := filepath.Join(root, "trees", "client-feature")
	runGit(t, client, "worktree", "add", "-q", tree)

	listed := listFolders(t, "", client)
	requireJudged(t, listed, client, session.NumbersOnlyFolder)
	requireJudged(t, listed, tree, session.NumbersOnlyFolder)
	requireJudged(t, listFolders(t, "", mkdir("elsewhere")), tree, "")

	// The submodule's copy in a worktree of the repository around it, and a
	// worktree of that copy.
	superTree := filepath.Join(root, "trees", "super-feature")
	runGit(t, super, "worktree", "add", "-q", superTree)
	runGit(t, superTree, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "-q")
	treeOfCopy := filepath.Join(root, "trees", "copy-feature")
	runGit(t, filepath.Join(superTree, "client"), "worktree", "add", "-q", treeOfCopy)
	listed = listFolders(t, "", super)
	requireJudged(t, listed, filepath.Join(superTree, "client"), session.NumbersOnlyFolder)
	requireJudged(t, listed, treeOfCopy, session.NumbersOnlyFolder)
}

// With --separate-git-dir nothing leads from a worktree to the checkout, so
// what the worktree belongs to is not known.
func TestNumbersOnlyFolders_SeparateGitDirWorktree(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	checkout := mkdir("clients", "repo")
	gitDirs := mkdir("gitdirs")
	runGit(t, checkout, "init", "-q", "--separate-git-dir", filepath.Join(gitDirs, "repo"))
	runGit(t, checkout, "commit", "-qm", "one", "--allow-empty")
	tree := filepath.Join(root, "trees", "feature")
	runGit(t, checkout, "worktree", "add", "-q", tree)

	listed := listFolders(t, "", filepath.Join(root, "clients"))
	requireJudged(t, listed, checkout, session.NumbersOnlyFolder)
	requireJudged(t, listed, tree, session.NumbersOnlyUnknown)
	requireJudged(t, listFolders(t, "", gitDirs), tree, session.NumbersOnlyFolder)
}

// Listed folders on a share that no longer answers must not hold up the
// sessions in other folders, more than once and for more than one limit.
func TestNumbersOnlyFolders_FoldersThatDoNotAnswer(t *testing.T) {
	root, mkdir := numbersOnlyTree(t)
	local, open := mkdir("local"), mkdir("open")
	link(t, local, filepath.Join(root, "to-local"))
	link(t, mkdir("share"), filepath.Join(root, "to-share"))
	var folders []string
	for i := range 10 {
		folders = append(folders, mkdir("share", strconv.Itoa(i)))
	}
	f := listFolders(t, "", append(folders, local)...)
	release, asked := make(chan struct{}), make(chan struct{}, 1000)
	f.stat = func(path string) (os.FileInfo, error) {
		if path != local {
			asked <- struct{}{}
			<-release
		}
		return os.Stat(path)
	}
	timed := func(what string, limit time.Duration, judge func()) {
		start := time.Now()
		judge()
		if took := time.Since(start); took > limit {
			t.Errorf("%s took %v, want at most %v", what, took, limit)
		}
	}
	timed("the first answer", 5*lookLimit, func() {
		requireJudged(t, f, filepath.Join(root, "to-local"), session.NumbersOnlyFolder)
	})
	timed("40 more answers", 10*lookLimit, func() {
		for range 20 {
			requireJudged(t, f, open, "")
			requireJudged(t, f, filepath.Join(folders[0], "gone"), session.NumbersOnlyFolder)
		}
	})
	if n := len(asked); n != len(folders) {
		t.Errorf("%d looks at %d folders that do not answer, want one each", n, len(folders))
	}

	close(release)
	deadline := time.Now().Add(10 * time.Second)
	for f.Judge(filepath.Join(root, "to-share", "9")) != session.NumbersOnlyFolder {
		if time.Now().After(deadline) {
			t.Fatal("the folder answers again and is still not looked at")
		}
		time.Sleep(time.Millisecond)
	}
}
