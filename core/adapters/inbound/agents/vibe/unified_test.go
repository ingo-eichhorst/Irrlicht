package vibe

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/pkg/tailer"
)

// The Vibe 3.x unified-session fixture (#2188). Captured by the fleet
// orchestrator on 2026-11-29 from Vibe 3.1.5 (`uv tool install
// mistral-vibe==3.1.5`, isolated VIBE_HOME, the TUI driven in tmux with
// `vibe --trust --approval-policy ask`, model zai-glm-5-3-flash-vibe-free),
// four turns:
//
//	0000000000000001  a plain answer ("ok")
//	0000000000000015  a read-only `ls`, auto-approved
//	0000000000000042  `touch`: an approval prompt held ~4 s, then approved
//	0000000000000071  a long answer interrupted with Esc
//
// Each file is the final version of that journal segment, copied by a 0.1 s
// poller before Vibe unlinked it; every partial copy the poller took is a
// byte prefix of the committed final (checked with head -c | shasum). Only
// the journal segments and meta.json are committed: runtime-state.json lists
// environment-variable names, and checkpoint.json and chunks/ hold Vibe's
// system prompt. The capture's local paths and the username were replaced
// (/tmp/vibe3cap, "user"), so the records' record_sha256 hash chain no longer
// verifies and nothing here checks it.
const (
	fixtureSessionID = "6fa8ed43-24d0-e578-676b-b084370488a3"
	fixtureRoot      = "testdata/vibe-3.1.5"
	fixtureCWD       = "/tmp/vibe3cap/proj"
	fixtureModel     = "zai-glm-5-3-flash-vibe-free"

	seg1  = "0000000000000001"
	seg15 = "0000000000000015"
	seg42 = "0000000000000042"
	seg71 = "0000000000000071"
)

// fixtureSessionDir is the committed unified/<id>/ folder.
func fixtureSessionDir() string {
	return filepath.Join(fixtureRoot, "unified", fixtureSessionID)
}

// fixtureSegment is the committed path of one journal segment.
func fixtureSegment(seg string) string {
	return filepath.Join(fixtureSessionDir(), "journal", seg+".jsonl")
}

// fixtureLines returns a committed segment's records, one per element, each
// still ending in its newline.
func fixtureLines(t *testing.T, seg string) []string {
	t.Helper()
	b, err := os.ReadFile(fixtureSegment(seg))
	if err != nil {
		t.Fatal(err)
	}
	// Each record ends in a newline, so the split's last element is empty.
	lines := strings.SplitAfter(string(b), "\n")
	lines = lines[:len(lines)-1]
	if len(lines) == 0 {
		t.Fatalf("fixture segment %s holds no records", seg)
	}
	return lines
}

// unifiedSession lays out an empty unified/<id>/journal/ folder under a temp
// root with the fixture's meta.json beside it, and returns the journal dir.
func unifiedSession(t *testing.T) string {
	t.Helper()
	sessionDir := filepath.Join(t.TempDir(), "unified", fixtureSessionID)
	journal := filepath.Join(sessionDir, "journal")
	if err := os.MkdirAll(journal, 0o755); err != nil {
		t.Fatal(err)
	}
	meta, err := os.ReadFile(filepath.Join(fixtureSessionDir(), "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "meta.json"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	return journal
}

func appendLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l); err != nil {
			t.Fatal(err)
		}
	}
}

func tail(t *testing.T, tl *tailer.TranscriptTailer) *tailer.SessionMetrics {
	t.Helper()
	m, err := tl.TailAndProcess()
	if err != nil {
		t.Fatalf("TailAndProcess: %v", err)
	}
	return m
}

// sessionTotal is the sum of the token buckets the tailer accumulated, which
// for Vibe 3.x is the envelope's tokenUsage.totalTokens (input, cached input
// included, plus output).
func sessionTotal(m *tailer.SessionMetrics) int64 {
	return m.CumInputTokens + m.CumCacheReadTokens + m.CumOutputTokens
}

// Red-first (#2188): Vibe 3.x writes a session as rolling journal segments
// under <root>/unified/<id>/journal/<16 digits>.jsonl, and no messages.jsonl
// at all. Discovery maps a segment to the <id> folder and nothing else under
// unified/ to a session. On base sessionIDFromPath accepted only
// messages.jsonl, so a 3.x session never appeared.
func TestSessionIDFromPath_UnifiedJournalSegment(t *testing.T) {
	root := "/home/u/.vibe/logs/session"
	sessionDir := filepath.Join(root, "unified", fixtureSessionID)
	cases := []struct {
		name string
		path string
		want string
	}{
		{"committed fixture segment", fixtureSegment(seg42), fixtureSessionID},
		{"journal segment", filepath.Join(sessionDir, "journal", "0000000000000079.jsonl"), fixtureSessionID},
		{"meta.json", filepath.Join(sessionDir, "meta.json"), ""},
		{"CURRENT", filepath.Join(sessionDir, "CURRENT"), ""},
		{"generation manifest", filepath.Join(sessionDir, "generations", "0000000000000078", "manifest.json"), ""},
		{"chunk", filepath.Join(sessionDir, "chunks", "a2f2e77f.json"), ""},
		{"segment name with 15 digits", filepath.Join(sessionDir, "journal", "000000000000079.jsonl"), ""},
		{"segment name not numeric", filepath.Join(sessionDir, "journal", "000000000000007x.jsonl"), ""},
		{"jsonl beside journal/", filepath.Join(sessionDir, "0000000000000079.jsonl"), ""},
		{"journal/ outside unified/", filepath.Join(root, "other", fixtureSessionID, "journal", "0000000000000079.jsonl"), ""},
		{"2.x messages.jsonl (lock)", filepath.Join(root, "session_20260706_101952_48e134e3", "messages.jsonl"), "session_20260706_101952_48e134e3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionIDFromPath(tc.path); got != tc.want {
				t.Errorf("sessionIDFromPath(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

// currentTranscriptOf returns the Source's rolling-segment resolver, failing
// (not panicking) when the adapter declares none, as on base.
func currentTranscriptOf(t *testing.T) agent.CurrentTranscriptFunc {
	t.Helper()
	s, ok := Source().(agent.FilesUnderRoot)
	if !ok {
		t.Fatalf("Source() = %T, want agent.FilesUnderRoot", Source())
	}
	if s.CurrentTranscript == nil {
		t.Fatal("the vibe Source declares no CurrentTranscript, so a 3.x segment's Remove ends the session (#2187)")
	}
	return s.CurrentTranscript
}

// Red-first (#2188): the Source declares #2187's resolver, which names the
// newest journal segment still on disk, also when asked about one that has
// just been unlinked. Vibe 3.1.5 keeps two segments at a time (measured in the
// capture: the poller saw 0001 → 0015 → 0042 → 0071 → 0079, and the final
// snapshot held 0071 and 0079), so the newest is never the only one.
func TestCurrentTranscript_NamesNewestSegment(t *testing.T) {
	resolve := currentTranscriptOf(t)
	journal := unifiedSession(t)
	older := filepath.Join(journal, seg71+".jsonl")
	newer := filepath.Join(journal, "0000000000000079.jsonl")
	appendLines(t, older, "{}\n")
	appendLines(t, newer)

	if got := resolve(older); got != newer {
		t.Errorf("resolve(older segment) = %q, want the newest %q", got, newer)
	}
	if got := resolve(newer); got != newer {
		t.Errorf("resolve(newest segment) = %q, want itself", got)
	}
	if err := os.Remove(older); err != nil {
		t.Fatal(err)
	}
	if got := resolve(older); got != newer {
		t.Errorf("resolve(unlinked segment) = %q, want the newest %q", got, newer)
	}
	// A file that is not a segment never counts as one.
	appendLines(t, filepath.Join(journal, "9999999999999999.tmp"), "{}\n")
	if got := resolve(older); got != newer {
		t.Errorf("resolve with a non-segment sibling = %q, want %q", got, newer)
	}
	if err := os.RemoveAll(filepath.Dir(journal)); err != nil {
		t.Fatal(err)
	}
	if got := resolve(newer); got != "" {
		t.Errorf("resolve after the session folder is gone = %q, want \"\" (the session ends)", got)
	}
}

// Lock (#2188): the resolver answers "" for every path that is not a 3.x
// journal segment. The opt-in is per adapter, so 2.x sessions get the
// detector's segment handling too; this is what keeps a 2.x messages.jsonl
// Remove ending its session, even with a newer sibling on disk.
func TestCurrentTranscript_IgnoresNonSegments(t *testing.T) {
	resolve := currentTranscriptOf(t)
	dir := filepath.Join(t.TempDir(), "session_20260706_101952_48e134e3")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(dir, transcriptFilename)
	appendLines(t, legacy, "{}\n")
	appendLines(t, filepath.Join(dir, "0000000000000001.jsonl"), "{}\n")
	for _, p := range []string{legacy, filepath.Join(dir, "meta.json"), "", "/"} {
		if got := resolve(p); got != "" {
			t.Errorf("resolve(%q) = %q, want \"\"", p, got)
		}
	}
}

// segmentWant is what one fixture segment, read on its own by a fresh parser,
// must report: the session's state at the segment's end, as Vibe's own
// envelope gives it.
type segmentWant struct {
	seg string
	// input, cached and output are the envelope's last session.tokenUsage —
	// SESSION totals, not the segment's own use (#2191's metrics contract).
	input, cached, output int64
	// context is the last envelope's contextUsage.totalTokens.
	context int64
}

var fixtureSegments = []segmentWant{
	{seg1, 10743, 6912, 3, 10746},
	{seg15, 32420, 25344, 79, 10967},
	{seg42, 54509, 43776, 185, 11129},
	// The interrupted turn adds no usage: its completion was discarded, and
	// the envelope keeps the previous total (54694, matching Vibe's own exit
	// line in the capture).
	{seg71, 54509, 43776, 185, 11129},
}

// Red-first (#2188): each committed segment, read on its own by a fresh parser
// as the daemon reads the segment it follows, ends on the turn end and reports
// the session's totals, cwd and model. Cached input sits inside inputTokens
// (every envelope has totalTokens = inputTokens + outputTokens), so it is
// split out as cache reads the way codex's cached_tokens are.
func TestUnifiedParser_FixtureSegmentsReportSessionTotals(t *testing.T) {
	for _, w := range fixtureSegments {
		t.Run(w.seg, func(t *testing.T) {
			m := tail(t, tailer.NewTranscriptTailer(fixtureSegment(w.seg), &Parser{}, AdapterName))
			want := segmentReport{
				lastEvent: "turn_done", // the idle envelope ends every segment
				input:     w.input - w.cached, cacheRead: w.cached, output: w.output,
				context: w.context,
				cwd:     fixtureCWD, model: tailer.NormalizeModelName(fixtureModel),
			}
			if got := reportOf(m); got != want {
				t.Errorf("segment report = %+v\nwant              %+v", got, want)
			}
			if got, total := sessionTotal(m), w.input+w.output; got != total {
				t.Errorf("session total = %d, want the envelope's totalTokens %d", got, total)
			}
		})
	}
}

// segmentReport is what one segment's tailer reports at its end, compared as
// a whole so every field is checked on every segment.
type segmentReport struct {
	lastEvent                string
	input, cacheRead, output int64
	context                  int64
	cwd, model               string
	toolOpen, promptOpen     bool
}

func reportOf(m *tailer.SessionMetrics) segmentReport {
	return segmentReport{
		lastEvent: m.LastEventType,
		input:     m.CumInputTokens, cacheRead: m.CumCacheReadTokens, output: m.CumOutputTokens,
		context: m.TotalTokens,
		cwd:     m.LastCWD, model: m.ModelName,
		toolOpen: m.HasOpenToolCall, promptOpen: m.TranscriptPermissionPending,
	}
}

// Red-first (#2188 second review): the text the parser takes from 3.x message
// entries — the user's prompt and the assistant's answer, content[] text
// blocks — reaches the tailer. Segment 0001's prompt becomes the session's
// first-prompt summary and its answer the last answer; segment 0015's answer
// is the one after the tool call.
func TestUnifiedParser_FixtureMessageText(t *testing.T) {
	for _, tc := range []struct {
		seg, prompt, answer string
	}{
		{seg1, "Reply with exactly the word: ok", "ok"},
		{seg15, "Use the bash tool to run exactly this command: ls -la", "notes.txt"},
	} {
		t.Run(tc.seg, func(t *testing.T) {
			m := tail(t, tailer.NewTranscriptTailer(fixtureSegment(tc.seg), &Parser{}, AdapterName))
			if !strings.HasPrefix(m.FirstUserText, tc.prompt) {
				t.Errorf("FirstUserText = %q, want the turn's prompt %q…", m.FirstUserText, tc.prompt)
			}
			if !strings.Contains(m.LastAssistantText, tc.answer) {
				t.Errorf("LastAssistantText = %q, want the turn's answer (containing %q)", m.LastAssistantText, tc.answer)
			}
		})
	}
}

// replayStep is one point in a segment's replay: after the record with this
// sequence number has been read, the metrics must satisfy check.
type replayStep struct {
	afterSeq int
	what     string
	check    func(*tailer.SessionMetrics) bool
}

// replayIncrementally appends a fixture segment's records one at a time to a
// live segment file and runs a tailer pass after each, as the daemon does on
// every write, checking each step once its record has been read.
func replayIncrementally(t *testing.T, seg string, steps []replayStep) {
	t.Helper()
	path := filepath.Join(unifiedSession(t), seg+".jsonl")
	appendLines(t, path)
	tl := tailer.NewTranscriptTailer(path, &Parser{}, AdapterName)
	first := firstSequence(t, seg)
	next := 0
	for i, line := range fixtureLines(t, seg) {
		appendLines(t, path, line)
		m := tail(t, tl)
		for next < len(steps) && steps[next].afterSeq == first+i {
			if !steps[next].check(m) {
				t.Errorf("after record %d: want %s (LastEventType %q, prompt open %v, tool open %v)",
					first+i, steps[next].what, m.LastEventType, m.TranscriptPermissionPending, m.HasOpenToolCall)
			}
			next++
		}
	}
	if next != len(steps) {
		t.Fatalf("only %d of %d steps were reached — a step names a sequence the segment does not hold", next, len(steps))
	}
}

// firstSequence is the first record number of a segment, which its name
// carries.
func firstSequence(t *testing.T, seg string) int {
	t.Helper()
	n, err := strconv.Atoi(seg)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Red-first (#2188): the approval turn, replayed one record at a time. The
// journal never shows a `blocked` status (measured): the prompt is the
// callback_registered record of kind approval (51), released by its
// callback_resolved (52), while the tool effect stays open from its append
// (50) to its settled replace (59).
func TestUnifiedParser_ApprovalTurnOpensAndReleasesThePrompt(t *testing.T) {
	isWorking := func(m *tailer.SessionMetrics) bool {
		return m.LastEventType != "" && m.LastEventType != "turn_done" && !m.TranscriptPermissionPending
	}
	replayIncrementally(t, seg42, []replayStep{
		{42, "the turn has started (command_reserved turn/start)", isWorking},
		{44, "the user message", func(m *tailer.SessionMetrics) bool { return m.LastEventType == "user_message" }},
		{50, "the bash tool open", func(m *tailer.SessionMetrics) bool { return m.HasOpenToolCall && isWorking(m) }},
		{51, "the approval prompt open", func(m *tailer.SessionMetrics) bool { return m.TranscriptPermissionPending }},
		{52, "the prompt released", isWorking},
		{59, "the tool settled", func(m *tailer.SessionMetrics) bool { return !m.HasOpenToolCall && isWorking(m) }},
		{69, "the turn end", func(m *tailer.SessionMetrics) bool { return m.LastEventType == "turn_done" }},
		{70, "the turn end kept past the receipt", func(m *tailer.SessionMetrics) bool { return m.LastEventType == "turn_done" }},
	})
}

// Red-first (#2188): an Esc interrupt ends as idle with latestTurn.status
// "interrupted" (measured), which is a turn end, not a failure. Its assistant
// text was discarded by Vibe and is not the session's last answer.
func TestUnifiedParser_InterruptEndsTheTurnWithoutError(t *testing.T) {
	tl := tailer.NewTranscriptTailer(fixtureSegment(seg71), &Parser{}, AdapterName)
	m := tail(t, tl)
	if m.LastEventType != "turn_done" {
		t.Fatalf("LastEventType = %q, want turn_done", m.LastEventType)
	}
	if m.SessionError != nil {
		t.Errorf("SessionError = %+v, want none: an interrupt is not a failure", m.SessionError)
	}
	if strings.Contains(m.LastAssistantText, "Lighthouses") || strings.Contains(m.LastAssistantText, "Pharos") {
		t.Errorf("LastAssistantText = %q, want the discarded essay left out", m.LastAssistantText)
	}
}

// Red-first (#2188, #2191's carried-over measurement): every segment of the
// first capture opens a turn and starts with command_reserved (turn/start), and
// the poller's first non-empty copy of each already held four records. (A
// segment that rolls mid-turn starts otherwise; see
// TestUnifiedParser_MidTurnSegment.) A 0.1 s poll cannot rule
// out a pass that sees only the first line or two, and #2191 found that a pass
// over a segment whose lines the parser all skips erases LastEventType. So the
// first record is not skipped: a pass over a one- or two-record prefix of any
// segment reads a turn start.
func TestUnifiedParser_SegmentPrefixIsNeverAllSkipped(t *testing.T) {
	for _, seg := range []string{seg1, seg15, seg42, seg71} {
		lines := fixtureLines(t, seg)
		for _, n := range []int{1, 2} {
			path := filepath.Join(unifiedSession(t), seg+".jsonl")
			appendLines(t, path, lines[:n]...)
			m := tail(t, tailer.NewTranscriptTailer(path, &Parser{}, AdapterName))
			if m.LastEventType == "" || m.LastEventType == "turn_done" {
				t.Errorf("segment %s, %d-record prefix: LastEventType = %q, want a turn start", seg, n, m.LastEventType)
			}
		}
	}
}

// Red-first (#2188): a daemon restart resumes a segment's tailer at its saved
// offset with the session totals it had counted. The parser's high-water mark
// is restored with them (as codex's cumulative cursor is), or the first
// envelope after the restart adds the whole session total a second time. This
// restores the parser's own state; it is not the seeding from
// projection-state.json that #2191's contract rules out.
func TestUnifiedParser_RestartMidSegmentDoesNotDoubleCount(t *testing.T) {
	lines := fixtureLines(t, seg15)
	path := filepath.Join(unifiedSession(t), seg15+".jsonl")
	// Through record 23: the second envelope, 21532 tokens.
	appendLines(t, path, lines[:9]...)
	before := tailer.NewTranscriptTailer(path, &Parser{}, AdapterName)
	if got := sessionTotal(tail(t, before)); got != 21532 {
		t.Fatalf("session total before the restart = %d, want 21532", got)
	}
	ledger := before.GetLedgerState()

	appendLines(t, path, lines[9:]...)
	after := tailer.NewTranscriptTailer(path, &Parser{}, AdapterName)
	after.SetLedgerState(ledger)
	if got := sessionTotal(tail(t, after)); got != 32499 {
		t.Fatalf("session total after the restart = %d, want the envelope's 32499 (not counted twice)", got)
	}
}

// Measurement (#2188): elapsed time. The tailer measures it from the earliest
// event timestamp it reads, and each segment gets a tailer of its own, so read
// from journal times alone it would restart at every turn. The turn's user
// message is stamped with the envelope's session.createdAt instead, so a
// segment's elapsed time runs from the session's creation: for the third turn
// (0042) from createdAt 1795962606346 to its idle envelope at 1795962663358,
// 57 s, where the segment's own first event gives 18 s.
func TestUnifiedParser_ElapsedTimeRunsFromSessionCreation(t *testing.T) {
	m := tail(t, tailer.NewTranscriptTailer(fixtureSegment(seg42), &Parser{}, AdapterName))
	if want := time.UnixMilli(1795962606346); !m.SessionStartAt.Equal(want) {
		t.Errorf("SessionStartAt = %v, want session.createdAt %v", m.SessionStartAt, want)
	}
	if m.ElapsedSeconds != 57 {
		t.Errorf("ElapsedSeconds = %d, want 57 (createdAt to the turn end)", m.ElapsedSeconds)
	}
}

// Red-first (#2188, one sample + source constant): Vibe 3.1.5 keeps a
// subagent's session as a store of its own, unified/child-<24 hex>/ (measured
// once: child-d21b4c8ff71a3c91b862ce47, with CURRENT, generations/, chunks/ and
// a journal/ that rolls like the parent's, and no meta.json; source:
// vibe/app_server/_storage_usage/attribution.py:46, _CHILD_PREFIX = "child-").
// The child runs inside the parent's process, so as a top-level session it
// had no cwd or model and, bound to the parent's PID, would evict the parent
// through same-PID dedup. Subagents are a non-goal here, so a child store
// mints no session and the resolver never names one of its segments.
func TestUnifiedChildStoreIsNotASession(t *testing.T) {
	child := filepath.Join(t.TempDir(), "unified", "child-d21b4c8ff71a3c91b862ce47", "journal")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	older := filepath.Join(child, "0000000000000037.jsonl")
	newer := filepath.Join(child, "0000000000000068.jsonl")
	appendLines(t, older, "{}\n")
	appendLines(t, newer)

	if got := sessionIDFromPath(older); got != "" {
		t.Errorf("sessionIDFromPath(child segment) = %q, want \"\" (no session for a subagent store)", got)
	}
	if got := currentTranscriptOf(t)(older); got != "" {
		t.Errorf("resolver(child segment) = %q, want \"\"", got)
	}
	if got := sessionIDFromPath(fixtureSegment(seg1)); got != fixtureSessionID {
		t.Errorf("sessionIDFromPath(top-level segment) = %q, want %q kept", got, fixtureSessionID)
	}
}

// The second capture (Vibe 3.1.5, 2026-11-30): a turn that delegated to a
// subagent rolled the parent's journal several times while it ran
// (0001 → 0027 → 0030 → 0040 → 0042 → 0060 within 3 s; only 0042 → 0060 was
// the turn end), so a segment does not start a turn. Segment 0042 starts with
// action_result and core_input, carries running envelopes, and ends on the
// idle envelope and its receipt.
const subagentFixtureRoot = "testdata/vibe-3.1.5-subagent/unified"

func subagentSegment(session, seg string) string {
	return filepath.Join(subagentFixtureRoot, session, "journal", seg+".jsonl")
}

// Lock (#2188): a fresh parser on a segment that rolled mid-turn — the common
// case whenever a subagent or a hook runs — reads the turn's activity from its
// first envelope on, then its end, and reports session totals from that first
// envelope (71996 tokens, the session's use so far), not the segment's own.
// The two leading records are skipped, so a pass over only them leaves no
// event at all; the detector then keeps the session's state (a working one
// stays working: ClassifyStateOnEvidence discards an evidence-free verdict).
func TestUnifiedParser_MidTurnSegment(t *testing.T) {
	lines := func() []string {
		b, err := os.ReadFile(subagentSegment("b82ca26f-b8d0-c8a1-54b8-192374a89fe1", "0000000000000042"))
		if err != nil {
			t.Fatal(err)
		}
		recs := strings.SplitAfter(string(b), "\n")
		return recs[:len(recs)-1]
	}()
	path := filepath.Join(unifiedSession(t), "0000000000000042.jsonl")
	appendLines(t, path)
	tl := tailer.NewTranscriptTailer(path, &Parser{}, AdapterName)

	appendLines(t, path, lines[:2]...) // action_result, core_input
	if m := tail(t, tl); m.LastEventType != "" {
		t.Fatalf("after the two leading records: LastEventType = %q, want none (both skipped)", m.LastEventType)
	}
	appendLines(t, path, lines[2]) // the first running envelope
	m := tail(t, tl)
	if m.LastEventType != "assistant_message" || sessionTotal(m) != 71996 {
		t.Fatalf("after the first envelope: LastEventType %q, total %d; want activity and the session's 71996",
			m.LastEventType, sessionTotal(m))
	}
	appendLines(t, path, lines[3:]...) // through the idle envelope and its receipt
	m = tail(t, tl)
	if m.LastEventType != "turn_done" || sessionTotal(m) != 84985 {
		t.Fatalf("at the segment's end: LastEventType %q, total %d; want turn_done and the session's 84985",
			m.LastEventType, sessionTotal(m))
	}
}

// The segment Vibe opens at a turn end is not always empty (#2188, second
// capture). In a plain session (3c53f235…) its first record, written about 1 s
// after the roll, is an idle envelope that only sets the session's title. A
// fresh parser skips it (#2334; it read as a second turn end before) and still
// counts its totals.
func TestUnifiedParser_PostTurnSegmentOpensWithTheTitleRecord(t *testing.T) {
	m := tail(t, tailer.NewTranscriptTailer(
		subagentSegment("3c53f235-2558-1fcc-5cb8-2061bf37a916", "0000000000000015"), &Parser{}, AdapterName))
	if m.LastEventType != "" || !m.NoSubstantiveActivity || sessionTotal(m) != 10841 {
		t.Fatalf("LastEventType %q (nothing but skipped records: %v), total %d; want none, true and the session's 10841",
			m.LastEventType, m.NoSubstantiveActivity, sessionTotal(m))
	}
}
