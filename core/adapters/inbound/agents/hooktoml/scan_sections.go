package hooktoml

import "bytes"

// --- section scanning (used by the array-of-tables operations) ---

// section is one top-level element of a TOML document: the preamble (kind 0,
// everything before the first header), a [table] header block (kind 1), or
// an [[array-of-tables]] header block (kind 2). start is the byte offset of
// the header's own line (0 for the preamble); end is the offset of the next
// header's line, or len(src) — so every byte of the document belongs to
// exactly one section, header line included, up to (not including) the next
// header.
type section struct {
	kind       byte
	name       string
	start, end int
}

// scannedLine is one line of a pre-classified document — the first pass
// scanSections runs before it decides section boundaries.
type scannedLine struct {
	start         int
	isHeader      bool
	headerKind    byte
	headerName    string
	isCommentOnly bool // the whole line (leading whitespace aside) is a '#' comment
	// continuation is true when this line is INSIDE a multi-line array
	// opened on an earlier line. Such a line is deliberately classified as
	// nothing at all: a `[[x]]`-shaped or `#`-shaped element of an array is
	// an element, not a header and not a standalone comment, and treating it
	// as either is how a scanner that merely stopped refusing multi-line
	// arrays would start CORRUPTING them.
	continuation bool
}

// tripleQuoteAt reports the byte offset of the first triple-quote in src, or
// -1. Checked document-wide because scanLine's single-line model cannot see
// one at all: three isolated double quotes in a row look, one line at a time,
// like an empty string followed by an opening quote.
func tripleQuoteAt(src []byte) int {
	basic := bytes.Index(src, []byte(`"""`))
	literal := bytes.Index(src, []byte(`'''`))
	switch {
	case basic < 0:
		return literal
	case literal < 0:
		return basic
	case basic < literal:
		return basic
	default:
		return literal
	}
}

// lineNumberAt returns the 1-based line number of byte offset off in src.
func lineNumberAt(src []byte, off int) int {
	if off < 0 || off > len(src) {
		return 0
	}
	return 1 + bytes.Count(src[:off], []byte("\n"))
}

// lineEndFrom returns the offset of the '\n' ending the line that starts at pos,
// or len(src) when no '\n' follows.
func lineEndFrom(src []byte, pos int) int {
	if n := bytes.IndexByte(src[pos:], '\n'); n >= 0 {
		return pos + n
	}
	return len(src)
}

// openArray is the state both scanners carry across the lines of a document:
// whether they are inside a multi-line array.
type openArray struct {
	// depth is the number of brackets open after the lines seen so far, 0
	// outside every array.
	depth int
	// openedAt is the line the currently-open array started on, so an array
	// that is never closed is reported at its OPENING line rather than at end
	// of file: the opener is the line a user has to go and look at, and in a
	// 392-line config the two are nowhere near each other.
	openedAt int
}

// addLine takes in the net bracket count of line lineNo.
func (a *openArray) addLine(lineNo, brackets int) {
	if a.depth == 0 && brackets > 0 {
		a.openedAt = lineNo
	}
	a.depth += brackets
}

// classify records what a line at bracket depth ZERO is: a header, a comment of
// its own, or neither. raw is the whole line, stripped the same line without
// its comment.
func (li *scannedLine) classify(raw, stripped []byte) {
	if kind, name, ok := headerOf(bytes.TrimSpace(stripped)); ok {
		li.isHeader, li.headerKind, li.headerName = true, kind, name
		return
	}
	rawTrimmed := bytes.TrimSpace(raw)
	li.isCommentOnly = len(rawTrimmed) > 0 && rawTrimmed[0] == '#'
}

// scanDocument splits src into scannedLines, carrying ONE integer of state
// across lines — the open-bracket depth — so a multi-line array reads as a
// single logical line rather than as a refusal (issue #1753). Everything it
// still cannot model makes it refuse the whole document, now naming the file
// and the line: a triple-quoted string, a quote left open at end of line, a
// brace left open at end of line (a multi-line inline table, which TOML 1.0
// does not permit), a stray `]` that drives the depth negative, and an array
// still open at end of file.
//
// path is used only to build that error; it is never opened here.
func scanDocument(path string, src []byte) ([]scannedLine, error) {
	if off := tripleQuoteAt(src); off >= 0 {
		return nil, unsafeAt(path, lineNumberAt(src, off), "a multi-line (triple-quoted) string")
	}
	var lines []scannedLine
	pos, lineNo := 0, 0
	var array openArray
	for pos <= len(src) {
		end := lineEndFrom(src, pos)
		lineNo++
		raw := src[pos:end]
		sc := scanLine(raw)
		if err := refusalFor(path, lineNo, sc, array.depth+sc.brackets); err != nil {
			return nil, err
		}

		li := scannedLine{start: pos, continuation: array.depth > 0}
		if array.depth == 0 {
			li.classify(raw, sc.stripped)
		}
		lines = append(lines, li)

		array.addLine(lineNo, sc.brackets)
		if end >= len(src) {
			break
		}
		pos = end + 1
	}
	if array.depth != 0 {
		return nil, unsafeAt(path, array.openedAt, "an array that is never closed")
	}
	return lines, nil
}

// scanSections splits src into sections. A header's section START is walked
// backward over any contiguous, unbroken run of comment-only lines
// immediately preceding it — so a standalone comment directly above a
// [[hooks]] or [table] header travels WITH that header's section rather
// than with whatever came before, the same way hookjson's trailerEnd keeps
// a TRAILING comment attached to the value before it, on the other side of
// the value. Without this, uninstalling (or rewriting) a sentinel-bearing
// block whose install had annotated it with an explanatory comment left
// that comment behind as an orphan — caught by
// TestEnsureAndUninstall_PropertyRandomMutations, which is why every
// generated sentinel block in that test carries one.
func scanSections(path string, src []byte) ([]section, error) {
	lines, err := scanDocument(path, src)
	if err != nil {
		return nil, err
	}

	headerTrueStart := make([]int, len(lines))
	for idx, li := range lines {
		if !li.isHeader {
			continue
		}
		start := li.start
		for j := idx - 1; j >= 0 && lines[j].isCommentOnly; j-- {
			start = lines[j].start
		}
		headerTrueStart[idx] = start
	}

	var sections []section
	cur := section{kind: 0, start: 0}
	for idx, li := range lines {
		if li.isHeader {
			cur.end = headerTrueStart[idx]
			sections = append(sections, cur)
			cur = section{kind: li.headerKind, name: li.headerName, start: headerTrueStart[idx]}
		}
	}
	cur.end = len(src)
	sections = append(sections, cur)
	return sections, nil
}

// firstHeaderOffset returns the byte offset of the first table or
// array-of-tables header line in src, or len(src) if there is none —
// the only place a NEW top-level scalar may be inserted, since TOML
// requires every bare key/value pair to precede all table sections.
func firstHeaderOffset(path string, src []byte) (int, error) {
	sections, err := scanSections(path, src)
	if err != nil {
		return 0, err
	}
	if len(sections) > 1 {
		return sections[1].start, nil
	}
	return len(src), nil
}
