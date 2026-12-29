package hooktoml

import "bytes"

// --- line-level scanning primitives ---

// lineScan is what one physical line tells the scanner. brackets and braces
// are net counts OUTSIDE strings and comments; unterminated means a quote was
// still open when the line ended, which in TOML can only be a multi-line
// string this package does not model.
type lineScan struct {
	stripped     []byte
	unterminated bool
	brackets     int
	braces       int
}

// scanLine scans one line (no embedded '\n'), respecting single-line basic
// ("...") and literal ('...') strings, and reports the comment-stripped
// content plus the three facts scanDocument carries across lines.
//
// Bracket and brace counts are reported SEPARATELY and are not symmetric in
// how callers treat them: a bracket run that stays open is a multi-line
// array, which #1753 taught this package to model, while an open brace is a
// multi-line inline table, which it does not — TOML 1.0 does not permit one,
// so a document containing it is malformed or written to a dialect this
// scanner has never seen, and either way is the last place to start guessing.
func scanLine(line []byte) lineScan {
	sc := lineScan{stripped: line}
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"', '\'':
			end := closingQuote(line, i)
			if end < 0 {
				sc.unterminated = true
				return sc
			}
			i = end
		case '#':
			sc.stripped = line[:i]
			return sc
		case '[':
			sc.brackets++
		case ']':
			sc.brackets--
		case '{':
			sc.braces++
		case '}':
			sc.braces--
		}
	}
	return sc
}

// closingQuote returns the index of the quote that ends the string opened by
// the quote at line[open], or -1 when the line ends first. A backslash escapes
// the character after it in a basic string and is ordinary text in a literal
// one.
func closingQuote(line []byte, open int) int {
	quote := line[open]
	for i := open + 1; i < len(line); i++ {
		switch {
		case quote == '"' && line[i] == '\\':
			i++ // skip the escaped character too
		case line[i] == quote:
			return i
		}
	}
	return -1
}

// stripComment returns line's comment-stripped content — scanLine's first
// result, for the two readers (scalarValue, FieldValue) that want the text of
// a fragment and nothing else.
func stripComment(line []byte) []byte { return scanLine(line).stripped }

// refusalFor reports the refusal one scanned line earns, or nil. depthAfter is
// the bracket depth this line leaves behind.
//
// Shared by BOTH scanners in this package — scanDocument (scan_sections.go)
// and topLevelKeyLine (scalar.go) — because they must agree on exactly which
// documents are refusable and are reached through different public entry points,
// so a drift between them would show up as one operation succeeding while its
// sibling refuses the same file,
// with nothing anywhere comparing the two. TestScannerRefusals_Corpus drives
// every row through both, which is the assertion this function makes cheap to
// keep true.
func refusalFor(path string, lineNo int, sc lineScan, depthAfter int) error {
	switch {
	case sc.unterminated:
		return unsafeAt(path, lineNo, "an unterminated quote")
	case sc.braces != 0:
		return unsafeAt(path, lineNo, "an inline table spanning more than one line")
	case depthAfter < 0:
		return unsafeAt(path, lineNo, "an unbalanced ']'")
	}
	return nil
}

// headerOf classifies a comment-stripped, trimmed line as a [[array]] or
// [table] header. Callers must only ask it about a line at bracket depth
// ZERO — inside a multi-line array a header-shaped line is an ELEMENT.
func headerOf(trimmed []byte) (kind byte, name string, ok bool) {
	switch {
	case isArrayHeaderLine(trimmed):
		return 2, string(bytes.TrimSpace(trimmed[2 : len(trimmed)-2])), true
	case isTableHeaderLine(trimmed):
		return 1, string(bytes.TrimSpace(trimmed[1 : len(trimmed)-1])), true
	}
	return 0, "", false
}

func isArrayHeaderLine(t []byte) bool {
	return len(t) >= 4 && bytes.HasPrefix(t, []byte("[[")) && bytes.HasSuffix(t, []byte("]]"))
}

func isTableHeaderLine(t []byte) bool {
	return len(t) >= 2 && bytes.HasPrefix(t, []byte("[")) && !bytes.HasPrefix(t, []byte("[[")) &&
		bytes.HasSuffix(t, []byte("]")) && !bytes.HasSuffix(t, []byte("]]"))
}
