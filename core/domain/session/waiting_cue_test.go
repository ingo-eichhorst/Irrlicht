package session

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// boolCueCase is the shared table shape for the four suites in this file
// that assert a text-to-bool classification; runBoolCueCases is their
// shared harness, so each suite only declares its case table and the
// function under test.
type boolCueCase struct {
	name string
	text string
	want bool
}

func runBoolCueCases(t *testing.T, cases []boolCueCase, detect func(string) bool) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := detect(c.text); got != c.want {
				t.Errorf("text=%q: got %v, want %v", c.text, got, c.want)
			}
		})
	}
}

func isWaitingForUserInput(text string) bool {
	return (&SessionMetrics{LastAssistantText: text}).IsWaitingForUserInput()
}

func TestIsWaitingForUserInput_TrailingMarkdown(t *testing.T) {
	// Models routinely wrap questions in markdown; the literal last
	// byte is often a delimiter, not '?'. Pin that the classifier
	// strips trailing markdown noise before the check.
	cases := []boolCueCase{
		{"plain", "What now?", true},
		{"trailing whitespace", "What now?   \n", true},
		{"bold", "**What now?**", true},
		{"italic asterisk", "*What now?*", true},
		{"italic underscore", "_What now?_", true},
		{"strikethrough", "~~What now?~~", true},
		{"inline code", "`What now?`", true},
		{"quoted", "\"What now?\"", true},
		{"single-quoted", "'What now?'", true},
		{"mixed bold + whitespace", "**What now?**\n", true},
		{"production gemma case (asterisks)", "Are there any conventions you follow?**", true},
		{"parenthetical", "Is this true (yes/no)?)", true},
		{"bracketed citation", "Did you mean foo?]", true},
		{"statement", "I am done.", false},
		{"declarative ending in *", "**Done**", false},
		{"empty", "", false},
		{"only delimiters", "***", false},
		// Mid-paragraph questions — issue #236.
		{"mid-paragraph question with trailing status", "What would you like? In the meantime I'll move step 7 to blocked.", true},
		{"question on first line, status after newline", "Do you want me to refactor?\nLet me know.", true},
		{"two questions, both detected", "What's first? Or what's second?", true},
		{"URL with ? not a question", "See https://example.com/?foo=bar for details.", false},
		{"abbreviation e.g. is not a question", "Use a fixture, e.g. small.json. The tests pass.", false},
		// Rhetorical Q&A — agent answers itself, not waiting on user.
		{"joke with Because answer", "Why do programmers prefer dark mode? Because light attracts bugs.", false},
		{"joke with Because answer across newline", "Why do programmers prefer dark mode?\nBecause light attracts bugs.", false},
		{"Since-prefixed answer is rhetorical", "Why bother? Since the cache already has it, we skip.", false},
		{"rhetorical Q followed by real Q", "Why? Because reasons. Should I proceed?", true},
		// Non-Latin question marks — issue #933.
		{"CJK full-width question mark", "続けますか？", true},
		{"Arabic question mark", "هل تريد أن أتابع؟", true},
		{"Greek question mark", "Θέλετε να συνεχίσω;", true},
	}
	runBoolCueCases(t, cases, isWaitingForUserInput)
}

func TestExtractQuestionSnippet(t *testing.T) {
	// Issue #236: when a question is detected, the rendered snippet should be
	// the question sentence — not the full surrounding paragraph.
	cases := []struct {
		name string
		text string
		want string
	}{
		{"plain", "What now?", "What now?"},
		{"mid-paragraph trims trailing status", "What would you like? In the meantime I'll move step 7 to blocked and not touch your daemon.", "What would you like?"},
		{"multi-question keeps first (top-level question over bullet options)", "What's first? Or what's second?", "What's first?"},
		{"bullet options after lead question keep lead", "what would you like me to test? For example:\n- run tests?\n- something else?", "what would you like me to test?"},
		{"newline-separated", "Looking at the code.\nDo you want me to refactor?\nLet me know.", "Do you want me to refactor?"},
		{"bold-wrapped preserved", "**What now?**", "**What now?**"},
		{"trailing whitespace stripped", "What now?   \n", "What now?"},
		{"leading ellipsis from truncation", "…end of context. Hello, what's next?", "Hello, what's next?"},
		{"no question returns empty", "Done. The tests pass.", ""},
		{"empty input", "", ""},
		{"only punctuation", "***", ""},
		// Rhetorical Q&A is skipped — the agent isn't waiting on the user.
		{"joke with Because answer returns empty", "Why do programmers prefer dark mode? Because light attracts bugs.", ""},
		{"joke with Because across newline returns empty", "Why do programmers prefer dark mode?\nBecause light attracts bugs.", ""},
		{"rhetorical Q followed by real Q returns the real one", "Why? Because reasons. Should I proceed?", "Should I proceed?"},
		{"non-answer continuation is not rhetorical", "What would you like? In the meantime I'll move on.", "What would you like?"},
		// Non-Latin question marks — issue #933.
		{"CJK full-width question mark", "続けますか？", "続けますか？"},
		{"CJK question with trailing status, no space (no inter-sentence spaces)", "続けますか？念のため確認します。", "続けますか？"},
		{"Arabic question mark", "هل تريد أن أتابع؟", "هل تريد أن أتابع؟"},
		{"Greek question mark", "Θέλετε να συνεχίσω;", "Θέλετε να συνεχίσω;"},
		{"CJK question wrapped in bold markdown", "**続けますか？**", "**続けますか？**"},
		// Rhetorical Q&A veto in other languages — issue #933.
		{"de: rhetorical weil-answer returns empty", "Warum? Weil der Cache das schon hat.", ""},
		{"es: rhetorical porque-answer returns empty", "¿Por qué? Porque el caché ya lo tiene.", ""},
		// Cross-language word collisions in the rhetorical veto — issue #933
		// code review. German "da" ("since") and French "car" ("because")
		// are also common English words/names; a bare-prefix veto on them
		// would wrongly suppress a real English question followed by an
		// unrelated sentence that happens to start with the same word.
		{"en: 'Da Vinci' does not trigger German da-veto", "Should we proceed? Da Vinci's sketches are relevant background.", "Should we proceed?"},
		{"en: 'Car trouble' does not trigger French car-veto", "What broke the build? Car analogies aside, let's debug.", "What broke the build?"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ExtractQuestionSnippet(c.text); got != c.want {
				t.Errorf("text=%q: got %q, want %q", c.text, got, c.want)
			}
		})
	}
}

func TestExtractWaitingCue(t *testing.T) {
	// Issue #381: agents often end a turn with an imperative or implicit
	// cue rather than a literal `?`. ExtractWaitingCue covers that gap.
	// Each case mirrors a row in the coverage matrix.
	cases := []boolCueCase{
		// 24 of the 30 matrix rows from issue #381; the remaining 6 are
		// `?`-bearing and stay the responsibility of ExtractQuestionSnippet
		// (covered by TestExtractQuestionSnippet).
		// Cases 1 and 2 quote the issue verbatim — these are the original
		// reported regressions and are the most load-bearing assertions.
		{"1 verbatim issue example", "PR #379 is marked draft. Take a look at the icon and let me know if it's right or needs tweaking before I commit and push phase 2.", true},
		{"2 verbatim issue example", "Bumped settings frame from 560pt → 640pt to accommodate the new toggle section + About footer. Restart done — try the Settings menu again and confirm the Done button is visible.", true},
		{"5 ready for your review", "Pushed PR #379 as draft. Ready for your review.", true},
		{"6 awaiting + before I", "Awaiting your go-ahead before I merge.", true},
		{"7 ping me", "Ping me when you've tested it.", true},
		{"8 your call", "Two options — A) revert, B) re-roll. Your call.", true},
		{"11 let me know", "Let me know when you're back online.", true},
		{"12 confirm the migration", "Confirm the migration ran.", true},
		{"14 holler", "Holler if anything looks off.", true},
		{"15 sign off", "Sign off on the diff when you can.", true},
		{"16 approve the staging", "Approve the staging deploy in #ops to continue.", true},
		{"17 need your input", "Need your input on whether to keep the fallback.", true},
		{"18 awaiting confirmation", "Awaiting confirmation that the cert installed.", true},
		{"19 drop the API key", "Drop the API key in .env and I'll re-run.", true},
		{"20 once you've reviewed", "Once you've reviewed, ship it.", true},
		{"21 I'll wait", "I'll wait for your green light before pushing.", true},
		{"21b I'll wait until you're free", "I'll wait until you're free to look at this.", true},
		{"21c I'll wait on your input", "I'll wait on your input before proceeding.", true},
		{"23 lmk", "Lmk if you'd rather I split the PR.", true},
		{"24 tell me", "Tell me which approach you prefer.", true},
		{"25 please review", "Please review the diff.", true},
		{"29 stop me if", "Heads up — about to drop the table. Stop me if that's wrong.", true},
		{"30 verify locally + reply with", "Verify locally and reply with the diff output.", true},
		// The `?`-bearing rows in the matrix — verified here too because
		// IsWaitingForUserInput ORs both detectors; the cue detector
		// should be permissive enough that several still match independently.
		{"4 wdyt", "WDYT", true},
		{"22 thoughts trailing", "All good. Thoughts", true},
		{"27 any feedback", "Any feedback before I merge", true},

		// Negative cases — must NOT trigger the cue detector.
		{"neg done tests pass", "Done. The tests pass.", false},
		{"neg all green pushed", "All green. Pushed to main.", false},
		{"neg confirmed past tense", "Confirmed: the migration ran cleanly.", false},
		{"neg URL with ?", "See https://example.com/?foo=bar for details.", false},
		{"neg test failures substring", "Use a fixture, e.g. small.json. The tests pass.", false},
		{"neg empty", "", false},
		{"neg statement", "I am done.", false},
		// #897: "I'll wait" on a background subagent's own completion is not
		// a wait on the user — vetoed by waitingCueExclusions ("its"/"their"/
		// "it" as the wait object), not by narrowing the inclusion pattern
		// (that regressed recall for genuine human-directed waits lacking a
		// literal "for you"/"for your", per code review on this fix).
		{"neg wait for background agent (its)", "The Go agent is doing significant interface-renaming work — I'll wait for its completion notification before touching any Go/JS files myself.", false},
		{"neg wait for background agents (their)", "The Go and JS agents are still running — I'll wait for their completion before merging.", false},
		{"neg wait for it", "The background job is almost done — I'll wait for it to finish before continuing.", false},

		// #2211: a cue keyword in a sentence that asks nothing of the user now.
		// The first four quote the issue's table verbatim.
		{"neg #2211 negated: nothing needs your input", "The MR is merged and the ticket is closed. Nothing needs your input right now.", false},
		{"neg #2211 negated: nothing on this topic needs your input", "Both tickets are released. Nothing on this topic needs your input right now.", false},
		{"neg #2211 list item: follow-up imperative", "**When something happens**\n- **The next release ships:** check that the fix is live there and add the date to the ticket.", false},
		{"neg #2211 quoted: example prompt", "I posted the reply. If you want it watched, start `/loop` with a prompt like \"check the thread for replies from the reviewer\".", false},
		// The period inside the closing quote: the sentence strip eats that
		// quote, so spans are paired before it runs.
		{"neg #2211 quoted: terminator inside the quote", "I posted the reply. If you want it watched, start `/loop` with a prompt like \"check the thread for replies.\"", false},
		{"neg #2211 quoted: curly quotes", "I posted the reply. If you want it watched, start `/loop` with a prompt like “check the thread for replies”.", false},
		{"neg #2211 quoted: backtick span", "Run `check the logs` from the repo root to reproduce it.", false},
		{"neg #2211 list item: second sentence of the item", "Status:\n- The release ships Friday. Check that the fix is live.", false},
		{"neg #2211 list item: numbered", "Next steps:\n1. Check the dashboard tomorrow.\n2. Confirm the alert cleared.", false},
		{"neg #2211 list item: paren-numbered", "Next steps:\n1) Check the dashboard tomorrow.\n2) Confirm the alert cleared.", false},
		{"neg #2211 list item: star bullet", "Test plan:\n* review the diff\n* confirm the migration ran", false},
		// Recall given up on purpose: an ask written only as bare-imperative
		// list items reads ready. The lead-in's "before I merge" sits outside
		// the two-sentence tail.
		{"neg #2211 list item: bare-imperative ask (recall given up)", "Before I merge, please:\n- review the diff\n- confirm the migration ran", false},
		{"neg #2211 negated: doesn't need your review", "This doesn't need your review.", false},
		{"neg #2211 negated: curly apostrophe", "The deploy isn’t waiting for your input.", false},
		{"neg #2211 negated: not ready for review", "Not ready for review yet.", false},
		{"neg #2211 negated: nothing is awaiting", "Nothing is awaiting your approval.", false},
		{"neg #2211 negated: every occurrence negated", "Nothing needs your input, and nothing needs your review.", false},

		// #2211 near misses: each must still fire.
		{"#2211 lock: negation in an earlier clause (and)", "I can't proceed and need your decision on X.", true},
		{"#2211 lock: negation in an earlier clause (but)", "Nothing else is blocked, but I need your approval on the schema.", true},
		{"#2211 lock: negation in a main clause, ask in a because-clause", "I can't push because I need your approval.", true},
		{"#2211 lock: negation before a dash, direct ask after", "I haven't pushed — let me know if you want me to.", true},
		{"#2211 lock: second occurrence not negated", "I don't need your review, but I need your approval.", true},
		{"#2211 lock: approval grant is not negation-vetoed", "I won't merge without your go-ahead.", true},
		{"#2211 lock: quoted non-imperative cue still counts", "Reply \"go ahead\" and I'll merge.", true},
		{"#2211 lock: whole sentence quoted ask", "\"Check the logs and confirm the fix.\"", true},
		{"#2211 lock: whole sentence curly-quoted ask", "Done. “Confirm the migration ran.”", true},
		{"#2211 lock: bold sentence is not a list item", "**Confirm the migration ran.**", true},
		{"#2211 lock: direct ask inside a list item", "Next steps:\n- Let me know if the build is green.", true},
		{"#2211 lock: approval framing inside a list item", "Status:\n- Ready for your review.", true},
		{"#2211 lock: imperative outside a quote", "Check the logs for \"timeout\" errors.", true},

		// #2211 review: a negation only vetoes when it negates the framing. A
		// negated auxiliary has to sit directly before it, "no" has to open the
		// clause, and a negating subject may sit anywhere in the clause.
		{"#2211 lock: determiner no on another noun", "The PR with no conflicts is ready for your review.", true},
		{"#2211 lock: determiner no inside the subject", "A fix with no new dependencies is ready for your review.", true},
		{"#2211 lock: no- compound", "This no-op refactor needs your review.", true},
		{"#2211 lock: negated auxiliary in a reduced relative clause", "The one thing I couldn't verify needs your review.", true},
		{"#2211 lock: negated auxiliary on another verb", "Anything I couldn't reproduce locally needs your input.", true},
		{"#2211 lock: leading because-clause without a comma", "Because I don't have prod access this needs your approval.", true},
		{"#2211 lock: negating subject, ask in a because-clause", "Nothing is merged yet because it needs your approval.", true},
		{"#2211 lock: negating subject, ask after so", "Nothing is merged yet so it needs your approval.", true},
		{"neg #2211 negated: no longer needs", "This no longer needs your review.", false},
		{"neg #2211 negated: n't + adverb", "This doesn't really need your review.", false},
		{"neg #2211 negated: n't + yet", "It isn't yet ready for review.", false},
		{"neg #2211 negated: won't be ready", "This won't be ready for review until Monday.", false},
		{"neg #2211 negated: clause-initial no", "No step here needs your input.", false},
		{"neg #2211 negated: so far does not end the clause", "Nothing so far needs your input.", false},
		// #2211 review: a straight quote or backtick that cannot open or close
		// a span (an inch mark, the tail of a quote the scan window cut) must
		// not shift the pairs after it and mask a real ask.
		{"#2211 lock: inch mark before a real ask", "The 12\" panel looks off. Please check the \"layout\" output.", true},
		{"#2211 lock: inch mark hugging the next word", "The 12\"-wide panel looks off. Please check the \"layout\" output.", true},
		{"#2211 lock: scan window starting inside a quote", "preset string the old config used\" as its preset and the new one leaves it unset, so please check the \"logs\" output.", true},
		{"#2211 lock: quote cut after its terminator", "the end of the old preset.\" Now it is unset, so please check the \"logs\" output.", true},
		{"#2211 lock: quoted ask of two whole sentences", "Done. \"Check the logs. Confirm the fix.\"", true},
		{"#2211 lock: code span followed by a letter", "The `Foo`s are fine. Check the `bar` output.", true},
		{"#2211 lock: straight quote left open on an earlier line", "He pasted \"the old preset\nPlease check the \"logs\" output.", true},
		{"#2211 lock: curly quote left open on an earlier line", "He pasted “the old preset\nPlease check the “logs” output.", true},
		{"neg #2211 quoted: polite imperative inside an example prompt", "I posted the reply. To keep watching it, use a prompt like \"please check the thread for replies\".", false},
		// #2211 review: "please"/"kindly" address the reader, so the list veto
		// does not take them; bare imperatives on a list line stay vetoed.
		{"#2211 lock: polite ask on a list line", "Before I merge:\n- Please confirm the staging deploy looks right.\n- Please approve the PR.", true},
		{"#2211 lock: polite ask after a bold label on a list line", "Next steps:\n- **Action:** please review the diff.", true},

		// Non-English cue patterns — issue #933.
		{"de: sag mir bescheid", "Sag mir Bescheid, bevor ich fortfahre.", true},
		{"de: bitte + verb", "Bitte prüfe die Änderungen.", true},
		{"es: avísame", "Avísame si quieres que continúe.", true},
		{"es: por favor + verb", "Por favor confirma el despliegue.", true},
		{"fr: dis-moi", "Dis-moi si tu veux que je continue.", true},
		{"fr: s'il te plaît + verb", "S'il te plaît vérifie le diff.", true},
		{"pt: me avise", "Me avise se quiser que eu continue.", true},
		{"pt: por favor + verb", "Por favor confirme o deploy.", true},
		{"ja: kakunin shite kudasai", "変更を確認してください。", true},
		{"zh: qing quren", "请确认部署是否正确。", true},
		// NFD-decomposed (combining-mark) input — issue #933 code review.
		// The i18n patterns use precomposed (NFC) accented runes; a
		// transcript source emitting NFD text (base letter + combining
		// mark as separate runes) must still match after foldCombiningDiacritics.
		{"es: NFD-decomposed avísame still matches", "Avísame si quieres que continúe.", true},
		{"fr: NFD-decomposed plaît still matches", "S'il te plaît vérifie le diff.", true},
		// Non-English negatives — plain statements must not trigger.
		{"neg de: statement", "Ich habe die Änderungen vorgenommen.", false},
		{"neg fr: statement", "J'ai terminé les modifications.", false},
		// Ambiguous formal-possessive false positives — issue #933 code
		// review. "ihre"/"su"/"sua" mean her/their/formal-your all at once
		// in these languages (unlike English "its"/"their"), so a background
		// job's completion described with the formal possessive must not be
		// misread as addressed to the user, mirroring #897 for English.
		{"neg de: warte auf ihre (ambiguous, background job)", "Der andere Agent arbeitet noch. Ich warte auf ihre Fertigstellung.", false},
		{"neg es: esperando su (ambiguous, background job)", "El otro agente sigue trabajando — estoy esperando su finalización.", false},
		{"neg pt: aguardo sua (ambiguous, background job)", "O outro agente ainda está rodando — aguardo sua finalização.", false},
		// Further cross-language word collisions — issue #933, found by an
		// independent Opus review pass. Spanish "dime" (tell me) is also the
		// English coin; Portuguese "revise" is literally an English verb
		// with the same meaning, not just a lookalike.
		{"neg en: 'a dime' does not trigger Spanish dime-cue", "The fix costs a dime.", false},
		{"neg en: 'turn on a dime' does not trigger Spanish dime-cue", "It could turn on a dime.", false},
		{"neg en: 'I'll revise' does not trigger Portuguese revise-cue", "I'll revise my approach and continue.", false},
	}
	runBoolCueCases(t, cases, func(text string) bool { return ExtractWaitingCue(text) != "" })
}

// TestSplitSentences_CoversText pins the premise sentenceOffsets builds on:
// splitSentences returns consecutive substrings that cover text, so summing
// their lengths gives each sentence's byte offset, which the #2211 vetoes use
// to find a sentence's line and its quoted spans. The alphabet leans on what
// moves a boundary: terminators of every script, markdown wrappers, quotes,
// CRLF and list markers.
func TestSplitSentences_CoversText(t *testing.T) {
	alphabet := []string{
		"ab", "c", " ", " ", "\t", "\n", "\r\n", ".", "!", "?", "e.g.", "1.", "-",
		"*", "**", "_", "~", "`", "\"", "'", ")", "]", "“", "”", "。", "？", "！", "؟", ";", "…",
	}
	rng := rand.New(rand.NewPCG(2211, 0))
	for range 20000 {
		var b strings.Builder
		for n := rng.IntN(30); n > 0; n-- {
			b.WriteString(alphabet[rng.IntN(len(alphabet))])
		}
		text := b.String()
		if got := strings.Join(splitSentences(text), ""); got != text {
			t.Fatalf("splitSentences(%q) joins back to %q", text, got)
		}
	}
}

func TestIsWaitingForUserInput_ImperativeCues(t *testing.T) {
	// Public-API assertion: with the cue detector OR'd into the question
	// detector, turns that end with an imperative gate now register as
	// waiting. Sample the most representative shapes from issue #381 so a
	// future regression at either layer surfaces here too.
	cases := []boolCueCase{
		{"take a look + let me know", "Take a look at the icon and let me know if it's right.", true},
		{"ready for your review", "Pushed PR #379 as draft. Ready for your review.", true},
		{"your call", "Two options — A) revert, B) re-roll. Your call.", true},
		{"awaiting + before I", "Awaiting your go-ahead before I merge.", true},
		{"once you've reviewed", "Once you've reviewed, ship it.", true},
		{"please review", "Please review the diff.", true},
		{"stop me if", "Heads up — about to drop the table. Stop me if that's wrong.", true},

		// Done-state regression guards — must stay false.
		{"done tests pass stays ready", "Done. The tests pass.", false},
		{"all green pushed stays ready", "All green. Pushed to main.", false},
		{"confirmed past tense stays ready", "Confirmed: the migration ran cleanly.", false},
		// #2211: a status summary that says nothing is needed stays ready, and
		// the issue's control question still reads waiting.
		{"#2211 negated status summary stays ready", "The MR is merged and the ticket is closed. Nothing needs your input right now.", false},
		{"#2211 control: trailing question", "Done. Should I merge it?", true},
	}
	runBoolCueCases(t, cases, isWaitingForUserInput)
}

// TestIsWaitingForUserInput_PendingQuestionMarker pins issue #1138: an explicit
// agent-authored irrlicht-question marker must register as waiting even when the
// (tail-truncated) LastAssistantText carries no question or cue — the real
// question sat earlier in a long final message and never reached the prose
// heuristic. The marker is the authoritative signal.
func TestIsWaitingForUserInput_PendingQuestionMarker(t *testing.T) {
	// The 71f27332 shape: the visible tail is a declarative sentence, so the
	// prose heuristic alone returns false — only the marker flips it to waiting.
	declarativeTail := "I can stand up the throwaway OTLP sink and drive a real claudecode session through a permission prompt via tmux to capture the payload and measure its latency."

	t.Run("marker set with declarative tail → waiting", func(t *testing.T) {
		m := &SessionMetrics{LastAssistantText: declarativeTail, PendingQuestionMarker: true}
		if !m.IsWaitingForUserInput() {
			t.Error("IsWaitingForUserInput() = false, want true when PendingQuestionMarker is set")
		}
	})

	t.Run("sanity: same tail without the marker → not waiting", func(t *testing.T) {
		m := &SessionMetrics{LastAssistantText: declarativeTail}
		if m.IsWaitingForUserInput() {
			t.Error("IsWaitingForUserInput() = true, want false for a declarative tail with no marker (guards against the marker path masking a prose regression)")
		}
	})

	t.Run("QuestionHeadline populated but no marker → not waiting", func(t *testing.T) {
		// QuestionHeadline falls back to LastAssistantText, so it is set on
		// nearly every turn; it must NOT by itself imply waiting. Only
		// PendingQuestionMarker (the real marker) does.
		m := &SessionMetrics{LastAssistantText: declarativeTail, QuestionHeadline: "some compacted headline"}
		if m.IsWaitingForUserInput() {
			t.Error("IsWaitingForUserInput() = true, want false — QuestionHeadline must not force waiting without a real marker")
		}
	})
}

// TestIsWaitingForUserInput_PendingWaitingCue pins issue #1150: a prose waiting
// cue (imperative, no marker) that sits before the trailing 200 runes is
// invisible to the tail-only scans on LastAssistantText, so the adapter parser
// scans the FULL text and carries the verdict as PendingWaitingCue. That flag
// must flip the session to waiting on its own, mirroring PendingQuestionMarker.
func TestIsWaitingForUserInput_PendingWaitingCue(t *testing.T) {
	// The tail the display kept is a declarative fragment (the cue sat earlier
	// in the long final turn), so the tail scan alone returns false — only the
	// full-text-derived flag flips it to waiting.
	declarativeTail := "…so the classifier now receives an accurate signal on every pass instead of relying on the trailing fragment that used to hide the earlier sentence."

	t.Run("cue flag set with declarative tail → waiting", func(t *testing.T) {
		m := &SessionMetrics{LastAssistantText: declarativeTail, PendingWaitingCue: true}
		if !m.IsWaitingForUserInput() {
			t.Error("IsWaitingForUserInput() = false, want true when PendingWaitingCue is set")
		}
	})

	t.Run("sanity: same tail without the flag → not waiting", func(t *testing.T) {
		m := &SessionMetrics{LastAssistantText: declarativeTail}
		if m.IsWaitingForUserInput() {
			t.Error("IsWaitingForUserInput() = true, want false for a declarative tail with no cue flag (guards against the flag path masking a prose regression)")
		}
	})
}
