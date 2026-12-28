package hookjson

// Lossless read-modify-write for hand-maintained JSON(C) settings files
// (issue #1371).
//
// The problem the jsonc*.go files solve is that the merge logic in hookjson.go works on
// a generic map[string]interface{} — which is the right shape for the merge,
// and the wrong shape for a file the user edits by hand. A map has no comments,
// no key order and no formatting, so re-serializing one with
// json.MarshalIndent destroys all three at once:
//
//   - key order becomes alphabetical, silently reshuffling a file the user
//     organized deliberately;
//   - `<`, `>` and `&` are HTML-escaped into their six-character \u00xx
//     escapes, so a perfectly ordinary `npm run build && npm run list-tools`
//     comes back with each ampersand replaced by a backslash-u-0026 — which
//     ~/.claude/settings.json gets today, since the statusline command this
//     package also writes ends in `>/dev/null 2>&1`;
//   - comments do not survive, and in fact did not survive the *read* either:
//     encoding/json rejects them outright, so an install into a commented
//     config failed and merged nothing.
//
// The first two bite the files this package writes today —
// ~/.claude/settings.json and ~/.codex/hooks.json, both strict JSON. The third
// is why the work happened now: it is a prerequisite for installing hooks into
// gemini-cli's ~/.gemini/settings.json (#1355 Phase D), which is JSONC by
// design — the CLI reads it through stripJsonComments and writes it back
// through the comment-json package specifically to keep comments. No caller
// reads that file yet; this package is being made ready for the one that will.
//
// The strategy is to never re-serialize what we did not change. Writing works
// on byte ranges of the original file: the wanted document is structurally
// compared against the original, and only the ranges that actually differ are
// replaced. Everything else — every comment, every blank line, the user's key
// order, their indentation, and their unescaped `&&` — is passed through as the
// original bytes, because it literally is the original bytes.
//
// Three pieces make that possible:
//
//   - blankComments overwrites each comment with spaces *in place*, and records
//     which bytes were comment. The blanked text is valid JSON that
//     encoding/json can parse, and because blanking preserves length, every byte
//     offset in it still indexes the original. That is what lets a parser which
//     has never heard of comments hand back offsets usable against a file full
//     of them.
//   - parseSpans records, for every value in the document, the byte range it
//     occupies. It uses encoding/json's own Decoder token stream rather than a
//     hand-written JSON parser, so the only bespoke lexing here is the blanker.
//   - the splicer (jsonc_splicer.go, jsonc_diff.go) diffs
//     wanted-against-original and emits byte edits.
//
// Because that last part is hand-rolled arithmetic over a file the user cares
// about, the result is verified before it is returned: the spliced bytes are
// re-decoded and compared against the document they are supposed to represent,
// and any mismatch falls back to a whole-document encode. That trades the
// user's comments for their data, which is the right way round — an
// unparseable ~/.claude/settings.json breaks the agent and every subsequent
// install, and the error is currently swallowed on the way out (#1362).
//
// Deliberately NOT changed here: what happens on genuinely malformed input.
// A file that is not valid JSON once its comments are blanked still errors, and
// is never overwritten — see ReadSettings. Issue #1362 is making that error
// visible to the user rather than swallowed; it is correct behavior, not a
// defect, and there are tests pinning it.

import (
	"bytes"
	"encoding/json"
	"errors"
	"sort"

	"irrlicht/core/pkg/jsonc"
)

// errNoSafeSplice means this document cannot be edited in place with confidence
// — an unexpected top-level shape, overlapping edits, or a spliced result that
// failed its own verification. The caller re-encodes the whole document
// instead, losing comments but never content.
var errNoSafeSplice = errors.New("hookjson: cannot splice safely")

// --- comment blanking ---
//
// The blanker itself now lives in core/pkg/jsonc, because core/pkg/tailer
// reads ~/.claude/settings.json too and the two readers have to agree on what
// a valid document is (#1391). Only the blanker moved; every span-parsing
// and splicing symbol stays in this package, where its only caller is.
//
// These two remain as package-local aliases so the nine call sites in this
// package and its tests read unchanged, and so this package keeps naming the
// operation in its own vocabulary.

// blankComments returns a copy of src with every JSONC comment overwritten by
// spaces.
func blankComments(src []byte) []byte { return jsonc.Blank(src) }

// blankCommentsMask also reports which bytes belonged to a comment. See
// jsonc.BlankMask for why length is preserved.
func blankCommentsMask(src []byte) ([]byte, []bool) { return jsonc.BlankMask(src) }

// --- span-recording parse ---

// jsonNode is one value in the document plus the byte range it occupies.
// Offsets index the blanked text, which by construction indexes the original.
type jsonNode struct {
	kind    byte // '{', '[', or 's' for any scalar
	start   int
	end     int
	members []jsonMember // kind '{', in document order
	elems   []*jsonNode  // kind '[', in document order
}

type jsonMember struct {
	key      string
	keyStart int // offset of the opening quote of the key
	value    *jsonNode
}

// parseSpans decodes blanked (valid JSON) recording every value's byte range.
func parseSpans(blanked []byte) (*jsonNode, error) {
	dec := json.NewDecoder(bytes.NewReader(blanked))
	dec.UseNumber()
	return parseNode(dec, blanked)
}

// tokenStart returns the offset of the next token, given the offset just past
// the previous one. Only whitespace and structural punctuation can sit between
// two tokens, and no value ever begins with those — so skipping them lands
// exactly on the token. Blanked comments are spaces here, so they skip too.
func tokenStart(src []byte, from int) int {
	for from < len(src) {
		switch src[from] {
		case ' ', '\t', '\r', '\n', ',', ':':
			from++
		default:
			return from
		}
	}
	return from
}

func parseNode(dec *json.Decoder, src []byte) (*jsonNode, error) {
	start := tokenStart(src, int(dec.InputOffset()))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}

	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		return &jsonNode{kind: 's', start: start, end: int(dec.InputOffset())}, nil
	}

	switch delim {
	case '{':
		return parseObject(dec, src, start)
	case '[':
		return parseArray(dec, src, start)
	}
	return nil, errNoSafeSplice
}

func parseObject(dec *json.Decoder, src []byte, start int) (*jsonNode, error) {
	n := &jsonNode{kind: '{', start: start}
	for dec.More() {
		keyStart := tokenStart(src, int(dec.InputOffset()))
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errNoSafeSplice
		}
		value, err := parseNode(dec, src)
		if err != nil {
			return nil, err
		}
		n.members = append(n.members, jsonMember{key: key, keyStart: keyStart, value: value})
	}
	if _, err := dec.Token(); err != nil { // the closing '}'
		return nil, err
	}
	n.end = int(dec.InputOffset())
	return n, nil
}

func parseArray(dec *json.Decoder, src []byte, start int) (*jsonNode, error) {
	n := &jsonNode{kind: '[', start: start}
	for dec.More() {
		elem, err := parseNode(dec, src)
		if err != nil {
			return nil, err
		}
		n.elems = append(n.elems, elem)
	}
	if _, err := dec.Token(); err != nil { // the closing ']'
		return nil, err
	}
	n.end = int(dec.InputOffset())
	return n, nil
}

// --- layout ---

// layout is the formatting of the file we are editing, so inserted text looks
// like the user wrote it rather than like a serializer emitted it.
type layout struct {
	newline string
	indent  string // one indentation unit
}

func detectLayout(orig, blanked []byte) layout {
	lay := layout{newline: "\n", indent: "  "}
	if bytes.Contains(orig, []byte("\r\n")) {
		lay.newline = "\r\n"
	}
	// The first line that is indented and carries content gives the unit: at
	// that point we are exactly one level deep. Comment lines are all-spaces in
	// the blanked text and skip themselves.
	for _, line := range bytes.Split(blanked, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		body := bytes.TrimLeft(line, " \t")
		if len(body) == 0 || len(body) == len(line) {
			continue
		}
		lay.indent = string(line[:len(line)-len(body)])
		break
	}
	return lay
}

func lineStart(src []byte, pos int) int {
	if i := bytes.LastIndexByte(src[:pos], '\n'); i >= 0 {
		return i + 1
	}
	return 0
}

// indentOfLine returns the whitespace a value is indented by, and false when
// the value does not start its own line (so there is no indent to copy).
func indentOfLine(src []byte, pos int) (string, bool) {
	ls := lineStart(src, pos)
	i := ls
	for i < pos && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	if i != pos {
		return "", false
	}
	return string(src[ls:pos]), true
}

// throughLineEnd extends pos past the rest of its line when only whitespace
// remains on it, so removing an item takes its line with it instead of leaving
// a blank one behind. Returns pos unchanged when something else is on the line.
func throughLineEnd(orig []byte, pos int) int {
	i := pos
	for i < len(orig) && (orig[i] == ' ' || orig[i] == '\t' || orig[i] == '\r') {
		i++
	}
	if i < len(orig) && orig[i] == '\n' {
		return i + 1
	}
	return pos
}

// --- edits ---

type edit struct {
	start, end int
	text       []byte
}

// applyEdits splices edits into orig. Insertions share a position with the edit
// they follow, so the sort must be stable to keep them in the order emitted.
// Overlapping edits mean the arithmetic that produced them is wrong; rather
// than silently dropping one and writing a plausible-looking file, it reports
// failure so the caller can fall back to a whole-document encode.
func applyEdits(orig []byte, edits []edit) ([]byte, bool) {
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].start < edits[j].start })
	var out bytes.Buffer
	prev := 0
	for _, e := range edits {
		if e.start < prev {
			return nil, false
		}
		out.Write(orig[prev:e.start])
		out.Write(e.text)
		prev = e.end
	}
	out.Write(orig[prev:])
	return out.Bytes(), true
}

// --- encoding ---

// encodeValue renders v the way this package writes JSON: indentation taken
// from the file, and no HTML escaping, so `&&` stays `&&`. prefix is the
// indentation of the line the value starts on; the first line carries none
// because it follows a `"key": `.
//
// Every byte of JSON this package emits goes through here, so
// SetEscapeHTML(false) — the one flag this whole change exists to set — is
// written in exactly one place. A second encoder configured somewhere else is
// how the escaping comes back.
func encodeValue(v interface{}, prefix string, lay layout) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent(prefix, lay.indent)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := bytes.TrimRight(buf.Bytes(), "\n")
	if lay.newline != "\n" {
		out = bytes.ReplaceAll(out, []byte("\n"), []byte(lay.newline))
	}
	return out, nil
}

// encodeDocument renders a whole settings document from scratch — the path
// taken when there is no original file to preserve, and the fallback when an
// in-place edit cannot be made safely. The two-space indent and trailing
// newline are the shape a hand-edited config expects, and are pinned by
// TestWriteSettings_ShapeAndDelegation.
func encodeDocument(settings map[string]interface{}) ([]byte, error) {
	out, err := encodeValue(settings, "", layout{newline: "\n", indent: "  "})
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
