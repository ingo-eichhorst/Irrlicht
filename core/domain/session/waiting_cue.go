// waiting_cue.go implements the heuristics behind IsWaitingForUserInput: is
// an agent that finished its turn actually blocked on the user? Two
// detectors are OR'd — a literal trailing question (ExtractQuestionSnippet)
// and an imperative or implicit cue like "let me know what you think"
// (ExtractWaitingCue) — for sessions where no user-blocking tool is open.
// See issue #381 for the cue coverage matrix this was built against.
package session

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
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

// The English waiting cues — imperative or implicit, non-question requests
// that should still register as a waiting turn. Bucketed from the coverage
// matrix in issue #381: A direct ask, B approval framing (split below into
// framings and grants), C action gates, D curated imperatives (multi-word to
// minimise FPs), E trailing soft asks. waitingCuePatterns concatenates the
// buckets; waitingCueVetoes names the two whose matches can be vetoed.
//
// The set favours recall: first-person intent statements that share an
// imperative shape ("Let me verify it's right.", "I'll check the logs.",
// "before I merged") may also match. That tradeoff is intentional per #381.
// A false positive is not transient, though: a finished turn that reads
// waiting stays waiting until the session's next turn (#2211; no ClassifyState
// rule moves a done turn out of waiting without new activity). So the vetoes
// take back the three shapes #2211 measured, and one of them gives up recall
// on purpose: an ask written only as bare-imperative list items ("Before I
// merge, please:\n- review the diff\n- confirm the migration ran") reads
// ready, because its lead-in sits outside the two-sentence tail.
var (
	// A. Direct ask (second-person verb)
	waitingCueDirectAsks = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:let me know|lmk|tell me|ping me|email me|reach out|holler|shout|hit me up)\b`),
		regexp.MustCompile(`(?i)\b(?:could|can|would|will) you\b`),
	}
	// B. Approval / review framings. Negation-vetoed (#2211): "Nothing needs
	// your input right now." says the opposite of a request.
	waitingCueApprovalFramings = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bawaiting\b`),
		regexp.MustCompile(`(?i)\b(?:waiting for|need|needs|require[ds]?) your\b`),
		regexp.MustCompile(`(?i)\bready for (?:your|review|feedback|approval|sign[- ]?off)\b`),
	}
	// B. Approval grants. Not negation-vetoed: "I won't merge without your
	// go-ahead." negates its own clause and is still a request.
	waitingCueApprovalGrants = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bgive me (?:the )?(?:go[- ]?ahead|green light|nod|ok|signal|word)\b`),
		regexp.MustCompile(`(?i)\byour (?:call|choice|move|turn|pick|shout)\b`),
		regexp.MustCompile(`(?i)\b(?:sign[- ]?off|green[- ]?light|go[- ]?ahead)\b`),
	}
	// C. Action gates
	waitingCueActionGates = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bbefore (?:I|we)\s+\w+\b`),
		regexp.MustCompile(`(?i)\bonce you(?:'ve| have)?\b`),
		regexp.MustCompile(`(?i)\bI'?ll wait\b`),
		regexp.MustCompile(`(?i)\bstop me if\b`),
	}
	// D. Curated imperatives — multi-word and verb+determiner shapes keep
	// the false-positive surface small ("test failures", "review of the
	// diff", "drop in coverage" don't fire because the determiner gate
	// fails). Bare verb forms only; gerunds ("Trying with caution.",
	// "Verifying locally.") aren't covered — rare in turn-enders.
	// Quote- and list-vetoed (#2211): an imperative inside a quoted example
	// prompt, or on a follow-up list line, is not addressed to the user now.
	waitingCueImperatives = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\btake a look\b`),
		regexp.MustCompile(`(?i)\b(?:sanity|double)[- ]check\b`),
		regexp.MustCompile(`(?i)\b(?:please|kindly)\s+\w+\b`),
		regexp.MustCompile(`(?i)\b(?:try|confirm|verify|check|review|approve|test|drop|paste|share|reply)\s+(?:the|that|this|it|whether|if)\b`),
		regexp.MustCompile(`(?i)^(?:try|confirm|verify|check|review|approve|test|drop|paste|share|reply)\s+(?:\w+ly|with)\b`),
	}
	// E. Trailing soft asks
	waitingCueSoftAsks = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bwdyt\b`),
		regexp.MustCompile(`(?i)\bthoughts\b[.?!]?\s*$`),
		regexp.MustCompile(`(?i)\b(?:any|any other) (?:feedback|thoughts|concerns|questions)\b`),
		regexp.MustCompile(`(?i)\bis (?:that|this) (?:right|correct|ok|okay|fine|good|what you wanted)\b`),
	}
)

// waitingCuePatterns is the English cue set, every bucket above.
var waitingCuePatterns = concatRegexps(
	waitingCueDirectAsks,
	waitingCueApprovalFramings, waitingCueApprovalGrants,
	waitingCueActionGates,
	waitingCueImperatives,
	waitingCueSoftAsks,
)

func concatRegexps(sets ...[]*regexp.Regexp) []*regexp.Regexp {
	var all []*regexp.Regexp
	for _, set := range sets {
		all = append(all, set...)
	}
	return all
}

// waitingCueExclusions veto an otherwise-matched cue when the sentence names
// an explicitly non-human wait target. "its"/"their"/"it" as the object of
// wait/waiting unambiguously refer to something already named elsewhere in
// the text (an agent, a job, a process) — never to the user being addressed
// directly, unlike "for you"/"for your". Scoped narrowly to "wait(ing)
// for/on <pronoun>" so it can't accidentally veto an unrelated cue earlier
// in the same sentence. See #897: "I'll wait for its completion
// notification" must not register as waiting on the user.
var waitingCueExclusions = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bwait(?:ing)?\s+(?:for|on)\s+(?:its|their|it)\b`),
}

func isSelfReferentialWait(s string) bool {
	for _, re := range waitingCueExclusions {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// cueVeto reports whether every match re has in c asks nothing of the user
// (#2211). A veto covers its own pattern only: ExtractWaitingCue goes on to
// try the next pattern against the same sentence.
type cueVeto func(re *regexp.Regexp, c cueSentence) bool

// waitingCueVetoes maps each vetoable English pattern to its veto. Patterns
// absent from the map have none.
var waitingCueVetoes = func() map[*regexp.Regexp]cueVeto {
	vetoes := make(map[*regexp.Regexp]cueVeto)
	for _, re := range waitingCueApprovalFramings {
		vetoes[re] = negatedInItsClause
	}
	for _, re := range waitingCueImperatives {
		vetoes[re] = imperativeNotAddressed
	}
	return vetoes
}()

// cueNegation is a negating subject (nothing, no, none, neither) or a
// negated auxiliary (not, n't, never, cannot; "no longer" via "no").
var cueNegation = regexp.MustCompile(`(?i)\b(?:nothing|no|none|neither|not|never|cannot)\b|n['’]t\b`)

// clauseBoundary ends a clause for the negation veto: , ; : — – ( or a
// coordinating (and, but, so) or subordinating conjunction. The
// subordinators keep a negation on the main verb from vetoing an ask in a
// dependent clause: "I can't push because I need your approval."
var clauseBoundary = regexp.MustCompile(`[,;:—–(]|\b(?i:and|but|so|because|since|until|unless|although|though|while|if|when)\b`)

// negatedInItsClause vetoes an approval framing whose every occurrence is
// negated inside its own clause — "Nothing needs your input right now."
// A negation in an earlier clause does not reach it: "I can't proceed and
// need your decision" still fires.
func negatedInItsClause(re *regexp.Regexp, c cueSentence) bool {
	for _, loc := range re.FindAllStringIndex(c.stripped, -1) {
		if !cueNegation.MatchString(clauseBefore(c.stripped, loc[0])) {
			return false
		}
	}
	return true
}

// clauseBefore returns the text between the last clause boundary before
// s[at] and at.
func clauseBefore(s string, at int) string {
	prefix := s[:at]
	if b := clauseBoundary.FindAllStringIndex(prefix, -1); len(b) > 0 {
		return prefix[b[len(b)-1][1]:]
	}
	return prefix
}

// imperativeNotAddressed vetoes a curated imperative on a markdown list
// line — a trailing list holds follow-ups, a test plan or a playbook — and
// one that occurs only inside quoted text, such as an example prompt.
// Other buckets still count in both places: `Reply "go ahead" and I'll
// merge.` fires on the grant.
func imperativeNotAddressed(re *regexp.Regexp, c cueSentence) bool {
	return c.listItem || !re.MatchString(c.unquoted)
}

// ExtractWaitingCue returns the trailing sentence that carries an imperative
// or implicit waiting cue, or "" when none is present. Unlike
// ExtractQuestionSnippet it does not require a literal '?'; it matches the
// last 1–2 non-empty sentences against allWaitingCuePatterns, minus the
// matches waitingCueVetoes rejects. Restricting the scan to the tail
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

// carriesWaitingCue reports whether some pattern matches c and its veto,
// if it has one, lets the match stand.
func carriesWaitingCue(c cueSentence) bool {
	for _, re := range allWaitingCuePatterns {
		if !re.MatchString(c.stripped) {
			continue
		}
		if veto := waitingCueVetoes[re]; veto != nil && veto(re, c) {
			continue
		}
		return true
	}
	return false
}

// cueSentence is one tail sentence as ExtractWaitingCue judges it.
type cueSentence struct {
	text     string // the sentence, whitespace-trimmed; what is returned
	stripped string // text without its markdown wrapper; what is matched
	unquoted string // stripped, with interior quoted spans blanked (#2211)
	listItem bool   // its source line is a markdown list item (#2211)
}

// listItemLine matches a markdown list line: -, * or + bullets and N. or
// N) items. The marker must be followed by whitespace, so a bold
// "**Confirm the migration ran.**" is not a list line.
var listItemLine = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s`)

// tailCueSentences returns up to n trailing non-empty sentences of text, in
// their original order. It splits each source line on its own, which yields
// the same trimmed sentences splitSentences(text) does, because
// sentenceBoundaryAfter ends a sentence at every '\n'
// (TestTailCueSentences_SameSentencesAsSplitSentences pins it). Working per
// line is what tells a sentence its line: splitSentences cuts "1. " into a
// sentence of its own and the wrapper strip removes a "* " bullet, so the
// sentence alone cannot say it sits in a list item.
func tailCueSentences(text string, n int) []cueSentence {
	lines := strings.Split(text, "\n")
	out := make([]cueSentence, 0, n)
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		out = appendLineTail(out, lines[i], n)
	}
	slices.Reverse(out)
	return out
}

// appendLineTail appends line's non-empty sentences to out, newest first,
// until out holds n.
func appendLineTail(out []cueSentence, line string, n int) []cueSentence {
	sentences := splitSentences(line)
	masked, spans := maskQuotedSpans(line)
	listItem := listItemLine.MatchString(line)
	// splitSentences returns consecutive substrings that cover line, so a
	// sentence's offset is the sum of the lengths before it.
	end := len(line)
	for i := len(sentences) - 1; i >= 0 && len(out) < n; i-- {
		start := end - len(sentences[i])
		if text := strings.TrimSpace(line[start:end]); text != "" {
			unquoted := masked[start:end]
			if quoteWrapsSentence(line, spans, start, end) {
				unquoted = line[start:end]
			}
			out = append(out, cueSentence{
				text:     text,
				stripped: stripCueWrapper(text),
				unquoted: stripCueWrapper(strings.TrimSpace(unquoted)),
				listItem: listItem,
			})
		}
		end = start
	}
	return out
}

func stripCueWrapper(s string) string {
	return strings.TrimLeft(strings.TrimRight(s, trailingMarkdownNoise), markdownWrapper)
}

// quotedSpan pairs a double-quoted ("…", “…”) or backtick span. Single
// quotes are not paired: they collide with apostrophes (I'll, you've).
var quotedSpan = regexp.MustCompile("\"[^\"]*\"|“[^”]*”|`[^`]*`")

// maskQuotedSpans returns line with the interior of every quoted span
// blanked to spaces, and the spans. The delimiters stay and every byte
// keeps its offset, so the sentences of line index the masked copy too.
// Spans are paired within one source line, never across the whole text:
// a scan window that starts mid-quote would otherwise flip the pairing.
// An unpaired delimiter masks nothing.
func maskQuotedSpans(line string) (string, [][]int) {
	spans := quotedSpan.FindAllStringIndex(line, -1)
	if spans == nil {
		return line, nil
	}
	b := []byte(line)
	for _, sp := range spans {
		_, open := utf8.DecodeRuneInString(line[sp[0]:])
		_, closing := utf8.DecodeLastRuneInString(line[:sp[1]])
		for i := sp[0] + open; i < sp[1]-closing; i++ {
			b[i] = ' '
		}
	}
	return string(b), spans
}

// quoteWrapsSentence reports whether one quoted span is the whole of
// line[start:end], give or take markdown wrappers and the terminator. That
// sentence is the quoted ask itself, so it is not masked.
func quoteWrapsSentence(line string, spans [][]int, start, end int) bool {
	for _, sp := range spans {
		if sp[0] < start || sp[1] > end {
			continue
		}
		before := strings.TrimLeft(line[start:sp[0]], " \t"+markdownWrapper)
		after := strings.Trim(line[sp[1]:end], ".!?…"+trailingMarkdownNoise)
		if before == "" && after == "" {
			return true
		}
	}
	return false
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
