package git

import (
	"bytes"
	"context"
	"regexp"
	"strconv"
	"strings"

	"irrlicht/core/domain/dora"
)

// revertTrailer matches the "This reverts commit <sha>." trailer that
// `git revert` writes into the body of a revert commit (#373).
var revertTrailer = regexp.MustCompile(`(?m)^This reverts commit ([0-9a-f]{7,40})`)

// releaseTagPattern matches release tags of the form v<major>.<minor>.<patch>
// (this repo's version.json convention) — used by the DORA metrics methods
// below to filter out non-release tags (#951).
var releaseTagPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// RevertedCommits returns the full SHAs reverted in the repo containing dir,
// parsed from the "This reverts commit <sha>." trailer that `git revert`
// writes. It scans all reachable history (`--all`), so a revert on any branch
// counts — the documented v1 behavior (#373).
//
// A nil slice with answered=true means git ran and this repo has no reverts
// (or is not a repo at all): a sweep over many projects must tolerate non-git,
// permission-denied and missing directories without failing, and git reports
// all of those as ordinary non-zero exits. answered=false means the scan did
// not happen, which is NOT "no reverts" — treating it as such is what makes a
// yield sweep report "nothing flipped" for a repo it never read (#1543).
func (a *Adapter) RevertedCommits(ctx context.Context, dir string) ([]string, bool) {
	out, answered := a.run(ctx, historyCost, dir, "log", "--all", "--grep", "^This reverts commit ", "--pretty=format:%b")
	if !answered {
		return nil, false
	}
	matches := revertTrailer.FindAllSubmatch(out, -1)
	if len(matches) == 0 {
		return nil, true
	}
	shas := make([]string, 0, len(matches))
	for _, m := range matches {
		shas = append(shas, string(m[1]))
	}
	return shas, true
}

// ListReleaseTags returns every release tag in the repo containing dir,
// oldest-first by creation date (#951). A nil slice with answered=true means
// git ran and there are no release tags (or dir is not a repo);
// answered=false means git could not be run, and reporting that as "no
// releases found for this project" is the false claim #1543 removes.
func (a *Adapter) ListReleaseTags(ctx context.Context, dir string) ([]dora.TagInfo, bool) {
	out, answered := a.run(ctx, fixedCost, dir, "for-each-ref", "--sort=creatordate", "--format=%(refname:short)%09%(creatordate:unix)", "refs/tags")
	if !answered {
		return nil, false
	}
	var tags []dora.TagInfo
	for _, line := range strings.Split(string(out), "\n") {
		name, epochStr, ok := strings.Cut(line, "\t")
		if !ok || !releaseTagPattern.MatchString(name) {
			continue
		}
		epoch, err := strconv.ParseInt(epochStr, 10, 64)
		if err != nil {
			continue
		}
		tags = append(tags, dora.TagInfo{Name: name, Epoch: epoch})
	}
	return tags, true
}

// commitSubjectFormat and commitBodyFormat are the two shapes CommitsInRange
// asks for. \x01/\x02 are ASCII control bytes used as record/field separators
// — they won't collide with real commit message content, so a multi-line %B
// body can be parsed without spawning a process per commit.
//
// They differ in their last field alone (%s against %B) so that one parser
// reads both, and commitBodyFormat is character-for-character the format the
// single-call form used until #1564 — the second call IS the old command,
// restricted to the commits that need it.
const (
	commitSubjectFormat = "--pretty=format:%x01%H%x02%at%x02%s"
	commitBodyFormat    = "--pretty=format:%x01%H%x02%at%x02%B"
)

// CommitsInRange returns the commits reachable from toRef but not fromRef
// (fromRef empty walks toRef's entire history — for the oldest release
// tag, which has no predecessor) (#951).
//
// answered=false is the case DORA must not average over: a partial failure is
// worse than a total one, because a median lead time computed over the tags
// that happened to succeed is a biased number reported as Available:true.
//
// It makes ONE call for the range and a second only when the range holds a
// revert-shaped commit, which is #1564 and needs its trade stating. The single
// %B call this replaces wrote ~1.9 KB per commit (measured on this repo), so it
// reached gitMaxOutput at ~36k commits in one range — the oldest-tag case,
// where fromRef is empty and the range is the whole history — and #1553's
// raised ceiling could not help, because 30s is not reached until ~1M. Asking
// for %s instead drops that to ~80 bytes/commit, and the bodies the one
// consumer of them needs (dora.DetectReverts, past the subject line only for
// dora.HasRevertSubject) come from a `--no-walk` fetch over that subset.
//
// The issue proposed getting them from a second `--grep`-filtered walk of the
// same range instead, and that was MEASURED AND REJECTED. A `--grep` walk runs
// its regex over every commit message in the range, so it costs MORE than the
// %B walk it was meant to relieve, and worst in the ordinary case where nothing
// matches and the regex cannot short-circuit — the same shape #1553 measured
// for `--max-count`. On a 36k-commit synthetic with 1.9 KB messages
// (git 2.50.1 / Apple Git-155, darwin/arm64, packed, warm cache, best of 3):
//
//	current  %H %at %B, one call        902ms   70,659,428 bytes  (overflows)
//	issue    %H %at + grep ^revert     3313ms    2,000,000 + up   (3.7x slower)
//	this     %H %at %s + no-walk        831ms    2,893,807 + 708,665 bytes
//
// So the split shipped here is not a trade at all on that fixture: it is
// FASTER than what it replaces (the subject walk writes 24x less) and 20x
// smaller, which matters under #1563's aggregate because DORA's stages compete
// for one 60s budget and the range loop is the stage that starves the later
// ones. The second call is skipped entirely when nothing in the range is
// revert-shaped, and when it does run its cost is O(matching commits) — 72ms
// for 360 of them — rather than O(range).
func (a *Adapter) CommitsInRange(ctx context.Context, dir, fromRef, toRef string) ([]dora.CommitInfo, bool) {
	// toRef, unlike dir, is still guarded HERE: an empty one would become an
	// empty argv entry rather than no call at all. run() handles the dir case.
	if toRef == "" {
		return nil, true
	}
	rangeSpec := toRef
	if fromRef != "" {
		rangeSpec = fromRef + ".." + toRef
	}
	out, answered := a.run(ctx, historyCost, dir, "log", commitSubjectFormat, rangeSpec)
	if !answered {
		return nil, false
	}
	commits := parseCommitRecords(out)
	// %s is git's SUBJECT, which is not byte-identical to the first line of
	// %B — it skips leading blank lines and folds a multi-line first paragraph
	// onto one line. Both differences can only ADD a match here, never remove
	// one (a first line that already begins with "revert" has nothing to strip
	// and nothing to fold in front of it), so this selects a superset of the
	// commits DetectReverts will read past the subject of. A superset costs a
	// body nobody reads; a subset would cost a Change Failure Rate sample.
	// TestSubjectSelectsASupersetOfTheBodySubjects pins the direction against
	// real git.
	var needBody []int
	for i := range commits {
		if dora.HasRevertSubject(commits[i].Body) {
			needBody = append(needBody, i)
		}
	}
	if len(needBody) == 0 {
		return commits, true
	}
	return a.fillBodies(ctx, dir, commits, needBody)
}

// fillBodies replaces the subject in commits[i].Body with the commit's full
// message, for each i in needBody, via one `log --no-walk` over those
// revisions alone.
//
// It fails CLOSED in both of its two ways to come up short — git not answering,
// and git answering without a commit that was asked for. The second is the one
// worth spelling out: a revert-shaped commit left carrying only its subject
// does not blank anything, it silently becomes an `unresolved` count in
// DetectReverts instead of a Change Failure Rate sample, which makes the
// number read BETTER than reality. That is the single direction this adapter's
// doc calls worse than a blank chart (see TagContaining), so "I asked for N and
// got N-1" is a non-answer rather than a partial one.
func (a *Adapter) fillBodies(ctx context.Context, dir string, commits []dora.CommitInfo, needBody []int) ([]dora.CommitInfo, bool) {
	var revs bytes.Buffer
	revs.Grow(len(needBody) * 41)
	for _, i := range needBody {
		revs.WriteString(commits[i].Hash)
		revs.WriteByte('\n')
	}
	// historyCost, not fixedCost: what this reads is a subset of the range's
	// commit MESSAGES, so its cost is bounded by the history rather than
	// independent of it — the line the two profiles are drawn on. The short
	// ceiling would make a legitimately revert-heavy range a non-answer.
	out, answered := a.runWithInput(ctx, historyCost, dir, &revs, "log", "--no-walk", commitBodyFormat, "--stdin")
	if !answered {
		return nil, false
	}
	bodies := make(map[string]string, len(needBody))
	for _, c := range parseCommitRecords(out) {
		bodies[c.Hash] = c.Body
	}
	for _, i := range needBody {
		body, ok := bodies[commits[i].Hash]
		if !ok {
			return nil, false
		}
		commits[i].Body = body
	}
	return commits, true
}

// parseCommitRecords reads the \x01/\x02-delimited output of either format
// above. The third field is whatever that format put there — a subject or a
// full body — so this deliberately does not name it.
func parseCommitRecords(out []byte) []dora.CommitInfo {
	var commits []dora.CommitInfo
	for _, record := range bytes.Split(out, []byte{0x01}) {
		if len(record) == 0 {
			continue
		}
		parts := bytes.SplitN(record, []byte{0x02}, 3)
		if len(parts) != 3 {
			continue
		}
		epoch, err := strconv.ParseInt(string(parts[1]), 10, 64)
		if err != nil {
			continue
		}
		commits = append(commits, dora.CommitInfo{Hash: string(parts[0]), AuthorEpoch: epoch, Body: string(parts[2])})
	}
	return commits
}

// TagContaining returns the earliest release tag (by creation date) that
// contains hash (#951). Used to resolve which release shipped the original
// commit a revert commit targets.
//
// An empty tag with answered=true means git ran and no release contains it —
// the commit was never released, dir is not a repo, or the object name does
// not resolve (measured: exit 129). answered=false means git could not be run,
// and treating that as "never released" DROPS the revert from the failure
// list, which makes Change Failure Rate read BETTER than reality — the one
// path in this adapter where the collapse flatters the number (#1543).
func (a *Adapter) TagContaining(ctx context.Context, dir, hash string) (string, bool) {
	// hash, unlike dir, is still guarded HERE — an empty one would become an
	// empty argv entry. run() handles the dir case.
	if hash == "" {
		return "", true
	}
	out, answered := a.run(ctx, fixedCost, dir, "tag", "--contains", hash, "--sort=creatordate")
	if !answered {
		return "", false
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if releaseTagPattern.MatchString(line) {
			return line, true
		}
	}
	return "", true
}
