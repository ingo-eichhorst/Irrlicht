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
	"sort"
	"strings"
	"unicode"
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
// minimise FPs), E trailing soft asks. waitingCueBuckets pairs each bucket
// with the veto its matches answer to (#2211).
//
// The set favours recall: first-person intent statements that share an
// imperative shape ("Let me verify it's right.", "I'll check the logs.",
// "before I merged") may also match. That tradeoff is intentional per #381.
// A false positive is not transient, though: a finished turn that reads
// waiting stays waiting until the session's next turn (#2211; no ClassifyState
// rule moves a done turn out of waiting without new activity). So the vetoes
// take back the three shapes #2211 measured, and give up some recall on
// purpose: an ask written only as bare-imperative list items ("Before I
// merge, please:\n- review the diff\n- confirm the migration ran") reads
// ready, its lead-in being outside the two-sentence tail, and so does a
// framing with a negating subject anywhere in its clause ("A diff that
// touches nothing else needs your review.").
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
		regexp.MustCompile(`(?i)\b(?:try|confirm|verify|check|review|approve|test|drop|paste|share|reply)\s+(?:the|that|this|it|whether|if)\b`),
		regexp.MustCompile(`(?i)^(?:try|confirm|verify|check|review|approve|test|drop|paste|share|reply)\s+(?:\w+ly|with)\b`),
	}
	// D. Polite imperatives. Quote-vetoed only (#2211): "please" addresses
	// the reader, so a list item that says it is an ask, not a playbook step.
	waitingCuePoliteImperatives = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:please|kindly)\s+\w+\b`),
	}
	// E. Trailing soft asks
	waitingCueSoftAsks = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bwdyt\b`),
		regexp.MustCompile(`(?i)\bthoughts\b[.?!]?\s*$`),
		regexp.MustCompile(`(?i)\b(?:any|any other) (?:feedback|thoughts|concerns|questions)\b`),
		regexp.MustCompile(`(?i)\bis (?:that|this) (?:right|correct|ok|okay|fine|good|what you wanted)\b`),
	}
)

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
// (#2211). A veto covers its own pattern only: carriesWaitingCue goes on to
// try the next pattern against the same sentence.
type cueVeto func(re *regexp.Regexp, c cueSentence) bool

// cueBucket is a set of cue patterns and the veto their matches answer to;
// a nil veto means none.
type cueBucket struct {
	patterns []*regexp.Regexp
	veto     cueVeto
}

// waitingCueBuckets is the English cue set.
var waitingCueBuckets = []cueBucket{
	{waitingCueDirectAsks, nil},
	{waitingCueApprovalFramings, negatedInItsClause},
	{waitingCueApprovalGrants, nil},
	{waitingCueActionGates, nil},
	{waitingCueImperatives, imperativeNotAddressed},
	{waitingCuePoliteImperatives, onlyQuoted},
	{waitingCueSoftAsks, nil},
}

// A framing's clause negates it in one of three ways (#2211):
//   - a negating subject in the clause: "Nothing needs your input." In
//     lowercase it counts anywhere in the clause; capitalised, only as the
//     clause's first word, so the code identifiers None and Nothing do not
//     count: "Returning None instead of raising needs your review." asks.
//   - "no" opening the clause: "No step here needs your input." Elsewhere
//     "no" qualifies another noun: "The PR with no conflicts is ready for
//     your review." still asks.
//   - a negated auxiliary right before the framing, give or take up to two of
//     "be", "yet", "even" or an -ly adverb: "This won't be ready for review."
//     One further away negates another verb: "The one thing I couldn't verify
//     needs your review." still asks. "only" and "merely" focus rather than
//     negate: "This not only needs your review but a CI rerun." asks.
//
// A clause's first word may follow a list bullet, a markdown wrapper, an
// emoji or whitespace (cueClauseStart), but not a backtick: in "Done: `None`
// as the default needs your review." the code span is code. A sentence's
// own leading backtick is gone before this runs (stripCueWrapper removes
// it), so "`None` as the default needs your review." still reads negated.
const (
	cueClauseStart      = "^[^\\pL\\pN`]*"
	cueNegatingSubjects = `nothing|none|neither|nobody`
	cueSubordinators    = `because|since|until|unless|although|though|while|if|when`
)

var (
	cueNegatingSubject  = regexp.MustCompile(cueClauseStart + `(?i:` + cueNegatingSubjects + `)\b|\b(?:` + cueNegatingSubjects + `)\b`)
	cueClauseInitialNo  = regexp.MustCompile(cueClauseStart + `(?i:no)\s`)
	cueNegatedAuxiliary = regexp.MustCompile(`(?i)(?:n['’]t|\bnot|\bnever|\bcannot|\bno longer)((?:\s+(?:be|yet|even|\w+ly)){0,2})\s*$`)
	cueFocusAdverb      = regexp.MustCompile(`(?i)\b(?:only|merely)\b`)
	cueClauseBoundary   = regexp.MustCompile(`::|[,;:—–()…]|\s-{1,2}\s|\s/\s|\b(?i:and|but|so|` + cueSubordinators + `)\b`)
	cueSubordinator     = regexp.MustCompile(`(?i)^(?:` + cueSubordinators + `)$`)
	cueLeadIn           = regexp.MustCompile(cueClauseStart + `(?i:` + cueSubordinators + `)\b`)
	cueOpening          = regexp.MustCompile(cueClauseStart + `$`)
	cueSoFar            = regexp.MustCompile(`(?i)^so\s+far\b`)
)

// negatedInItsClause vetoes an approval framing whose every occurrence is
// negated inside its own clause — "Nothing needs your input right now."
// A negation in an earlier clause does not reach it: "I can't proceed and
// need your decision" still fires.
func negatedInItsClause(re *regexp.Regexp, c cueSentence) bool {
	for _, loc := range re.FindAllStringIndex(c.stripped, -1) {
		if !negatesFraming(clauseBefore(c.stripped, loc[0])) {
			return false
		}
	}
	return true
}

// negatesFraming reports whether clause, the text of a clause up to an
// approval framing, negates it by one of the three rules above. A clause
// that a subordinator opens is a comma-less lead-in running into its main
// clause ("If no one objects the PR is ready for your review."), where a
// negating subject or an opening "no" belongs to the lead-in; only the
// auxiliary next to the framing still negates it.
func negatesFraming(clause string) bool {
	if cueLeadIn.MatchString(clause) {
		return negatedAuxiliary(clause)
	}
	return cueNegatingSubject.MatchString(clause) ||
		cueClauseInitialNo.MatchString(clause) ||
		negatedAuxiliary(clause)
}

// negatedAuxiliary reports a negated auxiliary right before the end of
// clause, unless a focus adverb qualifies it ("not only").
func negatedAuxiliary(clause string) bool {
	m := cueNegatedAuxiliary.FindStringSubmatch(clause)
	return m != nil && !cueFocusAdverb.MatchString(m[1])
}

// clauseBefore returns the text between the last clause boundary before
// s[at] and at. A clause ends at , ; : — – ( ) …, at a spaced hyphen, double
// hyphen or slash, and at a coordinating (and, but, so) or subordinating
// conjunction; the subordinators keep "Nothing is merged yet because it
// needs your approval." an ask.
func clauseBefore(s string, at int) string {
	prefix := s[:at]
	start := 0
	for _, b := range cueClauseBoundary.FindAllStringIndex(prefix, -1) {
		if endsClause(prefix, start, b) {
			start = b[1]
		}
	}
	return prefix[start:]
}

// endsClause reports whether boundary b ends the clause that began at start.
// "so far" does not: "Nothing so far needs your input." Nor does "::", a
// path separator in code: "The new Option::None branch needs your review."
// Nor does a subordinator that opens the clause; it heads the clause
// instead, which is what negatesFraming reads as a lead-in.
func endsClause(prefix string, start int, b []int) bool {
	if prefix[b[0]:b[1]] == "::" || cueSoFar.MatchString(prefix[b[0]:]) {
		return false
	}
	return !cueSubordinator.MatchString(prefix[b[0]:b[1]]) || !cueOpening.MatchString(prefix[start:b[0]])
}

// imperativeNotAddressed vetoes a curated imperative on a markdown list
// line — a trailing list holds follow-ups, a test plan or a playbook — and
// one that occurs only inside quoted text, such as an example prompt.
// Other buckets still count in both places: `Reply "go ahead" and I'll
// merge.` fires on the grant.
func imperativeNotAddressed(re *regexp.Regexp, c cueSentence) bool {
	return (c.listItem && !offeredToReader(re, c)) || onlyQuoted(re, c)
}

// cueYouOpens matches a clause, up to its verb, whose first word is "you".
var cueYouOpens = regexp.MustCompile(cueClauseStart + `(?i:you)\s+$`)

// offeredToReader reports whether a match of re outside quotes is the verb of
// a clause that "you" opens. Such a list item offers the reader an option
// ("2. You confirm the tool name, and I search for it again."), so it asks
// as a bare imperative item does not. "You can check …", "If you check …"
// and "you may want to check …" are not offers and stay vetoed.
func offeredToReader(re *regexp.Regexp, c cueSentence) bool {
	for _, loc := range re.FindAllStringIndex(c.unquoted, -1) {
		if cueYouOpens.MatchString(clauseBefore(c.unquoted, loc[0])) {
			return true
		}
	}
	return false
}

// onlyQuoted vetoes a match that occurs only inside quoted text.
func onlyQuoted(re *regexp.Regexp, c cueSentence) bool {
	return !re.MatchString(c.unquoted)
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
	unquoted := maskInteriorQuotes(text, sentences)
	out := make([]cueSentence, 0, n)
	for i := len(sentences) - 1; i >= 0 && len(out) < n; i-- {
		start, end := sentences[i][0], sentences[i][1]
		sentence := strings.TrimSpace(text[start:end])
		if sentence == "" {
			continue
		}
		lineStart := strings.LastIndexByte(text[:start], '\n') + 1
		out = append(out, cueSentence{
			text:     sentence,
			stripped: stripCueWrapper(sentence),
			unquoted: stripCueWrapper(strings.TrimSpace(unquoted[start:end])),
			listItem: listItemLine.MatchString(text[lineStart:]),
		})
	}
	slices.Reverse(out)
	return out
}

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

// maskInteriorQuotes returns text with the interior of every quoted span
// that opens or closes inside a sentence blanked to spaces. The delimiters
// stay and every byte keeps its offset, so sentences index the result too.
// A span made of whole sentences is the quoted text itself and stays:
// `Done. "Check the logs. Confirm the fix."` still asks.
func maskInteriorQuotes(text string, sentences [][2]int) string {
	spans := slices.DeleteFunc(quotedSpans(text), func(sp [2]int) bool {
		return spansWholeSentences(text, sentences, sp)
	})
	return blankInteriors(text, spans)
}

// curlyQuoted pairs “…” spans within one line; the two marks differ, so they
// pair by direction, and a second “ before the ” starts the span afresh.
// Single quotes are never paired: they collide with apostrophes (I'll,
// you've).
var curlyQuoted = regexp.MustCompile(`“[^“”\n]*”`)

// quotedSpans returns the [start, end) byte spans of text's quoted text:
// “…”, "…" and `…`. Spans pair within one source line, so a quote left open
// on an earlier line cannot swallow a later one. Code spans pair first and
// are literal: a quote inside one ("Use `"` as the delimiter") opens nothing.
func quotedSpans(text string) [][2]int {
	spans := symmetricQuotedSpans(text, '`')
	prose := blankInteriors(text, spans)
	for _, sp := range curlyQuoted.FindAllStringIndex(prose, -1) {
		spans = append(spans, [2]int{sp[0], sp[1]})
	}
	return append(spans, symmetricQuotedSpans(prose, '"')...)
}

// blankInteriors returns text with the bytes inside each span, delimiters
// excluded, replaced by spaces; every byte keeps its offset.
func blankInteriors(text string, spans [][2]int) string {
	if len(spans) == 0 {
		return text
	}
	b := []byte(text)
	for _, sp := range spans {
		_, open := utf8.DecodeRuneInString(text[sp[0]:])
		_, closing := utf8.DecodeLastRuneInString(text[:sp[1]])
		for i := sp[0] + open; i < sp[1]-closing; i++ {
			b[i] = ' '
		}
	}
	return string(b)
}

// symmetricQuotedSpans pairs a delimiter that opens and closes alike, within
// one line. An occurrence is opening-shaped when it does not follow a letter
// or digit and is not followed by whitespace.
//   - With no span open, an opening-shaped occurrence opens one and any other
//     is skipped, so an inch mark ("The 12" panel") or the tail of a quote the
//     scan window cut ("…its preset." Now…) cannot shift the pairs after it.
//   - With a span open, the next occurrence closes it, unless it is
//     opening-shaped and follows whitespace. That one opens a new span
//     instead, so a stray or unclosed delimiter ("Updated the "Save button.
//     Please check the "Settings" page.") cannot mask the text up to it.
func symmetricQuotedSpans(text string, delim byte) [][2]int {
	var spans [][2]int
	open := -1
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			open = -1
		}
		if text[i] != delim {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[i+1:])
		opening := !isWordRune(before) && !unicode.IsSpace(after)
		switch {
		case open >= 0 && !(opening && unicode.IsSpace(before)):
			spans = append(spans, [2]int{open, i + 1})
			open = -1
		case opening:
			open = i
		}
	}
	return spans
}

// isWordRune reports a letter or digit; utf8.RuneError (no rune, at either
// end of the text) is neither.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// spansWholeSentences reports whether the quoted span sp starts where a
// sentence starts and ends where a sentence ends, give or take markdown
// wrappers, whitespace and the terminator.
func spansWholeSentences(text string, sentences [][2]int, sp [2]int) bool {
	first, last := sentenceAt(sentences, sp[0]), sentenceAt(sentences, sp[1]-1)
	before := strings.TrimLeft(text[first[0]:sp[0]], " \t"+markdownWrapper)
	after := strings.TrimFunc(text[sp[1]:last[1]], isSentenceTail)
	return before == "" && after == ""
}

// isSentenceTail reports a rune that may follow a quote at the end of its
// sentence: a terminator splitSentences knows, an ellipsis, or markdown noise.
func isSentenceTail(r rune) bool {
	return isSentenceTerminatorRune(r) || r == '…' || strings.ContainsRune(trailingMarkdownNoise, r)
}

// sentenceAt returns the sentence holding byte offset i of the text.
// sentences cover the text in order, so one always does, and a binary search
// finds it: maskInteriorQuotes asks once per quoted span, which a linear
// scan made quadratic in the text's length.
func sentenceAt(sentences [][2]int, i int) [2]int {
	k := sort.Search(len(sentences), func(k int) bool { return i < sentences[k][1] })
	return sentences[min(k, len(sentences)-1)]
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
