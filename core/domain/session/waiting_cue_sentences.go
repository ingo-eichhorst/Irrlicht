package session

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// sentenceOffsets returns the [start, end) byte offsets of
// splitSentences(text). Its sentences are consecutive substrings that cover
// text (TestSplitSentences_CoversText pins it), so each offset is the sum of
// the lengths before it.
func sentenceOffsets(text string) [][2]int {
	var out [][2]int
	start := 0
	for _, s := range splitSentences(text) {
		out = append(out, [2]int{start, start + len(s)})
		start += len(s)
	}
	return out
}

func stripCueWrapper(s string) string {
	return strings.TrimLeft(strings.TrimRight(s, trailingMarkdownNoise), markdownWrapper)
}

// strippedBounds returns the [a, b) byte offsets in text of
// stripCueWrapper(strings.TrimSpace(text[start:end])), so the same offsets
// index any copy of text that keeps every byte's place, such as the one with
// code spans blanked.
func strippedBounds(text string, start, end int) (a, b int) {
	a = end - len(strings.TrimLeftFunc(text[start:end], unicode.IsSpace))
	t := strings.TrimRight(strings.TrimRightFunc(text[a:end], unicode.IsSpace), trailingMarkdownNoise)
	b = a + len(t)
	return b - len(strings.TrimLeft(t, markdownWrapper)), b
}

// sentenceEdges measures, once per sentence, where its leading markdown
// wrapper and whitespace end and where its trailing tail (terminator, ellipsis,
// markdown noise) starts. Trimming the text around each span instead cost a
// sentence's length per span, so a run of quote marks was quadratic.
type sentenceEdges struct {
	text      string
	sentences [][2]int
	measured  map[int][2]int // sentence index -> {wrapper end, tail start}
}

// spansWholeSentences reports whether the quoted span sp starts where a
// sentence starts and ends where a sentence ends, give or take markdown
// wrappers, whitespace and the terminator.
func (e sentenceEdges) spansWholeSentences(sp [2]int) bool {
	first, last := e.edges(sentenceAt(e.sentences, sp[0])), e.edges(sentenceAt(e.sentences, sp[1]-1))
	return sp[0] <= first[0] && sp[1] >= last[1]
}

// edges returns sentence k's {wrapper end, tail start}.
func (e sentenceEdges) edges(k int) [2]int {
	if m, ok := e.measured[k]; ok {
		return m
	}
	start, end := e.sentences[k][0], e.sentences[k][1]
	s := e.text[start:end]
	m := [2]int{end - len(strings.TrimLeft(s, " \t"+markdownWrapper)), start + len(strings.TrimRightFunc(s, isSentenceTail))}
	e.measured[k] = m
	return m
}

// isSentenceTail reports a rune that may follow a quote at the end of its
// sentence: a terminator splitSentences knows, an ellipsis, or markdown noise.
func isSentenceTail(r rune) bool {
	return isSentenceTerminatorRune(r) || r == '…' || strings.ContainsRune(trailingMarkdownNoise, r)
}

// sentenceAt returns the index of the sentence holding byte offset i of the
// text. sentences cover the text in order, so one always does, and a binary
// search finds it: maskInteriorQuotes asks once per quoted span, which a
// linear scan made quadratic in the text's length.
func sentenceAt(sentences [][2]int, i int) int {
	k := sort.Search(len(sentences), func(k int) bool { return i < sentences[k][1] })
	return min(k, len(sentences)-1)
}

// answerPrefixes flag a sentence as starting with an explanatory answer to a
// preceding question. Conservative on purpose — connectives that strongly
// imply "this sentence answers the previous question" rather than continuing
// the agent's status report. False negatives (rhetorical Qs we miss) are
// preferable to false positives that would re-break #236's mid-paragraph
// detection.
var answerPrefixes = []string{
	"because ", "because,", "because:",
	"since ", "since,",
}

// isRhetorical reports whether the question at sentences[qIdx] is answered
// by a subsequent sentence in the same paragraph — i.e. a Q&A pair like
// "Why do programmers prefer dark mode? Because light attracts bugs."
func isRhetorical(sentences []string, qIdx int) bool {
	for k := qIdx + 1; k < len(sentences); k++ {
		next := strings.TrimSpace(sentences[k])
		if next == "" {
			continue
		}
		return looksLikeAnswer(next)
	}
	return false
}

func looksLikeAnswer(s string) bool {
	s = strings.TrimLeft(s, markdownWrapper)
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	for _, p := range allAnswerPrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// questionTerminators are the runes that end a question sentence across
// scripts: ASCII `?`, full-width `？` (CJK), `؟` (Arabic), and `;`
// (Greek question mark — NOT the ASCII semicolon it visually resembles).
// See issue #933: question detection was ASCII-`?`-only, missing every
// non-Latin question mark.
const questionTerminators = "?？؟;"

// cjkSentenceTerminators additionally end a *sentence* (for splitSentences)
// without requiring a following whitespace/EOS — CJK text is typically
// written without spaces between sentences, unlike Latin/Arabic/Greek.
const cjkSentenceTerminators = "？！。"

func endsWithQuestionMark(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return strings.ContainsRune(questionTerminators, r)
}

func isCJKSentenceTerminator(r rune) bool {
	return strings.ContainsRune(cjkSentenceTerminators, r)
}

// isSentenceTerminatorRune reports whether r ends a sentence in any of the
// scripts splitSentences handles: ASCII `.`/`!`/`?`, Arabic `؟`, the Greek
// question mark, or a CJK terminator.
func isSentenceTerminatorRune(r rune) bool {
	return r == '.' || r == '!' || r == '?' || r == '؟' || r == ';' || isCJKSentenceTerminator(r)
}

// skipMarkdownWrapper advances j past any run of markdown-wrapper characters
// (e.g. the `**` in `?**`) starting at j, without crossing whitespace.
func skipMarkdownWrapper(text string, j int) int {
	for j < len(text) && strings.IndexByte(markdownWrapper, text[j]) >= 0 {
		j++
	}
	return j
}

// sentenceBoundaryAfter decodes the rune at i and reports where to resume
// scanning next, plus whether that position is a sentence boundary. next is
// always a valid resume point (whether or not boundary is true), so the
// caller never needs to re-decode. A position is a boundary when the rune
// is a newline, or a terminator (`.`/`!`/`?`/Arabic/Greek/CJK) that actually
// ends the sentence there — for Latin/Arabic/Greek terminators, only at
// end-of-string or before whitespace, so `e.g.` and URL fragments don't
// split; CJK terminators (`？！。`) always end the sentence, since CJK text
// is conventionally written without inter-sentence spaces.
func sentenceBoundaryAfter(text string, i int) (next int, boundary bool) {
	r, size := utf8.DecodeRuneInString(text[i:])
	if r == '\n' {
		return i + size, true
	}
	if !isSentenceTerminatorRune(r) {
		return i + size, false
	}
	j := skipMarkdownWrapper(text, i+size)
	if isCJKSentenceTerminator(r) || j == len(text) || isSentenceBreak(text[j]) {
		return j, true
	}
	return i + size, false
}

// splitSentences splits text on sentence terminators (`.`, `!`, `?`, and
// their CJK/Arabic/Greek counterparts) and newlines, via sentenceBoundaryAfter.
// Each returned sentence retains its terminator and any wrapper characters.
func splitSentences(text string) []string {
	var sentences []string
	start := 0
	for i := 0; i < len(text); {
		next, boundary := sentenceBoundaryAfter(text, i)
		if !boundary {
			i = next
			continue
		}
		sentences = append(sentences, text[start:next])
		start, i = next, next
	}
	if start < len(text) {
		sentences = append(sentences, text[start:])
	}
	return sentences
}

func isSentenceBreak(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}
