// waiting_cue*.go implement the heuristics behind IsWaitingForUserInput: is
// an agent that finished its turn actually blocked on the user? Two
// detectors are OR'd — a literal trailing question (ExtractQuestionSnippet)
// and an imperative or implicit cue like "let me know what you think"
// (ExtractWaitingCue) — for sessions where no user-blocking tool is open.
// See issue #381 for the cue coverage matrix this was built against. The
// English phrase tables and their vetoes are in waiting_cue_phrases.go, quoted
// spans in waiting_cue_quotes.go, sentence splitting in
// waiting_cue_sentences.go.
package session

import (
	"regexp"
	"slices"
	"strings"
)

// ProseIndicatesWaiting reports whether an assistant message carries a trailing
// question or an imperative waiting cue — the OR of the two detectors below,
// and the single place that rule lives (issue #1179). Before it was extracted
// the same OR had been written out four times: IsWaitingForUserInput's tail
// scan, both adapters' Stop-hook handlers, and both adapters' transcript
// parsers.
//
// A caller that HAS the turn's full final message should pass a bounded tail
// window of it (tailer.WaitingScanWindow), not the whole turn — ExtractWaitingCue
// over-fires on very long text — and not the display-truncated LastAssistantText,
// which hides a cue sitting before the trailing 200 runes (issue #1150). That is
// what both adapters' parsers and Stop-hook handlers do. IsWaitingForUserInput
// below passes LastAssistantText deliberately: it is the fallback for passes that
// never populated PendingWaitingCue, where the truncated text is all there is.
//
// The windowing stays at the call site rather than moving in here because
// core/pkg/tailer, which owns the window, deliberately does not import this
// package (see userblocking_contract_test.go).
func ProseIndicatesWaiting(text string) bool {
	if text == "" {
		return false
	}
	return ExtractQuestionSnippet(text) != "" || ExtractWaitingCue(text) != ""
}

// trailingMarkdownNoise are characters that commonly appear AFTER a
// question mark when models wrap questions in markdown or punctuation.
// e.g. `**Question?**` (bold), `*Question?*` (italic), `_Question?_`,
// `~~Question?~~`, “ `Question?` “ (inline code), `"Question?"`
// (quoted), `(yes/no?)` (parenthetical), `[link?]` (bracketed), and
// trailing whitespace.
const trailingMarkdownNoise = "*_~`\"')] \t\n\r"

// markdownWrapper is the subset of trailingMarkdownNoise excluding whitespace —
// characters that wrap a sentence terminator like `?**` or `?]` without
// breaking the sentence.
const markdownWrapper = "*_~`\"')]"

// IsWaitingForUserInput returns true when the agent finished its turn and the
// last assistant message either ends in a literal question or carries an
// imperative cue (e.g. "let me know if it's right before I commit",
// "verify locally and reply with …") — both indicate the agent is gated on
// the user even though no user-blocking tool is open.
//
// The prose rule itself is ProseIndicatesWaiting above — ExtractQuestionSnippet
// OR ExtractWaitingCue. See issue #381 for the cue coverage matrix it was built
// against.
func (m *SessionMetrics) IsWaitingForUserInput() bool {
	if m == nil {
		return false
	}
	// An explicit agent-authored irrlicht-question marker is the most
	// trustworthy "blocked on the user" signal — more so than the prose
	// heuristics below, which only see the tail-truncated LastAssistantText and
	// miss a question that sits earlier in a long final message (issue #1138).
	// It is set (in the tailer→domain conversion) only from the deliberate
	// marker, never from the LastAssistantText fallback, so it can't false-fire
	// on an ordinary turn.
	if m.PendingQuestionMarker {
		return true
	}
	// PendingWaitingCue is the prose analogue: the adapter parser ran these same
	// detectors against the FULL assistant text (issue #1150), so an imperative
	// cue or literal question sitting before the trailing 200 runes is caught
	// even though the tail-only scans below cannot see it. The tail scans remain
	// for adapters/passes that don't populate it (the flag stays false then).
	if m.PendingWaitingCue {
		return true
	}
	if m.LastTextAsks != nil { // numbers-only: the text is gone, its verdict is not
		return *m.LastTextAsks
	}
	return ProseIndicatesWaiting(m.LastAssistantText)
}

// ExtractQuestionSnippet returns the first non-rhetorical question sentence
// found in text, or an empty string when none is present. It preserves any
// trailing markdown wrappers (e.g. `**Question?**`) so the rendered snippet
// still reads naturally. URL fragments and other non-sentence `?` occurrences
// are skipped because the question mark must be followed by whitespace,
// end-of-string, or markdown wrappers leading to either.
//
// First-question-wins is preferred over last-question because agents typically
// lead with the actual question and follow with examples or status notes; a
// bullet list of options ending in `?` would otherwise hijack the snippet.
//
// Rhetorical questions — Q&A pairs like "Why do programmers prefer dark mode?
// Because light attracts bugs." — are skipped: the agent isn't actually
// waiting on the user. Detection is heuristic (the next sentence starts with
// an answer marker like "Because"); false negatives are preferred over
// false positives in mid-paragraph waiting detection.
func ExtractQuestionSnippet(text string) string {
	if text == "" {
		return ""
	}
	text = foldCombiningDiacritics(text)
	sentences := splitSentences(text)
	for i, s := range sentences {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		stripped := strings.TrimRight(trimmed, trailingMarkdownNoise)
		if stripped == "" {
			continue
		}
		if !endsWithQuestionMark(stripped) {
			continue
		}
		if isRhetorical(sentences, i) {
			continue
		}
		return trimmed
	}
	return ""
}

// ExtractWaitingCue returns the trailing sentence that carries an imperative
// or implicit waiting cue, or "" when none is present. Unlike
// ExtractQuestionSnippet it does not require a literal '?'; it matches the
// last 1–2 non-empty sentences against allWaitingCueBuckets, minus the
// matches a bucket's veto rejects. Restricting the scan to the tail
// prevents earlier paragraph content (status notes, code snippets) from
// triggering a spurious waiting verdict.
func ExtractWaitingCue(text string) string {
	if text == "" {
		return ""
	}
	text = foldCombiningDiacritics(text)
	// Walk the tail newest-first so when both the last and second-to-last
	// sentence match a cue, the more recent (and usually more natural for
	// display) sentence is returned.
	tail := tailCueSentences(text, 2)
	for i := len(tail) - 1; i >= 0; i-- {
		c := tail[i]
		if c.stripped == "" || isSelfReferentialWait(c.stripped) {
			continue
		}
		if carriesWaitingCue(c) {
			return c.text
		}
	}
	return ""
}

// carriesWaitingCue reports whether some pattern matches c and its bucket's
// veto, if it has one, lets the match stand.
func carriesWaitingCue(c cueSentence) bool {
	for _, b := range allWaitingCueBuckets {
		for _, re := range b.patterns {
			if re.MatchString(c.stripped) && b.lets(re, c) {
				return true
			}
		}
	}
	return false
}

// lets reports whether b's veto, if it has one, lets re's match in c stand.
func (b cueBucket) lets(re *regexp.Regexp, c cueSentence) bool {
	return b.veto == nil || !b.veto(re, c)
}

// cueSentence is one tail sentence as ExtractWaitingCue judges it.
type cueSentence struct {
	text     string // the sentence, whitespace-trimmed; what is returned
	stripped string // text without its markdown wrapper; what is matched
	prose    string // stripped, byte for byte, with code-span interiors blanked (#2211)
	unquoted string // stripped, with interior quoted spans blanked (#2211)
	listItem bool   // its source line is a markdown list item (#2211)
}

// listItemLine matches a markdown list line: -, * or + bullets and N. or
// N) items. The marker must be followed by a space or tab, so a bold
// "**Confirm the migration ran.**" is not a list line.
var listItemLine = regexp.MustCompile(`^[ \t]*(?:[-*+]|\d+[.)])[ \t]`)

// tailCueSentences returns the last n non-empty sentences of
// splitSentences(text), in order, each with what the vetoes need from its
// source line. splitSentences cuts "1. " into a sentence of its own and the
// wrapper strip removes a "* " bullet, so only the line can say a sentence
// sits in a list item.
func tailCueSentences(text string, n int) []cueSentence {
	sentences := sentenceOffsets(text)
	prose := blankInteriors(text, symmetricQuotedSpans(text, '`'))
	unquoted := maskInteriorQuotes(text, sentences)
	out := make([]cueSentence, 0, n)
	for i := len(sentences) - 1; i >= 0 && len(out) < n; i-- {
		start, end := sentences[i][0], sentences[i][1]
		sentence := strings.TrimSpace(text[start:end])
		if sentence == "" {
			continue
		}
		lineStart := strings.LastIndexByte(text[:start], '\n') + 1
		a, b := strippedBounds(text, start, end)
		out = append(out, cueSentence{
			text:     sentence,
			stripped: text[a:b],
			prose:    prose[a:b],
			unquoted: stripCueWrapper(strings.TrimSpace(unquoted[start:end])),
			listItem: listItemLine.MatchString(text[lineStart:]),
		})
	}
	slices.Reverse(out)
	return out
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
