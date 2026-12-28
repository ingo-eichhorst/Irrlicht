package git

import "time"

// gitTimeout is the ceiling for every shellout in this adapter whose cost does
// NOT grow with the number of commits in the repository. gitHistoryTimeout
// below is the other profile, and the reason there are two is #1553. Until
// #1543 there was no ceiling at all: seven plain exec.Command calls with no
// context, inside a long-lived daemon, on directories that can be network
// mounts or repos holding a lock.
//
// The value is this adapter's own rather than a copy of the 2s next door
// (processlifecycle's shelloutTimeout), because the workloads are not
// comparable — a `ps` answers about one PID, `git tag --contains` walks a
// commit graph. Measured on this repo (3209 commits across all refs, 325 MiB
// .git, git 2.50.1 / Apple Git-155, darwin/arm64, warm cache, ~7ms of each
// figure being process start): `rev-parse` 33ms, `for-each-ref refs/tags`
// 38ms, `tag --contains` 39ms. 5s is ~130x the heaviest of those.
//
// `tag --contains` is the one whose membership in this profile is a judgement
// rather than a fact, and #1553's own table had it backwards: it does not
// scale with the TAG count, it walks the commit graph, so it scales with
// history. Measured on a synthetic 1,000,000-commit repo carrying 40 tags:
// 1.04s for a commit near the root (the worst case — every tag contains it)
// against 38ms for a recent one. That is ~1us/commit where the two `log` walks
// below cost ~22, because it reads the commit GRAPH rather than every commit
// MESSAGE, so 5s covers roughly 5M commits. It stays in this profile rather
// than moving to the longer ceiling because it is also the call
// ComputeDoraMetrics makes most often — once per revert candidate — so a
// longer ceiling multiplies worst there (#1563).
//
// The consequence worth stating: these reads sit inside the detector loop,
// where 5s of stall is bad but bounded. That is what the value is chosen
// against, and it is why the history walks could not simply take it with them.
//
// It bounds ONE CALL, not one operation, and callers stack it —
// adoptGitMetadata makes 2, RefreshOnActivity up to 3, ComputeDoraMetrics
// 1 + len(in-window tags) + len(revertCandidates). That was #1563, and since
// #1563 the SUM is the caller's to bound: every method here takes a
// context.Context, so an operation that stacks calls derives one aggregate
// deadline over the whole sequence and each call runs under whichever of the
// two is shorter. What is NOT delegated is this ceiling — a caller with no
// aggregate at all (services.noGitBudget) still gets it per call, which is the
// property #1543 established and #1563 deliberately did not weaken.
//
// The three fixed-cost figures above are reproducible on demand since #1572, and
// re-running them is how the "~130x" claim stays honest as this repository grows
// — they are a property of a MACHINE UNDER A LOAD as much as of git, so read min
// rather than median when comparing across machines, and expect the medians to
// differ from the ones recorded here.
//
// regenerate: IRRLICHT_MEASURE_GIT_COSTS=1 go test ./core/adapters/outbound/git/
// -run TestMeasureGitCosts -v
const gitTimeout = 5 * time.Second

// gitHistoryTimeout is the ceiling for the shellouts whose cost grows with the
// size of the history: RevertedCommits (`log --all --grep`) and CommitsInRange
// (`log --pretty=%s` over the range, plus, only when the range holds a
// revert-shaped commit, a `log --no-walk --pretty=%B` over that subset — #1564
// split what was one `log --pretty=%B` call).
//
// #1553 is that ONE 5s ceiling covered both
// profiles — so a repository big enough to exceed it got a permanent NON-answer
// where before #1543 it got a correct-but-slow one, the DORA panel reading
// "could not read this project's git history" forever and the yield sweep
// logging an unread root every 30 minutes.
//
// MEASURED, on synthetic `git fast-import` repositories (one branch, ~60-byte
// commit messages, packed, warm cache, same machine and git as above):
//
//	commits              log --all --grep   log --pretty=%B
//	    3,209 (this repo)           0.15s   0.08s (over the 1,386 from HEAD)
//	  100,000                       1.89s   2.24s
//	1,000,000                      22.5s   30.5s
//
// Two things follow, and the first corrects #1553's own headline figure. 5s is
// NOT reached at 100k commits — that costs 1.9s, comfortably inside it; the
// wall is nearer 250k for the grep walk (19us/commit at 100k, 22us at 1M) and
// ~200k for the body walk. And 30s covers the largest history measured here,
// 1M commits — Linux-kernel scale — with ~25% headroom on the grep walk.
//
// The caveats belong to the measurement rather than to the constant: a
// synthetic repo's commit objects are far smaller than a real one's (this repo
// averages ~1.9 KB of message per commit against the synthetic's ~60 bytes), it
// carries ONE ref where `--all` on a real large repo iterates thousands, and
// the cache was warm. Read 1M commits as the shape of the curve, not as a
// guarantee for any particular repository.
//
// Why 30s and not 60. It bounds one CALL, and ComputeDoraMetrics stacks
// 1 + len(in-window tags) + len(revertCandidates) of them on a request served
// by a server whose WriteTimeout is deliberately 0 (#1563 is that aggregate).
// Every second here is multiplied by that count, so the value is chosen against
// the stack rather than against the largest repository imaginable.
//
// #1563 supplied the aggregate and did NOT revisit this number, which is worth
// stating because the relation now runs the other way too: an operation budget
// smaller than this ceiling would silently narrow it for every caller that
// stacks, so services.doraGitBudget is derived from it rather than picked
// beside it (the relation is pinned in core/cmd/irrlichd, the one package that
// depends on both — see HistoryCeiling below).
//
// And it is a TIME bound rather than a work bound, which #1553 asked to have
// argued rather than assumed. Both work bounds that issue proposed were
// measured and rejected:
//
//   - `--max-count` does not bound the work of a `--grep` scan at all. It caps
//     the commits OUTPUT, after filtering, so git still walks everything
//     looking for matches it never finds. Measured at 100k commits with no
//     matching commit: 1921.8ms with `--max-count=10` against 1923.5ms without.
//     "This repo has no reverts" is the ordinary case, so the option leaves
//     precisely the worst case untouched.
//   - `--since` derived from the DORA window changes the NUMBER, not only its
//     cost. LeadTime is the median of (release time - commit author time) over
//     a release's commits, so dropping the commits authored before the window
//     start drops the LONGEST lead times first: the median moves down and is
//     still published as Available:true. That is the biased-sample failure
//     gitMaxOutput's doc argues must never happen, arriving through a third
//     door.
//
// What DOES bound the work is the one bound that costs no semantics, and it is
// #1553's other half: ComputeDoraMetrics no longer asks for the commits of tags
// outside its window, because nothing reads them — the domain filters both
// LeadTime and DetectReverts through filterRange.
//
// Only the FIRST row of that curve is machine-producible, and #1572's generator
// says so rather than quietly reporting a shorter curve: it re-measures this
// repository's own point and prints the 100,000- and 1,000,000-commit rows as
// UNMEASURED, naming why. Building those needs ~200 lines of `git fast-import`
// stream generation and minutes per point, which is not a price worth paying on
// every run for a constant chosen against an ORDER OF MAGNITUDE. If the SHAPE of
// the curve is ever in doubt, re-measure it by hand as #1553 did — the two
// missing rows are the ones that would move the decision, and they are the ones
// nothing re-derives.
//
// regenerate: IRRLICHT_MEASURE_GIT_COSTS=1 go test ./core/adapters/outbound/git/
// -run TestMeasureGitCosts -v   (the 3,209-commit row only; the other two refuse by name)
const gitHistoryTimeout = 30 * time.Second

// HistoryCeiling is gitHistoryTimeout under an exported name, and it exists for
// exactly one reader: the test in core/cmd/irrlichd that pins
// services.DoraGitBudget against it (#1563).
//
// A second spelling of one number is a drift risk this repo normally refuses,
// so note that this one cannot drift — it is a constant DEFINED as the other,
// not a copy of its value — and that the alternative was worse. The aggregate
// budget lives in application/services, which core/architecture_test.go forbids
// from importing an adapter, so services cannot read gitHistoryTimeout at all;
// without an exported name the relation between the two would be a sentence in
// a doc comment, which is precisely the "number that documents behaviour but is
// not produced by it" AGENTS.md records drifting twice in two PRs.
const HistoryCeiling = gitHistoryTimeout

// costProfile names which of the two ceilings above a shellout runs under. It
// is a REQUIRED argument of run() rather than a default the call sites can
// inherit by omission, because picking wrong is silent in both directions: a
// history walk on the short ceiling is #1553 reintroduced, and an enrichment
// read on the long one stalls the detector loop for 30s. Deriving the profile
// from the subcommand was the alternative and was rejected — `git log -1
// --format=%s` is an entirely plausible future enrichment read, and it would
// inherit the history ceiling from its argv with nobody deciding that.
type costProfile int

const (
	// fixedCost is a shellout whose cost does not grow with the number of
	// commits — or, for `tag --contains`, grows ~20x more slowly than the two
	// history walks because it reads the commit graph rather than every commit
	// message (see gitTimeout, which carries that measurement).
	fixedCost costProfile = iota
	// historyCost is a shellout whose cost is bounded by the size of the
	// history rather than independent of it. Three call sites, all `git log`:
	// the two walks that read every commit MESSAGE in their range
	// (RevertedCommits, CommitsInRange's first call), and #1564's body fetch,
	// which reads a SUBSET of one range's messages — smaller, but bounded by
	// the range and not by a constant, so the short ceiling would make a
	// legitimately revert-heavy range a non-answer.
	historyCost
)

// gitMaxOutput caps how much of git's stdout is held in memory. The ceilings
// above bound how long git runs, not how much it writes in that time, and this
// runs inside a long-lived daemon: `git log --pretty=format:...%B` over full
// history measured 2,611,982 bytes on this repo — over the 1,386 commits
// reachable from HEAD, which is the population that command actually walks, so
// ~1.9 KB per commit. (It said "~810 bytes/commit" until #1553, which divided
// that same byte count by the 3,192-commit ALL-REFS population: two different
// populations, and every extrapolation from it was ~2.3x low.) So a
// 100k-commit repo is ~190 MB and a 1M-commit one ~1.9 GB, all buffered by
// cmd.Output() before #1543 with nothing to stop it.
//
// Which of the two bounds actually binds is worth knowing before reading #1553
// as more than it is. For RevertedCommits it is the ceiling, and raising it
// restored that method: its output is only the MATCHING bodies. For
// CommitsInRange it was NOT the ceiling — at 1.9 KB/commit, 64 MiB is reached
// at ~36,000 commits in a single range while 30s is not reached until ~1M, so
// #1553 left that method's real wall exactly where it was. That was #1564, and
// it is fixed at the source rather than by moving either bound: CommitsInRange
// no longer asks for a body it will not read (see that method), which puts its
// output at ~80 bytes/commit and the same 64 MiB at ~835,000 commits — past
// the ceiling, so the two walls are now in the order the ceiling's own
// reasoning assumes.
//
// Measured rather than extrapolated, on a 36,000-commit synthetic carrying
// 1.9 KB messages (the rate above), same machine and git:
//
//	%H %at %B (until #1564)   70,659,428 bytes   1,963/commit   overflows
//	%H %at %s (the range)      2,893,807 bytes      80/commit
//	%B for the 360 revert-shaped commits            708,665 bytes
//
// What remains, stated because a wall that has moved reads as a wall that has
// gone: the body fetch can still overflow, on a range holding ~36k
// revert-SHAPED commits. Reaching that needs a range that already exceeded this
// cap before #1564, so nothing that worked got worse — but the class is
// narrowed rather than removed.
//
// run() reports overflow as a NON-ANSWER rather than truncating, which is the
// opposite of cliprobe's choice and deliberately so: a truncated version banner
// still contains the version, whereas a truncated commit list silently drops
// releases and reverts, and DORA would then publish a smaller sample as though
// it were the whole one. "I could not read it all" is a fact; a biased median
// presented as Available:true is not.
//
// The bytes-per-commit rate is what every extrapolation above rests on, and it
// is the figure #1553 got ~2.3x low by dividing one byte count by the wrong
// population — so #1572's generator prints the population it used IN FULL
// ("commits from HEAD" / "commits across all refs") rather than a bare count,
// and refuses the rate BY NAME rather than printing a zero when it cannot be
// expressed. That refusal is not hypothetical: this generator's own first draft
// rendered `0 bytes out = 0/commit` for the grep walk and `41 bytes out =
// 0/commit` for `rev-parse`, both from an integer quotient, in a block that
// passed. core/internal/costreport carries the committed corpus.
//
// regenerate: IRRLICHT_MEASURE_GIT_COSTS=1 go test ./core/adapters/outbound/git/
// -run TestMeasureGitCosts -v   (the `log --pretty=%H %at %B` row is this rate)
const gitMaxOutput = 64 << 20
