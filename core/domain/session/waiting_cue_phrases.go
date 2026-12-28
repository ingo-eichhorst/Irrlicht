package session

import (
	"regexp"
	"strings"
)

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
// emoji, whitespace or a bold label (cueClauseStart): "**Status** Nothing
// needs your input." A digit is a word: "3 None values need your review."
// asks. The clause is read with code spans blanked (cueSentence.prose), so
// an identifier in one is no word at all: "Setting `display: none` needs
// your review." asks. For a capitalised negating subject the backtick still
// counts (cueSubjectStart), so a code span opening the clause keeps the
// word after it from being the first: "`get_user` None handling needs your
// review." asks, while "- `api` No change here needs your input." and
// "**`main`** Nothing needs your attention." are negated: a bold label may
// hold a code span. A framing that itself sits in a code span is read with the code
// left in as well (framingNegated).
//
// A clause that a subordinator opens may be a comma-less lead-in running on
// into its main clause ("If no one objects the PR is ready for your
// review."), so there a negating subject or an opening "no" negates the
// framing only when nothing that could be a verb stands between them
// (cueSubordinateNegation, cueSubjectTail). "…, since nothing in this PR
// needs your review." and "Because none of it actually needs your review,
// …" are vetoed; "Even if nothing else changes the PR is ready for your
// review." asks, and so do "If none of them fail it needs your review." and
// "If nothing in this breaks it needs your review."
const (
	cueClauseStart      = `^[^\pL\pN]*(?:[\pL\pN][^*\n]{0,40}\*\*\s+)?`
	cueSubjectStart     = "^[^\\pL\\pN`]*(?:[\\pL\\pN`][^*\\n]{0,40}\\*\\*\\s+)?"
	cueNegatingSubjects = `nothing|none|neither|nobody`
	cueSubordinators    = `because|since|until|unless|although|though|while|if|when`
	cuePrepositions     = `in|on|of|at|for|from|with|by|to|under|about|across|inside|within|among`
	cueDeterminers      = `the|a|an|its|our|your|my|their`
	cueDemonstratives   = `this|that|these|those|his|her`
	// cueWordEnd ends a negating word that is a word on its own: a hyphen
	// joins it to the next word as a modifier ("the none-default PR",
	// "`None-handling fix ready for review`").
	cueWordEnd = `(?:[^-\w]|$)`
	// cueShortObject is a prepositional object that may be all of it: one
	// word, or a demonstrative and at most one more. A demonstrative may be
	// the whole object, so a second word after it could be the lead-in's
	// verb: in "If nothing in this breaks it needs your review." "this" is
	// the object.
	cueShortObject = `(?:` + cueDemonstratives + `)(?:\s+\w+)?|\w+`
	// cuePrepPhrase may also take a determiner and up to two words ("of the
	// remaining items"). cueShortPrepPhrase, which follows the one open word
	// (that word could be the lead-in's verb), takes a determiner and one
	// word: "If nothing breaks on the branch it needs your review." asks.
	// cueRelativePrepPhrase, before a relative pronoun, takes no
	// demonstrative and word either, since that word could be the lead-in's
	// verb and the relative its main subject: "If none of these fail that
	// needs your review." asks. Both short forms also keep some negated
	// clauses from being read as negated ("…, since nothing else in the
	// final diff needs your review." fires); the residual cases pin them.
	cuePrepPhrase         = `(?:\s+(?:` + cuePrepositions + `)\s+(?:(?:` + cueDeterminers + `)(?:\s+\w+){1,2}|` + cueShortObject + `))?`
	cueShortPrepPhrase    = `(?:\s+(?:` + cuePrepositions + `)\s+(?:(?:` + cueDeterminers + `)\s+\w+|` + cueShortObject + `))?`
	cueRelativePrepPhrase = `(?:\s+(?:` + cuePrepositions + `)\s+(?:(?:` + cueDeterminers + `)\s+\w+|\w+))?`
	// cueSubjectTail is what may stand between a negating subject and its
	// verb in a subordinate clause: a prepositional phrase, or one word and a
	// short one, then here/there/yet/now/still or a lowercase -ly adverb
	// ("none of them actually"); or a relative that/which/who, after at most
	// one of else, left, more, here or there and a relative prepositional
	// phrase ("nothing left that"). The word before a relative is closed,
	// because an open one could be the lead-in's verb: in "If no one objects
	// that needs your approval." "that" is the main subject. The cost: "…,
	// since there's nothing pending that needs your input." fires.
	cueSubjectTail = `(?:(?:\s+\w+` + cueShortPrepPhrase + `|` + cuePrepPhrase + `)(?:\s+(?:here|there|yet|now|still|[a-z]+ly))?` +
		`|(?:\s+(?:else|left|more|here|there))?` + cueRelativePrepPhrase + `\s+(?:that|which|who))\s+$`
)

var (
	cueNegatingSubject     = regexp.MustCompile(cueSubjectStart + `(?i:` + cueNegatingSubjects + `)` + cueWordEnd + `|\b(?:` + cueNegatingSubjects + `)` + cueWordEnd)
	cueClauseInitialNo     = regexp.MustCompile(cueClauseStart + `(?i:no)\s`)
	cueSubordinateNegation = regexp.MustCompile(cueClauseStart + `(?i:no)\s+\w+` + cueSubjectTail +
		`|\b(?:` + cueNegatingSubjects + `)` + cueSubjectTail +
		`|\bneither(?:\s+\w+){1,2}\s+nor(?:\s+\w+){1,2}\s+$`)
	cueNegatedAuxiliary = regexp.MustCompile(`(?i)(?:n['’]t|\bnot|\bnever|\bcannot|\bno longer)((?:\s+(?:be|yet|even|\w+ly)){0,2})\s*$`)
	cueFocusAdverb      = regexp.MustCompile(`(?i)\b(?:only|merely)\b`)
	cueClauseBoundary   = regexp.MustCompile(`::|[,;:—–()…]|\s-{1,2}\s|\s/\s|\b(?i:and|but|so|` + cueSubordinators + `)\b`)
	cueSubordinator     = regexp.MustCompile(`(?i)^(?:` + cueSubordinators + `)$`)
	cuePairBefore       = regexp.MustCompile(`(?i)\b(yes|go)$`)
	cuePairAfter        = regexp.MustCompile(`(?i)^no\b`)
	cueNoGoAfter        = regexp.MustCompile(`(?i)^no[\s-]?go\b`)
	cueSoFar            = regexp.MustCompile(`(?i)^so\s+far\b`)
)

// negatedInItsClause vetoes an approval framing whose every occurrence is
// negated inside its own clause — "Nothing needs your input right now."
// A negation in an earlier clause does not reach it: "I can't proceed and
// need your decision" still fires.
func negatedInItsClause(re *regexp.Regexp, c cueSentence) bool {
	for _, loc := range re.FindAllStringIndex(c.stripped, -1) {
		if !framingNegated(c, loc[0]) {
			return false
		}
	}
	return true
}

// framingNegated reports whether the clause of the framing at byte at
// negates it. The clause is read from the copy with code spans blanked. A
// framing that itself sits in a code span (UI copy, a log line) is negated
// by that reading too, so a negation outside the span counts, and also by
// its own span read with the code left in, from the opening backtick on, so
// UI copy that negates itself is vetoed whether its subject is lowercase
// ("The banner now reads `nothing here needs your review`.") or opens the
// span ("The empty state now says `Nothing needs your attention`."). Other
// code spans stay blanked: "The `display: none` fix is `ready for review`."
// asks. Every waitingCueApprovalFramings pattern opens on
// an ASCII letter (a, w, n or r, none of which case-folds outside ASCII), and
// blanking writes a space over every interior byte, so the framing's first
// byte differs between the two copies exactly when it lies in a code span.
func framingNegated(c cueSentence, at int) bool {
	if negatesFraming(clauseBefore(c.prose, at)) {
		return true
	}
	if c.prose[at] == c.stripped[at] {
		return false
	}
	open := strings.LastIndexByte(c.stripped[:at], '`') + 1
	return negatesFraming(clauseBefore(c.stripped[open:], at-open))
}

// negatesFraming reports whether the clause up to an approval framing
// negates it by one of the rules above.
func negatesFraming(clause string, subordinate bool) bool {
	if subordinate {
		return cueSubordinateNegation.MatchString(clause) || negatedAuxiliary(clause)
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
// s[at] and at, and whether a subordinator is that boundary. A clause ends
// at , ; : — – ( ) …, at a spaced hyphen, double hyphen or slash, and at a
// coordinating (and, but, so) or subordinating conjunction; the
// subordinators keep "Nothing is merged yet because it needs your approval."
// an ask.
func clauseBefore(s string, at int) (clause string, subordinate bool) {
	prefix := s[:at]
	start := 0
	for _, b := range cueClauseBoundary.FindAllStringIndex(prefix, -1) {
		if endsClause(prefix, b) {
			start = b[1]
			subordinate = cueSubordinator.MatchString(prefix[b[0]:b[1]])
		}
	}
	return prefix[start:], subordinate
}

// endsClause reports whether boundary b ends a clause. "so far" does not:
// "Nothing so far needs your input." Nor does "::", a path separator in
// code: "The new Option::None branch needs your review." Nor does a
// separator inside a yes/no or go/no-go pair (pairSeparator).
func endsClause(prefix string, b []int) bool {
	sep := prefix[b[0]:b[1]]
	pair := pairSeparator(prefix[:b[0]], prefix[b[1]:])
	return sep != "::" && !pair && !cueSoFar.MatchString(prefix[b[0]:])
}

// pairSeparator reports whether a boundary between before and after, its
// own spaces included, separates the halves of a yes/no or go/no-go pair:
// "A yes / no answer needs your input.", "A yes–no question …", "The go /
// no go decision …". "go" pairs only with "no go": "Good to go - no step
// here needs your input." ends its clause at the hyphen.
func pairSeparator(before, after string) bool {
	// Only before's last word matters. Eight bytes hold "yes" or "go" and
	// the byte before it, so \b reads the same as on all of before, and the
	// match costs the same at every boundary of a long sentence.
	m := cuePairBefore.FindStringSubmatch(before[max(0, len(before)-8):])
	if m == nil {
		return false
	}
	if strings.EqualFold(m[1], "go") {
		return cueNoGoAfter.MatchString(after)
	}
	return cuePairAfter.MatchString(after)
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

// cueFirstPerson matches the writer as a subject: I, I'll, we, we'll.
var cueFirstPerson = regexp.MustCompile(`\bI\b|\b(?i:we)\b`)

// offeredToReader reports whether a match of re outside quotes is the verb of
// a main clause that "you" opens, in a sentence that names the writer's part
// too. Such a list item offers the reader an option ("2. You confirm the
// tool name, and I search for it again."), so it asks as a bare imperative
// item does not. "You can check …", "If you check …" and "you may want to
// check …" are not offers and stay vetoed, and so does an item that only
// describes the reader's step, as a test plan or a workflow does ("- You
// review the diff in the UI.").
func offeredToReader(re *regexp.Regexp, c cueSentence) bool {
	if !cueFirstPerson.MatchString(c.unquoted) {
		return false
	}
	for _, loc := range re.FindAllStringIndex(c.unquoted, -1) {
		if clause, subordinate := clauseBefore(c.unquoted, loc[0]); !subordinate && cueYouOpens.MatchString(clause) {
			return true
		}
	}
	return false
}

// onlyQuoted vetoes a match that occurs only inside quoted text.
func onlyQuoted(re *regexp.Regexp, c cueSentence) bool {
	return !re.MatchString(c.unquoted)
}
