package git

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"irrlicht/core/pkg/pathutil"
	"irrlicht/core/pkg/shellout"
)

// gitPath is resolved once from a fixed set of trusted directories rather
// than trusted PATH, per go:S4036.
var gitPath = pathutil.MustResolve("git")

// gitRevParseCmd is the git subcommand shared by GetBranch, GetHeadCommit,
// and GetGitRoot to resolve refs, commits, and repo-relative paths.
const gitRevParseCmd = "rev-parse"

// gitCmd builds one bounded git child process. Injected so a test can arrange
// the one distinction that matters here and that no faked return value can
// pin: a child that RAN to a normal exit versus one killed or never started.
// The shape is processlifecycle's shelloutCmd (#1524/#1538) with the two
// arguments every git call varies.
type gitCmd func(ctx context.Context, dir string, args ...string) *exec.Cmd

// Adapter implements ports/outbound.GitResolver using local git commands and
// transcript file inspection.
//
// Its four fields are the adapter's four test seams, and they share ONE shape
// rather than four: each is read through an accessor that falls back to the
// production value, so the zero value of the struct is the production adapter
// and no seam can be left in a state the daemon would never build. #1554 is
// why that uniformity is worth stating — the binary was the one field-less
// seam, so the only way to drive the production builder at a stub was to
// mutate the package var `gitPath`, which every parallel test in the package
// shares. #1553's second ceiling took the same shape rather than inventing a
// fifth.
type Adapter struct {
	// cmd is execGitCmd unless a test injected a fake child. Injected so a
	// test can arrange the one distinction no faked return value can pin: a
	// child that RAN to a normal exit versus one killed or never started.
	cmd gitCmd
	// timeout is gitTimeout unless a test lowered it. Injected because driving
	// the ceiling means waiting it out, and two tests waiting out 5s each is
	// both slow and the most load-sensitive thing in the package.
	// TestProductionAdapterIsBounded deliberately does NOT use this seam: it
	// goes through New(), so the real constant stays proven.
	timeout time.Duration
	// historyTimeout is gitHistoryTimeout unless a test lowered it — #1553's
	// second ceiling. It is its own field rather than a multiple of timeout
	// because the only way to observe that a history walk is NOT bounded by
	// the enrichment ceiling is to drive the two at different values in one
	// adapter (TestTheTwoCeilingsAreIndependentAtRuntime), and a multiple
	// cannot express that. Waiting out the real 30s is not a cost this suite
	// can pay, so the production wiring is proven by the DEADLINE the
	// production adapter sets rather than by outliving it
	// (TestEachShelloutRunsUnderTheCeilingForItsCostProfile).
	historyTimeout time.Duration
	// path is gitPath unless a test injected another executable — the seam
	// #1554 added, and the reason it exists is the one the other two already
	// had: TestProductionAdapterIsBounded must point the PRODUCTION builder at
	// a stalling stub, and the alternative it used to take was assigning to
	// the package var while calling t.Parallel(). That was clean only for as
	// long as no other parallel test called New(), an invariant nothing
	// enforced.
	path string
}

// New returns a new git Adapter.
//
// It names the three production values it can name even though the accessors
// below would supply the same ones from the zero value, so what the daemon
// runs stays readable here rather than only assembled from fallbacks. The
// builder is the exception and is left to builder(): naming it would mean
// storing a method value bound to this very Adapter (`a.cmd = a.execGitCmd`),
// and a copy of that struct would then keep running the ORIGINAL's binary.
func New() *Adapter {
	return &Adapter{timeout: gitTimeout, historyTimeout: gitHistoryTimeout, path: gitPath}
}

// execGitCmd is the production builder: git, resolved through pathutil rather
// than the inherited PATH (go:S4036), run in dir.
//
// It is a METHOD rather than the package-level function it was until #1554,
// because the executable it runs is now the adapter's own field. That is the
// whole of the fix: a test injects into the value it built instead of into
// state every other test in the package shares.
func (a *Adapter) execGitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, a.binary(), args...)
	cmd.Dir = dir
	return cmd
}

// builder is the adapter's command builder, defaulting to the production one
// so that an Adapter built by a struct literal shells out to real git rather
// than panicking on a nil func — the same polarity ceiling() and binary()
// take, and the reason New() can leave the field unset (see New()).
func (a *Adapter) builder() gitCmd {
	if a.cmd != nil {
		return a.cmd
	}
	return a.execGitCmd
}

// ceiling is the adapter's fixed-cost timeout, defaulting to gitTimeout so a
// zero-valued Adapter (a struct literal in a test) is still bounded rather
// than unbounded — the failure mode #1543 is about.
func (a *Adapter) ceiling() time.Duration {
	if a.timeout > 0 {
		return a.timeout
	}
	return gitTimeout
}

// historyCeiling is the adapter's timeout for the two history walks,
// defaulting to gitHistoryTimeout exactly as ceiling() defaults to gitTimeout.
// The fallback matters more here than the symmetry does: every helper in this
// package's tests predates #1553 and sets only `timeout`, so without it a
// history walk in any of them would run under a ZERO ceiling — a
// context.WithTimeout that fires immediately, i.e. every history read a
// non-answer for a reason that has nothing to do with git.
func (a *Adapter) historyCeiling() time.Duration {
	if a.historyTimeout > 0 {
		return a.historyTimeout
	}
	return gitHistoryTimeout
}

// ceilingFor is the single place a cost profile chooses a ceiling, so the two
// accessors above stay one-per-field and the mapping stays one expression
// rather than one per call site.
func (a *Adapter) ceilingFor(cost costProfile) time.Duration {
	if cost == historyCost {
		return a.historyCeiling()
	}
	return a.ceiling()
}

// binary is the git executable this adapter runs, defaulting to gitPath
// exactly as ceiling() defaults to gitTimeout. An empty path would otherwise
// reach exec.CommandContext as "", which fails with a non-answer on every
// call — a zero-valued Adapter that silently resolves NOTHING.
func (a *Adapter) binary() string {
	if a.path != "" {
		return a.path
	}
	return gitPath
}

// run executes `git args...` in dir under the ceiling cost names, and reports
// whether git ANSWERED — as opposed to never having been asked.
//
// ctx is the CALLER'S budget, and it is a required argument for the reason
// costProfile is: an operation that stacks calls has to decide where its
// aggregate comes from, and a default would let it decide by omission. Two
// deadlines are in play and the shorter always wins — this adapter's own
// ceiling, derived here per call so a caller with no aggregate is still bounded
// (#1543), and whatever the caller brought (#1563). A caller that deliberately
// has none says so by name rather than by silence; services.noGitBudget is that
// name, and its doc carries which paths are on it and why.
//
// An expired ctx arriving here is a NON-answer, not an empty one, and it costs
// no new code: os/exec fails before Start, the error is not an *exec.ExitError
// at all, and shellout.Answered already reports false for it (measured — see
// that predicate's doc). That is what lets an abandoned sub-call compose with
// #1543's polarity instead of needing a fourth state.
//
// answered is false for exactly three things: the ceiling killed the child,
// the child never started (git missing, fork failure), or its output exceeded
// gitMaxOutput. It is TRUE for every non-zero exit git produces on its own,
// because git has no exit status meaning "I could not look": measured on git
// 2.50.1 / Apple Git-155 (darwin/arm64), not-a-repo is 128 for all six
// subcommands this adapter runs, an unborn branch's rev-parse is 128, a range
// naming an unknown ref is 128, `tag --contains` with an unresolvable object
// name is 129, and "no tags" / "no reverts" are 0 with empty stdout. That is
// why shellout.Answered is called in its EMPTY-variadic form here — the same
// form, for the same reason, that plutil uses (#1524).
//
// One non-answer is PERMANENT rather than transient, and callers must not
// reason as if retrying fixes it: when dir no longer exists, os/exec fails at
// chdir BEFORE the child is started, so there is no exit status and this
// reports answered=false forever. Cleaned-up worktrees are the ordinary case
// here — GetGitRoot and GetProjectName survive it because they walk up to the
// nearest existing ancestor first (nearestExistingDir), and the other six
// deliberately do not, because walking up would answer about a DIFFERENT
// directory's branch or history. Measured across all eight methods in #1551's
// QA.
//
// The limit that reading buys: a repo whose objects are corrupt, or whose
// .git is on a filesystem returning EIO, also exits 128, so this reports it as
// "git answered: not a repo". That is the reading git itself gives (it prints
// `fatal:`), and it is the pre-existing behaviour; the distinction #1543 is
// about is "git could not be RUN" versus "git ran and said no", and that is
// the line drawn here.
func (a *Adapter) run(ctx context.Context, cost costProfile, dir string, args ...string) (out []byte, answered bool) {
	return a.runWithInput(ctx, cost, dir, nil, args...)
}

// runWithInput is run with something on the child's stdin. Exactly one call
// site supplies one — CommitsInRange's body fetch, which hands git a newline-
// separated list of revisions for `log --no-walk --stdin` (#1564).
//
// stdin is an in-memory reader and must stay one. The nil default below is not
// bookkeeping: a git that decided to WAIT for input would otherwise block until
// the ceiling, which is why run() leaves it nil and says so. A finite
// bytes.Reader cannot produce that — git reaches EOF whether or not it wanted
// more — so this widens the surface by an amount that is bounded by the
// argument's type rather than by a convention. A pipe fed by a goroutine, or
// anything that can block, would not be.
//
// The alternative was putting the revisions on ARGV, and it was rejected on a
// measurement rather than on taste: at 41 bytes per hash a range holding more
// than ~25k revert-shaped commits exceeds ARG_MAX, and execve then fails before
// Start — a non-answer for a range that reads fine TODAY. Feeding them through
// stdin is what makes #1564 strictly better than what it replaces in every case
// rather than better in the common one, and it is pinned by
// TestBodyFetchPutsItsRevisionsOnStdinNotArgv.
func (a *Adapter) runWithInput(ctx context.Context, cost costProfile, dir string, stdin io.Reader, args ...string) (out []byte, answered bool) {
	if dir == "" {
		// Nothing was asked, so nothing failed — the reading processTTYVia
		// gives a non-positive pid. Deciding it here rather than at each
		// method keeps it one fact: it is a property of starting a child, not
		// of any particular git subcommand.
		return nil, true
	}
	ctx, cancel := context.WithTimeout(ctx, a.ceilingFor(cost))
	defer cancel()

	cmd := a.builder()(ctx, dir, args...)
	cmd.WaitDelay = shellout.WaitDelay
	// nil for every call but one, and a nil Stdin is already /dev/null, so
	// os/exec never hands the daemon's own stdin to the child. Spelled out so
	// a later edit does not "helpfully" wire one up — a git that decided to
	// prompt (a credential helper, a hook) would then block until the ceiling.
	// The one exception is runWithInput's finite in-memory reader, whose doc
	// carries why that hazard cannot arise from it.
	cmd.Stdin = stdin
	buf := shellout.CappedBuffer{Limit: gitMaxOutput}
	cmd.Stdout = &buf
	// stderr is left nil (i.e. /dev/null) rather than captured: nothing here
	// reads it, and a pipe nobody drains is a way to block.
	err := cmd.Run()

	if !shellout.Answered(err) {
		return nil, false
	}
	if buf.Overflowed() {
		return nil, false
	}
	if err != nil {
		// git RAN and reported a failure. That is an answer — "not a repo",
		// "no such ref" — but its stdout is NOT the answer's content, and
		// returning it is a defect in both directions:
		//
		//   - `git rev-parse HEAD` on an unborn branch exits 128 and writes
		//     the literal string "HEAD" to STDOUT (measured, git 2.50.1 /
		//     Apple Git-155, darwin/arm64). Forwarding that made
		//     GetHeadCommit report "HEAD" as a commit SHA, which
		//     CaptureYieldOnReady then persisted as YieldProductive.
		//   - A `git log` that streams commits and then hits a fatal (a
		//     corrupt object) exits 128 having already written a PREFIX of
		//     the history. Forwarding it hands DORA a silently truncated
		//     commit list — the exact harm gitMaxOutput's doc argues must
		//     never happen, arriving through a different door.
		//
		// Discarding it restores what .Output()'s `if err != nil` arm did
		// before #1543, while keeping the non-answer distinction that arm
		// could not express.
		return nil, true
	}
	return buf.Bytes(), true
}

// GetBranch returns the current git branch for the given working directory.
//
// answered is false when git could not be RUN at all (see run). It is TRUE
// with an empty branch for every case where git answered and there is no
// branch to report: dir is not a repo, HEAD is detached, or the branch is
// unborn. Callers must not overwrite a branch they already hold on a
// non-answer — an empty string there carries no information (#1485/#1543).
func (a *Adapter) GetBranch(ctx context.Context, dir string) (string, bool) {
	out, answered := a.run(ctx, fixedCost, dir, gitRevParseCmd, "--abbrev-ref", "HEAD")
	if !answered {
		return "", false
	}
	branch := strings.TrimSpace(string(out))
	if branch == "" || branch == "HEAD" {
		return "", true
	}
	// Claude Code worktree branches are named "worktree-<slug>" — strip the prefix.
	branch = strings.TrimPrefix(branch, "worktree-")
	return branch, true
}

// GetHeadCommit returns the full SHA of the current HEAD commit for the given
// working directory. An empty SHA with answered=true means git ran and there
// is no HEAD — not a git repo, or an unborn branch with no commits yet (#373).
// answered=false means git could not be run, which is not evidence about
// either.
func (a *Adapter) GetHeadCommit(ctx context.Context, dir string) (string, bool) {
	out, answered := a.run(ctx, fixedCost, dir, gitRevParseCmd, "HEAD")
	if !answered {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// GetGitRoot returns the absolute path of the git repo root for the given
// directory. For worktrees it returns the main repo root (not the worktree
// path). If dir has been deleted (e.g. a cleaned-up worktree), it walks up to
// the nearest existing ancestor so the repo can still be resolved.
//
// An empty root with answered=true means git ran and dir is not inside a
// repository; answered=false means git could not be run, and reporting that to
// a user as "project not found or not a git repository" is a second false
// claim #1543 removes.
func (a *Adapter) GetGitRoot(ctx context.Context, dir string) (string, bool) {
	// This guard must stay, and it is NOT the one run() absorbed:
	// nearestExistingDir("") walks Dir("") == "." and Stat(".") succeeds, so
	// without it an empty dir would resolve to the DAEMON'S OWN working
	// directory and report that repo's root.
	if dir == "" {
		return "", true
	}
	dir = nearestExistingDir(dir)
	out, answered := a.run(ctx, fixedCost, dir, gitRevParseCmd, "--path-format=absolute", "--git-common-dir")
	if !answered {
		return "", false
	}
	gitDir := strings.TrimSpace(string(out))
	if gitDir == "" {
		return "", true
	}
	// gitDir is e.g. "/Users/x/projects/irrlicht/.git"
	root := filepath.Dir(gitDir)
	if root == "" || root == "." || root == "/" {
		return "", true
	}
	return root, true
}

// nearestExistingDir returns dir if it exists, otherwise walks up to the
// nearest existing ancestor directory. Returns "" if no ancestor exists.
func nearestExistingDir(dir string) string {
	for {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// GetProjectName returns the project name for the given directory.
// It uses the git repo root directory name so that sessions in subdirectories
// of the same repo share the same project name.
// Falls back to filepath.Base(dir) if not inside a git repo.
//
// It runs no child process of its own — the second return is GetGitRoot's,
// forwarded. That forwarding is the point rather than bookkeeping: on a
// non-answer the returned name is the directory basename, which for a worktree
// is the WORKTREE's name rather than the repo's, and the one consumer that
// caches this (filesystem.ConcurrencyTracker) memoises for the daemon's
// lifetime. A guess cached forever as though it were resolved is the same
// defect one layer up (#1528's "memoize a non-answer as a non-answer").
func (a *Adapter) GetProjectName(ctx context.Context, dir string) (string, bool) {
	root, answered := a.GetGitRoot(ctx, dir)
	if root != "" {
		return filepath.Base(root), answered
	}
	// Fallback for non-git directories.
	if dir == "" {
		return "", answered
	}
	name := filepath.Base(dir)
	if name == "." || name == "/" || name == "" {
		return "", answered
	}
	return name, answered
}
