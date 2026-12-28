package session

import (
	"slices"
	"unicode"
	"unicode/utf8"
)

// maskInteriorQuotes returns text with the interior of every quoted span
// that opens or closes inside a sentence blanked to spaces. The delimiters
// stay and every byte keeps its offset, so sentences index the result too.
// A span made of whole sentences is the quoted text itself and stays:
// `Done. "Check the logs. Confirm the fix."` still asks.
func maskInteriorQuotes(text string, sentences [][2]int) string {
	edges := sentenceEdges{text: text, sentences: sentences, measured: map[int][2]int{}}
	spans := slices.DeleteFunc(quotedSpans(text), edges.spansWholeSentences)
	return blankInteriors(text, spans)
}

// quotedSpans returns the [start, end) byte spans of text's quoted text:
// “…”, "…" and `…`. Spans pair within one source line, so a quote left open
// on an earlier line cannot swallow a later one. Code spans pair first and
// are literal: a quote inside one ("Use `"` as the delimiter") opens nothing.
// Single quotes are never paired: they collide with apostrophes (I'll,
// you've).
func quotedSpans(text string) [][2]int {
	spans := symmetricQuotedSpans(text, '`')
	prose := blankInteriors(text, spans)
	spans = append(spans, curlyQuotedSpans(prose)...)
	return append(spans, symmetricQuotedSpans(prose, '"')...)
}

// blankInteriors returns text with the bytes inside each span, delimiters
// excluded, replaced by spaces; every byte keeps its offset. Spans are taken
// in order of their start, and one ending inside a span already blanked is
// skipped: it lies inside that span, and no two spans share a delimiter byte,
// so its interior is blank already. That keeps nested quotes linear rather
// than quadratic; TestMaskInteriorQuotes_MatchesPerSpanReference checks the
// result against blanking every span.
func blankInteriors(text string, spans [][2]int) string {
	if len(spans) == 0 {
		return text
	}
	spans = slices.Clone(spans)
	slices.SortFunc(spans, func(x, y [2]int) int { return x[0] - y[0] })
	b := []byte(text)
	reach := 0
	for _, sp := range spans {
		if sp[1] <= reach {
			continue
		}
		reach = sp[1]
		_, open := utf8.DecodeRuneInString(text[sp[0]:])
		_, closing := utf8.DecodeLastRuneInString(text[:sp[1]])
		for i := sp[0] + open; i < sp[1]-closing; i++ {
			b[i] = ' '
		}
	}
	return string(b)
}

// Both pairing scanners below keep a stack of open quotes per line. A closer
// pairs with the innermost open quote and the outer one stays open, so a
// prompt that nests quotes ("a prompt like "review the "auth" diff"") is
// masked whole, while a quote still open at the end of its line pairs with
// nothing ("Updated the "Save button. Please check the "Settings" page."
// masks only "Settings"). The cost: a stray opener does pair with a later
// closing-shaped quote on its line, an inch mark included, and masks what
// lies between ("Renamed the "Save button. Please check the "Settings" page
// and the 12" panel." reads ready).

// curlyQuotedSpans pairs “ with ”: the two marks differ, so they pair by
// direction.
func curlyQuotedSpans(text string) [][2]int {
	var spans [][2]int
	var open []int
	for i, r := range text {
		switch {
		case r == '\n':
			open = open[:0]
		case r == '“':
			open = append(open, i)
		case r == '”' && len(open) > 0:
			spans = append(spans, [2]int{open[len(open)-1], i + len("”")})
			open = open[:len(open)-1]
		}
	}
	return spans
}

// symmetricQuotedSpans pairs a delimiter that opens and closes alike. An
// occurrence is opening-shaped when it does not follow a letter or digit and
// is not followed by whitespace.
//   - With no quote open, an opening-shaped occurrence opens one and any
//     other is skipped, so an inch mark ("The 12" panel") or the tail of a
//     quote the scan window cut ("…its preset." Now…) cannot shift the pairs
//     after it.
//   - With a quote open, the next occurrence closes it, unless it is
//     opening-shaped and follows whitespace: that one opens a nested quote.
func symmetricQuotedSpans(text string, delim byte) [][2]int {
	var spans [][2]int
	var open []int
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			open = open[:0]
		}
		if text[i] != delim {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[i+1:])
		opening := !isWordRune(before) && !unicode.IsSpace(after)
		switch {
		case opening && (len(open) == 0 || unicode.IsSpace(before)):
			open = append(open, i)
		case len(open) > 0:
			spans = append(spans, [2]int{open[len(open)-1], i + 1})
			open = open[:len(open)-1]
		}
	}
	return spans
}

// isWordRune reports a letter or digit; utf8.RuneError (no rune, at either
// end of the text) is neither.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
