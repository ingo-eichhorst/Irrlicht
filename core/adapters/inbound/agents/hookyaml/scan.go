package hookyaml

import (
	"bytes"
	"fmt"
	"strings"
)

// ---------------------------------------------------------------------------
// scanning
// ---------------------------------------------------------------------------

type lineSpan struct {
	start, end int // byte offsets into src; end is past the trailing newline
	text       string
	// ending is the line's own terminator, "\n", "\r\n" or "" on a final
	// line without one. Carried rather than assumed because the ONE line an
	// install rewrites must be re-emitted with the terminator it had: a CRLF
	// document silently gaining one LF line is a diff in every editor and a
	// change this package promises not to make.
	ending  string
	indent  int
	blank   bool
	comment bool
}

type byteRange struct{ start, end int }

type document struct {
	lines []lineSpan

	// blockKeyLine is the index of the `<BlockKey>:` line, or -1.
	blockKeyLine int
	// blockKeys maps each event key declared at the block's own indent to its
	// line index. Empty when the block is absent or empty.
	blockKeys map[string]int
	// blockContentIndent is the indent the block's own keys sit at, or 0 when
	// the block has none yet.
	blockContentIndent int
	// region is the byte range of this owner's marker-delimited region,
	// or nil when absent.
	region *byteRange
	// regionOwnsBlock reports that the region encloses the block key line,
	// i.e. this install created the block. Uninstall then removes both.
	regionOwnsBlock bool
	// strays are entries OUTSIDE the region that carry Config.Sentinel — this
	// owner's own entries, left behind after the agent rewrote its config from
	// a parsed structure and dropped the marker comments. See Config.Sentinel.
	strays []byteRange
	// blockInlineEmpty records `<BlockKey>: {}` — a block that exists and is
	// empty, written in flow style. Installing replaces the key line.
	blockInlineEmpty bool
	// blockKeyComment is the trailing `# …` comment on the block key's own
	// line, preserved across the flow-to-block rewrite above.
	blockKeyComment string
}

// emptyFlowMapping is the only inline value a target key may carry.
const emptyFlowMapping = "{}"

// defaultBlockIndent is the indent used for a block that has no content to
// copy an indent from. Two spaces is what hermes' own shipped example uses.
const defaultBlockIndent = 2

func (d *document) blockIndent() int {
	if d.blockContentIndent > 0 {
		return d.blockContentIndent
	}
	return defaultBlockIndent
}

// checkCollisions refuses an event key the USER declares. A key that is one of
// ours orphaned by the agent's own config rewrite is not a collision — install
// removes it first (see Config.Sentinel), and scan has already emptied
// blockKeys of those.
func (d *document) checkCollisions(cfg Config) error {
	for _, e := range cfg.Entries {
		if line, ok := d.blockKeys[e.Event]; ok {
			return &CollisionError{Path: cfg.Path, Line: line + 1, Event: e.Event}
		}
	}
	return nil
}

func scan(cfg Config, src []byte) (*document, error) {
	doc := &document{blockKeyLine: -1, blockKeys: map[string]int{}}
	doc.lines = splitLines(src)

	if err := doc.findBlockKey(cfg); err != nil {
		return nil, err
	}
	if doc.blockKeyLine < 0 {
		return doc, nil
	}
	if doc.regionOwnsBlock {
		// Everything under the key is inside the region this install wrote, so
		// there are no user keys to collide with and no second region to find.
		return doc, nil
	}
	if err := doc.readBlock(cfg, src); err != nil {
		return nil, err
	}
	return doc, nil
}

func splitLines(src []byte) []lineSpan {
	var out []lineSpan
	for i := 0; i < len(src); {
		j := bytes.IndexByte(src[i:], '\n')
		end := len(src)
		if j >= 0 {
			end = i + j + 1
		}
		raw := string(src[i:end])
		text := strings.TrimRight(raw, "\r\n")
		trimmed := strings.TrimLeft(text, " ")
		out = append(out, lineSpan{
			start:   i,
			end:     end,
			text:    text,
			ending:  raw[len(text):],
			indent:  len(text) - len(trimmed),
			blank:   strings.TrimSpace(text) == "",
			comment: strings.HasPrefix(trimmed, "#"),
		})
		i = end
	}
	return out
}

// findBlockKey locates the top-level BlockKey and, on the way, asserts the
// column-0 invariant this package rests on.
func (d *document) findBlockKey(cfg Config) error {
	w := topLevelWalk{doc: d, cfg: cfg, ownedStart: -1, ownedStartLine: -1}
	for i, l := range d.lines {
		if err := refuseTabIndent(cfg, i, l); err != nil {
			return err
		}
		handled, err := w.marker(i, l)
		if err != nil {
			return err
		}
		if handled || l.blank || l.comment || l.indent > 0 {
			continue
		}
		if err := w.key(i, l); err != nil {
			return err
		}
	}
	return w.finish()
}

// topLevelWalk carries findBlockKey's cross-line state: whether a top-level
// irrlicht region is currently open. Split out because the marker half and the
// key half are two independent grammars over the same line stream, and reading
// them interleaved is what let the region-placement bug hide.
type topLevelWalk struct {
	doc                        *document
	cfg                        Config
	ownedStart, ownedStartLine int
	// seqKey is the key the column-0 sequence entries that follow belong to
	// (#2123): the last top-level key, if it has no inline value. Empty when
	// a column-0 `- ` line here could not be part of a valid document.
	seqKey string
}

// marker handles a column-0 region marker, reporting whether the line was one.
func (w *topLevelWalk) marker(i int, l lineSpan) (bool, error) {
	if l.indent != 0 || !l.comment {
		return false, nil
	}
	switch strings.TrimSpace(l.text) {
	case BeginMarker(w.cfg.Owner):
		if w.ownedStart >= 0 {
			return true, w.refuse(i, "a second irrlicht-managed BEGIN marker before the first was closed")
		}
		w.ownedStart, w.ownedStartLine = l.start, i
		return true, nil
	case EndMarker(w.cfg.Owner):
		if w.ownedStart < 0 {
			return true, w.refuse(i, "an irrlicht-managed END marker with no BEGIN before it")
		}
		if !w.doc.regionOwnsBlock {
			return true, w.refuse(i, fmt.Sprintf(
				"a top-level irrlicht-managed region that does not contain a %q key — irrlicht only writes one at that level to carry the key it created",
				w.cfg.BlockKey))
		}
		w.doc.region = &byteRange{start: w.ownedStart, end: l.end}
		w.ownedStart = -1
		return true, nil
	}
	return false, nil
}

// key handles a column-0 non-comment line: it must be the target key, another
// key, or a shape this package refuses.
func (w *topLevelWalk) key(i int, l lineSpan) error {
	if isDocumentMarker(l.text) {
		return w.refuse(i, "a YAML document marker — this package models a single-document file and will not guess which document to edit")
	}
	if handled, err := w.compactSequenceEntry(i, l); handled {
		return err
	}
	key, rest, ok := splitKey(l.text)
	if !ok {
		return w.refuse(i, "a line at column 0 that is not a key, a comment, a document marker or an entry of the sequence under the key above it — the file is not a plain block mapping and will not be edited")
	}
	w.noteSequenceOwner(key, rest)
	if key != w.cfg.BlockKey {
		return nil
	}
	if w.doc.blockKeyLine >= 0 {
		return w.refuse(i, fmt.Sprintf(
			"a second top-level %q key — a duplicate mapping key resolves silently to one of the two, so which one to edit is not knowable",
			w.cfg.BlockKey))
	}
	if err := w.inlineValue(i, rest); err != nil {
		return err
	}
	w.doc.blockKeyLine = i
	w.doc.regionOwnsBlock = w.ownedStart >= 0
	return nil
}

// inlineValue classifies whatever follows the target key on its own line.
func (w *topLevelWalk) inlineValue(i int, rest string) error {
	switch v := strings.TrimSpace(stripComment(rest)); v {
	case "":
		return nil
	case emptyFlowMapping:
		// The one inline value that is modelled, because it is the spelling
		// the agent's OWN default config carries for "no hooks configured".
		// Installing rewrites the line to a block mapping.
		w.doc.blockInlineEmpty = true
		w.doc.blockKeyComment = trailingComment(rest)
		return nil
	default:
		return w.refuse(i, fmt.Sprintf(
			"%q carries the inline value %q; only a block mapping (or the empty %s) is modelled",
			w.cfg.BlockKey, v, emptyFlowMapping))
	}
}

// finish reports a region left open at end of document.
func (w *topLevelWalk) finish() error {
	if w.ownedStart < 0 {
		return nil
	}
	return w.refuse(w.ownedStartLine,
		"a top-level irrlicht-managed BEGIN marker with no matching END — the region's extent is unknown, so rewriting it could delete a user's own configuration")
}

func (w *topLevelWalk) refuse(i int, message string) error {
	return &UnsafeConstructError{Path: w.cfg.Path, Line: i + 1, Message: message}
}

func refuseTabIndent(cfg Config, i int, l lineSpan) error {
	if strings.HasPrefix(strings.TrimLeft(l.text, " "), "\t") {
		return &UnsafeConstructError{Path: cfg.Path, Line: i + 1,
			Message: "a tab in the line's indentation — YAML forbids it, so this file does not load and will not be edited"}
	}
	return nil
}

// compactSequenceEntry handles a column-0 `- ` line that belongs to the
// previous key's compact block sequence (#2123), reporting whether the line
// was one. Under the target key it is refused — the block must be a mapping.
// A `- ` line with no value-less key above it is NOT handled here; it falls
// through to splitKey and is refused as "not a key".
func (w *topLevelWalk) compactSequenceEntry(i int, l lineSpan) (bool, error) {
	if w.seqKey == "" || !isSequenceEntry(l.text) {
		return false, nil
	}
	if w.seqKey == w.cfg.BlockKey {
		return true, w.refuse(i, fmt.Sprintf("the %s block is a sequence, not a mapping of event names", w.cfg.BlockKey))
	}
	return true, nil
}

// noteSequenceOwner records which top-level key the column-0 `- ` lines that
// follow may belong to: key, when it carries no inline value; none otherwise.
func (w *topLevelWalk) noteSequenceOwner(key, rest string) {
	w.seqKey = ""
	if strings.TrimSpace(stripComment(rest)) == "" {
		w.seqKey = key
	}
}

// isSequenceEntry reports a block-sequence entry indicator: `-` followed by a
// space or the end of the line. `-x` is a plain scalar, not an entry.
func isSequenceEntry(text string) bool {
	return text == "-" || strings.HasPrefix(text, "- ")
}

func isDocumentMarker(text string) bool {
	t := strings.TrimRight(text, " ")
	return t == "---" || t == "..." || strings.HasPrefix(t, "--- ") || strings.HasPrefix(t, "... ")
}

// splitKey splits "key: rest" into its parts.
//
// A QUOTED key is recognized as a key but reported under its quoted spelling,
// which can never equal a plain BlockKey or event name. That is deliberate:
// it terminates a block and is skipped as a non-match, rather than refusing a
// whole config for a construct that is legal and that this package simply has
// no reason to touch. Anything else is reported as "not a key", which routes
// it to the refusal rather than to a silent mis-edit.
func splitKey(text string) (key, rest string, ok bool) {
	if text != "" && (text[0] == '"' || text[0] == '\'') {
		if i := strings.LastIndex(text, ":"); i > 0 {
			return text[:i], text[i+1:], true
		}
		return "", "", false
	}
	i := strings.IndexByte(text, ':')
	if i < 0 {
		return "", "", false
	}
	key = text[:i]
	if !isPlainKey(key) {
		return "", "", false
	}
	rest = text[i+1:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		// `key:value` is a plain scalar in YAML, not a mapping key.
		return "", "", false
	}
	return key, rest, true
}

// trailingComment returns the `# …` comment at the end of a key's inline
// value, including ALL of the whitespace that separates it from the value.
//
// All of it, not just the one space YAML requires, because the comment is the
// user's and its column is usually deliberate — several keys aligned in a
// group lose their alignment if a rewrite normalizes one of them.
func trailingComment(rest string) string {
	i := strings.Index(rest, " #")
	if i < 0 {
		return ""
	}
	for i > 0 && rest[i-1] == ' ' {
		i--
	}
	return rest[i:]
}

// stripComment removes a trailing `#` comment from a key's inline value.
//
// It stops at the first `#` that follows whitespace, which is YAML's own rule
// for a plain scalar. A `#` inside a quoted value is left alone by requiring
// the preceding space, which is enough for the only use here: deciding
// whether a key has an inline value at all.
func stripComment(rest string) string {
	if strings.HasPrefix(strings.TrimLeft(rest, " "), "#") {
		return ""
	}
	if i := strings.Index(rest, " #"); i >= 0 {
		return rest[:i]
	}
	return rest
}
