// Package hookyaml implements comment-preserving read-modify-write for ONE
// narrow YAML edit: installing, upgrading and removing a single
// marker-delimited region of hook entries nested under one top-level block
// key. It is hookjson's and hooktoml's sibling for YAML (issue #1722), not a
// general YAML merge engine.
//
// Hermes Agent's shell hooks are declared as a `hooks:` block in the user's
// `~/.hermes/config.yaml` — the same file that carries their model, provider
// credentials-by-reference, terminal sandbox policy and every other setting,
// with the comments the shipped `cli-config.yaml.example` teaches them to
// keep. core/go.mod carries no YAML dependency and none is added here: a
// read-modify-marshal through a generic encoder would reformat that entire
// document to install three lines, which is precisely the failure hookjson
// was extracted to stop (`json.MarshalIndent` over a bare map sorting a
// user's keys and HTML-escaping their `&&`).
//
// # The one invariant the scanner rests on
//
// Everything below follows from a single property of a LOADABLE YAML file
// whose root is a block mapping:
//
//	a non-blank line starting at column 0 is a key, a comment, a
//	document marker, or an entry of a block sequence that is the value of
//	the key above it — it can never be the continuation of a scalar.
//
// YAML requires the continuation lines of a multi-line flow scalar, and the
// content lines of a block scalar, to be indented MORE than the node they
// belong to. At the root that node sits at indent 0, so every continuation is
// at indent >= 1. A `hooks:` at column 0 is therefore always the real key and
// never text inside somebody's description string. The same argument one
// level down is what lets the block's own event keys be found by indent.
//
// The fourth shape is the "compact" block sequence: a key with no inline value
// whose `- ` entries sit at the key's own column. It is valid YAML and the one
// hermes' own config writer emits (`toolsets:` then `- hermes-cli`), so
// refusing it refused every stock hermes config (#2123). An entry's own
// content and continuation lines are indented past its `- `, so they stay at
// indent >= 1 and the argument above holds unchanged.
//
// The scanner asserts that invariant rather than assuming it: a column-0 line
// that is none of those four shapes means the file is not the document this
// package models, and the whole document is REFUSED. Refusing is the only
// safe fallback here, exactly as in hooktoml — there is no lossy-but-correct
// encoder to fall back to, and an install that corrupts a user's config is
// far worse than an install that does not happen. A refusal surfaces as
// #1362's "granted but NOT applied, because …" naming the file and the line.
//
// # What is modelled and what is refused
//
// Modelled: a root block mapping; the target key absent, present-and-empty, or
// present with a block mapping of event keys; our own region present, absent,
// or stale; comments and blank lines anywhere.
//
// Refused, each with the line number: a tab in a line's indentation; a `---`
// or `...` document marker (multi-document files); the target key appearing
// twice at the root; a column-0 `- ` entry with no value-less key above it
// (a root sequence, or one following a scalar); the target key carrying an inline value of any kind (a
// flow mapping `hooks: {}`, a flow sequence, a scalar, an anchor `&x`, an
// alias `*x`, or a block-scalar indicator `|`/`>`); the target block being a
// SEQUENCE rather than a mapping; and an anchor, alias or merge key (`<<:`)
// among the block's own keys. Every one of those is a shape whose correct
// edit is not obvious, and guessing at one is how a config gets corrupted.
//
// # Why a marker-delimited region rather than per-entry merging
//
// A region we own outright makes "is this ours" a substring test and makes
// uninstall a byte-range deletion, which is what keeps the property test
// tractable. The cost is that a user who already declares one of the SAME
// event keys we install cannot be merged with — YAML mappings cannot carry a
// duplicate key, and `yaml.safe_load` resolves a duplicate silently to the
// last one, so writing ours beside theirs would DELETE their hook with no
// error anywhere. That collision is detected and refused by name instead.
//
// The region has TWO placements, and the distinction is what makes uninstall
// exact rather than approximately right:
//
//   - When the target key already exists, the region goes INSIDE it and the
//     key line is the user's. Uninstall removes the region and leaves the key,
//     even when the block is then empty — it was empty before too.
//   - When the key does NOT exist, the region is written at the top level and
//     the key line goes INSIDE it. Uninstall then removes the key along with
//     everything else, because irrlicht is what put it there.
//
// The first draft had one placement and a "delete the key if the block is now
// empty" rule, which deleted a `hooks:` a user had written themselves. The
// property test in property_test.go found that on its second iteration, which
// is the whole argument for having one.
//
// # The two normalizations an install can leave behind
//
// Both are semantically neutral to any YAML reader, both are permanent (an
// uninstall does not undo them), and between them they are the ONLY changes
// outside the region that any operation here makes. They are listed because
// "install then uninstall returns the original bytes" is otherwise the claim,
// and a claim with unstated exceptions is worse than a smaller one.
//
//  1. `<key>: {}` — the spelling an agent's own defaults may carry for
//     "nothing configured" — cannot hold a nested mapping, so installing into
//     it rewrites that line to `<key>:` and puts the region inside. The
//     trailing comment rides along, including its column, and so does the
//     line's own terminator — except at end-of-file with no terminator at
//     all, where one is supplied, because the region goes immediately after.
//  2. A file that does not end in a newline gains one, because the region is
//     appended after it and the alternative is fusing the last key onto the
//     BEGIN marker.
package hookyaml

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"sort"

	"irrlicht/core/pkg/atomicfile"
)

// markerPrefix leads both region markers. It is a YAML comment, so a config
// carrying one still loads in any YAML parser, and it is the token Inspect
// matches on to decide whether an install is already present.
const markerPrefix = "# irrlicht-managed"

// BeginMarker and EndMarker delimit the region this package owns inside the
// target block, for a given owner token.
//
// The owner token is in both markers rather than only the first: an
// unterminated region and a region belonging to a different owner must not
// look the same, and the END line is what bounds the byte range a rewrite
// replaces.
func BeginMarker(owner string) string {
	return markerPrefix + " BEGIN (" + owner + ") — do not edit; `irrlichd --uninstall-hooks` removes this block"
}

// EndMarker closes the region BeginMarker opens.
func EndMarker(owner string) string {
	return markerPrefix + " END (" + owner + ")"
}

// Entry is one hook definition installed under one event key. Exactly one
// entry per event is modelled, which is all any adapter here installs.
type Entry struct {
	// Event is the agent's own wire name for the lifecycle event, used
	// verbatim as the mapping key.
	Event string
	// Command is the shell command line the agent will run. Rendered as a
	// YAML double-quoted scalar, so it may contain quotes and backslashes.
	Command string
	// TimeoutSeconds bounds the agent's wait. Omitted when zero.
	TimeoutSeconds int
}

// Config describes one install: which file, which top-level key, who owns the
// region, and what goes in it.
type Config struct {
	// Path is the absolute path of the YAML file to edit.
	Path string
	// BlockKey is the top-level mapping key the region is nested under.
	BlockKey string
	// Owner is the token embedded in the region markers.
	Owner string
	// Entries are the hook definitions to install, in order.
	Entries []Entry
	// Sentinel is a substring that appears in every entry this owner writes
	// and in nothing a user would write — a beacon command's
	// `hook-post <adapter> `, for instance.
	//
	// It exists because the markers are COMMENTS, and an agent that rewrites
	// its own config from a parsed structure deletes every comment in it while
	// keeping the data. Hermes' `save_config` does exactly that
	// (`atomic_yaml_write` over a dict) on `hermes config set`, on the setup
	// wizard, and on a dashboard save. After one of those the entries are
	// still there and still firing, but the region that identifies them is
	// gone — so without this, EnsureInstalled would report the surviving
	// entries as a user's own colliding hooks forever, and Uninstall would
	// find nothing to remove and leave them in the user's config with no way
	// to take them out. Empty disables the recovery.
	Sentinel string
	// WriteFile persists the new bytes. Injected so the caller owns atomicity
	// and permissions; atomicfile.WriteFile is the default implementation.
	WriteFile func(path string, data []byte) error
}

// UnsafeConstructError reports a document this package refuses to edit,
// naming the file and the 1-based line so #1362's surfacing points the user
// at something they can act on.
type UnsafeConstructError struct {
	Path    string
	Line    int
	Message string
}

func (e *UnsafeConstructError) Error() string {
	return fmt.Sprintf("hookyaml: %s:%d: %s", e.Path, e.Line, e.Message)
}

// CollisionError reports that the target block already declares an event key
// the region would define. Separate from UnsafeConstructError because the
// document is perfectly well-formed — the conflict is semantic, and the fix
// is the user's to make.
type CollisionError struct {
	Path  string
	Line  int
	Event string
}

func (e *CollisionError) Error() string {
	return fmt.Sprintf("hookyaml: %s:%d: %q is already declared in the %s block by something irrlicht did not write; "+
		"refusing to install, because a YAML mapping cannot hold the key twice and the duplicate would silently replace it",
		e.Path, e.Line, e.Event, e.Event)
}

// EnsureInstalled writes cfg's region into the file, creating the block or the
// file if needed. Reports whether anything changed.
func EnsureInstalled(cfg Config) (bool, error) {
	src, err := readAllowingMissing(cfg.Path)
	if err != nil {
		return false, err
	}
	next, changed, err := install(cfg, src)
	if err != nil || !changed {
		return false, err
	}
	return true, cfg.write(next)
}

// Uninstall removes cfg's region, and the block itself when nothing else is
// left in it. Reports whether anything changed. A file we never wrote to, or
// that no longer exists, is left alone.
func Uninstall(cfg Config) (bool, error) {
	src, err := readAllowingMissing(cfg.Path)
	if err != nil {
		return false, err
	}
	if len(src) == 0 {
		return false, nil
	}
	next, changed, err := uninstall(cfg, src)
	if err != nil || !changed {
		return false, err
	}
	return true, cfg.write(next)
}

// Inspect reports whether a region for this owner is present, and whether it
// is byte-identical to what EnsureInstalled would write now.
//
// A document this package refuses is reported as an error rather than as
// "absent": those two have to stay distinguishable, or a config the installer
// cannot touch would be re-reported forever as a missing install.
func Inspect(cfg Config) (present, canonical bool, err error) {
	src, err := readAllowingMissing(cfg.Path)
	if err != nil {
		return false, false, err
	}
	doc, err := scan(cfg, src)
	if err != nil {
		return false, false, err
	}
	if doc.region == nil {
		// Orphaned entries are PRESENT (they are firing) but not canonical:
		// reporting them Missing would make #1372's verifier repair by
		// re-installing, which is the right action, while reporting them
		// absent would leave `--uninstall-hooks` with nothing to find.
		return len(doc.strays) > 0, false, nil
	}
	if len(doc.strays) > 0 {
		return true, false, nil
	}
	want, err := doc.wantRegion(cfg)
	if err != nil {
		return true, false, err
	}
	return true, bytes.Equal(src[doc.region.start:doc.region.end], want), nil
}

func (c Config) write(data []byte) error {
	if c.WriteFile != nil {
		return c.WriteFile(c.Path, data)
	}
	return atomicfile.WriteFile(c.Path, data)
}

func readAllowingMissing(path string) ([]byte, error) {
	src, err := os.ReadFile(path) // #nosec G304 -- path is the adapter's own resolved config location
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return src, nil
}

// ---------------------------------------------------------------------------
// install / uninstall over the scanned document
// ---------------------------------------------------------------------------

// install is the three-way decision, one branch per placement. Each branch is
// its own function because the three differ in what they render, where they
// splice and what they may rewrite, and reading them interleaved is how the
// end-of-file case below hid.
func install(cfg Config, src []byte) ([]byte, bool, error) {
	doc, err := scan(cfg, src)
	if err != nil {
		return nil, false, err
	}

	// Recover first: entries of ours the agent's own config rewrite orphaned
	// are removed, and everything below then runs against a document with no
	// trace of a previous install. Doing it as a separate pass with a re-scan,
	// rather than folding the deletions into the edit below, keeps every byte
	// offset in `doc` valid for exactly one operation.
	if len(doc.strays) > 0 {
		src = deleteRanges(src, doc.strays)
		doc, err = scan(cfg, src)
		if err != nil {
			return nil, false, err
		}
		if len(doc.strays) > 0 {
			return nil, false, fmt.Errorf("hookyaml: %s still carries an entry marked %q after removing the ones found; refusing to write rather than loop",
				cfg.Path, cfg.Sentinel)
		}
		out, _, err := installInto(cfg, src, doc)
		// changed is true regardless: the strays came out.
		return out, true, err
	}
	return installInto(cfg, src, doc)
}

// installInto is install with recovery already done.
func installInto(cfg Config, src []byte, doc *document) ([]byte, bool, error) {
	if doc.region != nil {
		out, changed, err := rewriteRegion(cfg, src, doc)
		if !changed && err == nil {
			return src, false, nil
		}
		return out, changed, err
	}
	if err := doc.checkCollisions(cfg); err != nil {
		return nil, false, err
	}
	if doc.blockKeyLine < 0 {
		return createBlock(cfg, src)
	}
	return insertIntoBlock(cfg, src, doc)
}

// rewriteRegion replaces an already-present region, in whichever placement it
// occupies. Reports no change when the bytes already match.
func rewriteRegion(cfg Config, src []byte, doc *document) ([]byte, bool, error) {
	region, err := doc.wantRegion(cfg)
	if err != nil {
		return nil, false, err
	}
	if bytes.Equal(src[doc.region.start:doc.region.end], region) {
		return nil, false, nil
	}
	return splice(src, doc.region.start, doc.region.end, region), true, nil
}

// createBlock appends the owned region — markers, block key and entries — at
// the end of the document. The key goes INSIDE the region because irrlicht is
// what put it there, so uninstall takes it away again.
func createBlock(cfg Config, src []byte) ([]byte, bool, error) {
	region, err := renderOwnedRegion(cfg)
	if err != nil {
		return nil, false, err
	}
	var out bytes.Buffer
	out.Write(src)
	if len(src) > 0 && !bytes.HasSuffix(src, []byte("\n")) {
		out.WriteString("\n")
	}
	out.Write(region)
	return out.Bytes(), true, nil
}

// insertIntoBlock puts the region inside a block the USER owns, directly after
// the key line.
func insertIntoBlock(cfg Config, src []byte, doc *document) ([]byte, bool, error) {
	region, err := renderRegion(cfg, doc.blockIndent())
	if err != nil {
		return nil, false, err
	}
	line := doc.lines[doc.blockKeyLine]

	if doc.blockInlineEmpty {
		// `<key>: {}` becomes `<key>:` followed by the region — the one line
		// outside the region any operation here rewrites. See the package doc.
		replacement := []byte(cfg.BlockKey + ":" + doc.blockKeyComment + lineEndingOr(line.ending))
		out := splice(src, line.start, line.end, replacement)
		at := line.start + len(replacement)
		return splice(out, at, at, region), true, nil
	}

	// The key line has to be TERMINATED before the region goes after it. When
	// the block key is the file's last line and the file has no final newline,
	// splicing the region straight in fuses the BEGIN marker onto the key line
	// as a trailing comment — which still parses, so nothing complains, but
	// the marker is no longer a line and uninstall can never find the region
	// again. The property test's "block is the last top-level key" axis found
	// this the first run it produced that position.
	if line.ending == "" {
		region = append([]byte("\n"), region...)
	}
	return splice(src, line.end, line.end, region), true, nil
}

// wantRegion renders the bytes an already-present region should hold, in
// whichever of the two placements it currently occupies. A region does not
// migrate between placements: which one it is in records who owns the block
// key, and rewriting that would either orphan a user's key or leave ours
// behind.
func (d *document) wantRegion(cfg Config) ([]byte, error) {
	if d.regionOwnsBlock {
		return renderOwnedRegion(cfg)
	}
	return renderRegion(cfg, d.blockIndent())
}

func uninstall(cfg Config, src []byte) ([]byte, bool, error) {
	doc, err := scan(cfg, src)
	if err != nil {
		return nil, false, err
	}
	// Both the region and any orphaned entries come out. The block key is
	// inside the region exactly when this install created it, so there is no
	// "should the key go too?" question left to get wrong.
	ranges := append([]byteRange(nil), doc.strays...)
	if doc.region != nil {
		ranges = append(ranges, *doc.region)
	}
	if len(ranges) == 0 {
		return nil, false, nil
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].start < ranges[j].start })
	return deleteRanges(src, ranges), true, nil
}

// lineEndingOr returns the line's own terminator, or "\n" for a final line
// that had none — a rewritten key line must always be terminated, because the
// region goes immediately after it.
func lineEndingOr(ending string) string {
	if ending == "" {
		return "\n"
	}
	return ending
}

func splice(src []byte, start, end int, insert []byte) []byte {
	out := make([]byte, 0, len(src)-(end-start)+len(insert))
	out = append(out, src[:start]...)
	out = append(out, insert...)
	return append(out, src[end:]...)
}
