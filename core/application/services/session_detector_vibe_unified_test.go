package services_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/vibe"
	gitadapter "irrlicht/core/adapters/outbound/git"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// Issue #2188: Vibe 3.x sessions, driven through the session detector with the
// real vibe registration — its parser, its rolling-segment resolver — over the
// Vibe 3.1.5 capture committed in the vibe package's testdata (provenance in
// core/adapters/inbound/agents/vibe/unified_test.go). The detector side of the
// rolling segments is #2187's; these tests are what that contract looks like
// with the first adapter that declares it.

const (
	vibeFixtureID   = "6fa8ed43-24d0-e578-676b-b084370488a3"
	vibeFixtureRoot = "../../adapters/inbound/agents/vibe/testdata/vibe-3.1.5/unified/" + vibeFixtureID

	vibeSeg1  vibeSegment = "0000000000000001"
	vibeSeg15 vibeSegment = "0000000000000015"
	vibeSeg42 vibeSegment = "0000000000000042"
	vibeSeg71 vibeSegment = "0000000000000071"
	vibeSeg79 vibeSegment = "0000000000000079" // opened empty at the last turn end

	// The envelope's session.tokenUsage.totalTokens at the end of the first
	// turn (segment 0001), the second (0015), and the session (54694, which
	// matched Vibe's own exit line in the capture).
	vibeTurn1Total = 10746
	vibeTurn2Total = 32499
	vibeFinalTotal = 54694
)

// vibeSegment names one journal segment by its file name's stem: the
// 16-digit sequence number of its first record.
type vibeSegment string

// first is the sequence number of the segment's first record.
func (s vibeSegment) first(t *testing.T) int {
	t.Helper()
	n, err := strconv.Atoi(string(s))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// vibeAgents is the one adapter these tests register, as main.go registers agents.All().
func vibeAgents() []agent.Agent { return []agent.Agent{vibe.Agent()} }

// vibeFixture is one Vibe 3.x session laid out as unified/<id>/ under a temp
// root, with the capture's meta.json beside its journal/ — its working
// directory pointed at a folder that exists, since the capture's does not.
type vibeFixture struct {
	t        *testing.T
	vibeHome string // what VIBE_HOME would be for this session's folder
	journal  string
	cwd      string
	pid      int
	tw       *mockAgentWatcher
	repo     *mockRepo
	rec      *mockRecorder
	det      *services.SessionDetector // set by start
	// tracer, when a test sets it, records a line for every pass.
	tracer outbound.DecisionTracer
	// listDelay makes the detector's ListAll calls slow, and the startup
	// re-evaluation, which begins with one, late. Zero except in start's own
	// test.
	listDelay time.Duration
}

// slowListRepo is a mockRepo whose ListAll takes delay longer.
type slowListRepo struct {
	*mockRepo
	delay time.Duration
}

func (r slowListRepo) ListAll() ([]*session.SessionState, error) {
	time.Sleep(r.delay)
	return r.mockRepo.ListAll()
}

func newVibeFixture(t *testing.T) *vibeFixture {
	t.Helper()
	// Resolved, because the hook receiver hands on resolved paths and macOS's
	// temp directory sits behind a symlink.
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sessionDir := filepath.Join(home, "logs", "session", "unified", vibeFixtureID)
	journal := filepath.Join(sessionDir, "journal")
	if err := os.MkdirAll(journal, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &vibeFixture{
		t: t, vibeHome: home, journal: journal, cwd: t.TempDir(), pid: os.Getpid(),
		tw:   newMockAgentWatcher().withIdentity(agent.Identity{Name: vibe.AdapterName}),
		repo: newMockRepo(),
		rec:  &mockRecorder{},
	}
	f.writeMeta()
	return f
}

// writeMeta copies the capture's meta.json beside the journal, with its
// working directory moved to f.cwd.
func (f *vibeFixture) writeMeta() {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join(vibeFixtureRoot, "meta.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		f.t.Fatal(err)
	}
	meta["environment"] = map[string]any{"working_directory": f.cwd}
	out, err := json.Marshal(meta)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.journal), "meta.json"), out, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// vibeRecords returns a committed segment's records, each ending in its
// newline.
func vibeRecords(t *testing.T, seg vibeSegment) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(vibeFixtureRoot, "journal", string(seg)+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Each record ends in a newline, so the split's last element is empty.
	recs := strings.SplitAfter(string(b), "\n")
	return recs[:len(recs)-1]
}

func (f *vibeFixture) segment(seg vibeSegment) string {
	return filepath.Join(f.journal, string(seg)+".jsonl")
}

// write creates segment seg holding the given records (none = a zero-byte
// segment, as Vibe creates the next one at a turn end).
func (f *vibeFixture) write(seg vibeSegment, records ...string) string {
	f.t.Helper()
	p := f.segment(seg)
	if err := os.WriteFile(p, []byte(strings.Join(records, "")), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// appendThrough appends seg's records from the file's current end up to and
// including the record with sequence number last, and sends the activity
// event the write produces.
func (f *vibeFixture) appendThrough(seg vibeSegment, last int) {
	f.t.Helper()
	recs := vibeRecords(f.t, seg)
	first := seg.first(f.t)
	have := f.recordsOn(seg)
	upto := last - first + 1
	if upto > len(recs) || upto < have {
		f.t.Fatalf("segment %s holds records %d..%d, cannot append through %d", seg, first, first+len(recs)-1, last)
	}
	for _, r := range recs[have:upto] {
		appendTranscriptLine(f.t, f.segment(seg), r)
	}
	f.send(agent.EventActivity, seg)
}

// recordsOn counts the records written to segment seg so far.
func (f *vibeFixture) recordsOn(seg vibeSegment) int {
	f.t.Helper()
	b, err := os.ReadFile(f.segment(seg))
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// size is segment seg's size on disk.
func (f *vibeFixture) size(seg vibeSegment) int64 {
	f.t.Helper()
	fi, err := os.Stat(f.segment(seg))
	if err != nil {
		f.t.Fatal(err)
	}
	return fi.Size()
}

func (f *vibeFixture) unlink(seg vibeSegment) {
	f.t.Helper()
	if err := os.Remove(f.segment(seg)); err != nil {
		f.t.Fatal(err)
	}
}

// seed stores the session in state on segment seg, bound to a live PID.
func (f *vibeFixture) seed(state string, seg vibeSegment, m *session.SessionMetrics) {
	f.repo.states[vibeFixtureID] = &session.SessionState{
		SessionID: vibeFixtureID, Adapter: vibe.AdapterName, State: state, CWD: f.cwd,
		PID: f.pid, TranscriptPath: f.segment(seg), Metrics: m,
	}
}

// start runs a detector wired as startup_detector.go wires one for the vibe adapter:
// its parser in the real metrics adapter, and its rolling-segment resolver
// projected by agents.CurrentTranscripts (so the registration is what is
// under test, not a resolver the test supplies).
//
// It returns once Run's startup re-evaluation is done and its event loop is
// handling events, so a test's writes are read by the pass their event starts.
// The re-evaluation reads the transcript too, but by design never moves a
// session to working (seedReevaluateOne). A re-evaluation that landed between
// two appended records took the turn start, and the pass was left with a
// core_input record alone, which the parser skips: the session stayed ready.
func (f *vibeFixture) start() {
	f.t.Helper()
	f.t.Setenv("HOME", f.t.TempDir()) // the metrics ledgers land under $HOME
	det := services.NewSessionDetector([]inbound.Watcher{f.tw}, services.SessionDetectorDeps{
		PW: newMockProcessWatcher(), Repo: slowListRepo{f.repo, f.listDelay}, Log: &mockLogger{}, Git: &mockGit{},
		Metrics:            metrics.New(metrics.Registry{Parsers: agents.Parsers(vibeAgents())}),
		Version:            "test",
		CurrentTranscripts: agents.CurrentTranscripts(vibeAgents()),
	})
	det.SetRecorder(f.rec)
	if f.tracer != nil {
		det.SetDecisionTracer(f.tracer)
	}
	f.det = det
	runDetector(f.t, det)
	f.barrier()
}

func (f *vibeFixture) send(typ agent.EventType, seg vibeSegment) {
	f.tw.ch <- agent.Event{Type: typ, SessionID: vibeFixtureID, TranscriptPath: f.segment(seg)}
}

// barrier is vibeBarrier for this fixture.
func (f *vibeFixture) barrier() {
	f.t.Helper()
	vibeBarrier(f.t, f.tw, f.repo)
}

// vibeBarrier returns once every event sent before it has been handled, observed
// through a second session minted by a later event (see segmentFixture's).
func vibeBarrier(t *testing.T, tw *mockAgentWatcher, repo *mockRepo) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "unified", "barrier", "journal")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "0000000000000001.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sid := "barrier-" + filepath.Base(t.TempDir())
	tw.ch <- agent.Event{Type: agent.EventNewSession, SessionID: sid, TranscriptPath: p}
	if !pollUntil(rotationDeadline, func() bool {
		_, err := repo.Load(sid)
		return err == nil
	}) {
		t.Fatal("the barrier session was never created, so nothing shows the earlier events were handled")
	}
}

// rotate does what Vibe 3.1.5 does at a turn end (measured): it creates the
// next, empty segment, and unlinks the one before the segment just finished,
// so two segments stay on disk.
func (f *vibeFixture) rotate(next, unlink vibeSegment) {
	f.t.Helper()
	f.write(next)
	f.send(agent.EventNewSession, next)
	if unlink != "" {
		f.unlink(unlink)
		f.send(agent.EventRemoved, unlink)
	}
	f.barrier()
}

func (f *vibeFixture) load() *session.SessionState {
	f.t.Helper()
	s, err := f.repo.Load(vibeFixtureID)
	if err != nil {
		f.t.Fatalf("session %s disappeared: %v", vibeFixtureID, err)
	}
	return s
}

func (f *vibeFixture) awaitStored(what string, cond func(*session.SessionState) bool) *session.SessionState {
	f.t.Helper()
	var s *session.SessionState
	if !pollUntil(rotationDeadline, func() bool {
		got, err := f.repo.Load(vibeFixtureID)
		if err != nil {
			return false
		}
		s = got
		return cond(s)
	}) {
		f.t.Fatalf("after %v: %s never held (last stored %s, transitions %v)", rotationDeadline, what, describeVibe(s), f.states())
	}
	return s
}

func (f *vibeFixture) awaitState(want string) {
	f.t.Helper()
	f.awaitStored("state "+want, func(s *session.SessionState) bool { return s.State == want })
}

// describeVibe summarizes a stored session for a failure message.
func describeVibe(s *session.SessionState) string {
	if s == nil {
		return "nothing"
	}
	if s.Metrics == nil {
		return fmt.Sprintf("state %q, no metrics", s.State)
	}
	m := s.Metrics
	return fmt.Sprintf("state %q, last event %q, prompt open %v, tool open %v, total %d",
		s.State, m.LastEventType, m.TranscriptPermissionPending, m.HasOpenToolCall, vibeSessionTotal(s))
}

// states is the session's recorded state transitions, in order.
func (f *vibeFixture) states() []string {
	var out []string
	for _, ev := range f.rec.snapshot() {
		if ev.SessionID == vibeFixtureID && ev.Kind == lifecycle.KindStateTransition {
			out = append(out, ev.NewState)
		}
	}
	return out
}

func (f *vibeFixture) removed() []lifecycle.Event {
	var out []lifecycle.Event
	for _, ev := range f.rec.snapshot() {
		if ev.SessionID == vibeFixtureID && ev.Kind == lifecycle.KindTranscriptRemoved {
			out = append(out, ev)
		}
	}
	return out
}

// vibeSessionTotal is the session's token total as the detector holds it.
func vibeSessionTotal(s *session.SessionState) int64 {
	if s.Metrics == nil {
		return 0
	}
	return s.Metrics.CumInputTokens + s.Metrics.CumCacheReadTokens + s.Metrics.CumOutputTokens
}

// Guard for the fixture itself: start returns only after the startup
// re-evaluation, here made late, has read the transcript. No event is sent, so
// nothing else could have stored segment 0001's total. Without the wait,
// NewSegmentPrefixReadsAsTurnStart failed now and then ("state working never
// held"). vibe-unified-mutations_test.sh row 13 removes the wait.
func TestVibeFixture_StartWaitsForTheStartupReevaluation(t *testing.T) {
	f := newVibeFixture(t)
	f.write(vibeSeg1, vibeRecords(t, vibeSeg1)...)
	f.seed(session.StateReady, vibeSeg1, nil)
	f.listDelay = 100 * time.Millisecond
	f.start()
	if got := vibeSessionTotal(f.load()); got != vibeTurn1Total {
		t.Fatalf("total once start returned = %d, want %d: start did not wait for the startup re-evaluation", got, vibeTurn1Total)
	}
}

// Red-first (#2188): the capture's four turns, written segment by segment as
// Vibe wrote them, with the rotation at each turn end, read through the
// detector. The session goes working → ready for the plain answer and the
// auto-approved `ls`, working → waiting → working → ready across the approval
// prompt, and working → ready for the interrupted turn, ending on the newest
// segment with the session's tokens, model and working directory, and no
// transcript_removed for any of the three segments Vibe unlinked on the way.
// On base the parser skips every 3.x record, so the session never leaves ready.
func TestSessionDetector_VibeUnified_FixtureReplaysStateTransitions(t *testing.T) {
	f := newVibeFixture(t)
	f.write(vibeSeg1)
	f.seed(session.StateReady, vibeSeg1, nil)
	f.start()

	f.appendThrough(vibeSeg1, 3) // turn/start, the user message
	f.awaitState(session.StateWorking)
	f.appendThrough(vibeSeg1, 14)
	f.awaitState(session.StateReady)

	f.rotate(vibeSeg15, "")
	f.appendThrough(vibeSeg15, 23) // the ls tool is open
	f.awaitState(session.StateWorking)
	f.appendThrough(vibeSeg15, 41)
	f.awaitState(session.StateReady)

	f.rotate(vibeSeg42, vibeSeg1)
	f.appendThrough(vibeSeg42, 50) // the touch tool is open
	f.awaitState(session.StateWorking)
	f.appendThrough(vibeSeg42, 51) // the approval prompt
	f.awaitState(session.StateWaiting)
	f.appendThrough(vibeSeg42, 66) // approved, the tool ran, the answer is being written
	// The pass that reads the approval's resolution publishes working at
	// once: the #1366 waiting-exit dwell (6 s) does not hold an exit decided
	// on a pass whose transcript recorded the answer (#2205), so this awaits
	// within rotationDeadline (5 s), which the dwell alone would outlast.
	f.awaitState(session.StateWorking)
	f.appendThrough(vibeSeg42, 70)
	f.awaitState(session.StateReady)

	f.rotate(vibeSeg71, vibeSeg15)
	f.appendThrough(vibeSeg71, 73)
	f.awaitState(session.StateWorking)
	f.appendThrough(vibeSeg71, 78) // Esc: idle, latestTurn interrupted
	f.awaitState(session.StateReady)

	want := []string{
		session.StateWorking, session.StateReady, // the plain answer
		session.StateWorking, session.StateReady, // the auto-approved ls
		session.StateWorking, session.StateWaiting, // the approval prompt
		session.StateWorking, session.StateReady, // approved, ran, answered
		session.StateWorking, session.StateReady, // the interrupted turn
	}
	if got := f.states(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("state transitions = %v, want %v", got, want)
	}
	s := f.awaitStored("the session total", func(s *session.SessionState) bool { return vibeSessionTotal(s) == vibeFinalTotal })
	if s.TranscriptPath != f.segment(vibeSeg71) {
		t.Errorf("transcript = %q, want the newest segment %q", s.TranscriptPath, f.segment(vibeSeg71))
	}
	if s.Metrics.ModelName != tailer.NormalizeModelName("zai-glm-5-3-flash-vibe-free") {
		t.Errorf("model = %q, want meta.json's active_model", s.Metrics.ModelName)
	}
	if s.CWD != f.cwd {
		t.Errorf("cwd = %q, want meta.json's working_directory %q", s.CWD, f.cwd)
	}
	if got := f.removed(); len(got) != 0 {
		t.Errorf("recorded %d transcript_removed event(s) for unlinked segments, want none: %+v", len(got), got)
	}
}

// Red-first (#2188, #2191's metrics contract): two segments of one session,
// each read by its own fresh parser across the detector's segment switch,
// report the same session total as one parser over both segments unrolled
// into one file. Each segment's parser reports session totals because it
// starts its high-water mark at zero; a parser that seeded the mark from the
// segment's first envelope would report only the second turn's use.
func TestSessionDetector_VibeUnified_RolledSegmentsReportUnrolledTotals(t *testing.T) {
	unrolledDir := filepath.Join(t.TempDir(), "unified", vibeFixtureID, "journal")
	if err := os.MkdirAll(unrolledDir, 0o755); err != nil {
		t.Fatal(err)
	}
	unrolled := filepath.Join(unrolledDir, string(vibeSeg1)+".jsonl")
	all := append(vibeRecords(t, vibeSeg1), vibeRecords(t, vibeSeg15)...)
	if err := os.WriteFile(unrolled, []byte(strings.Join(all, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := tailer.NewTranscriptTailer(unrolled, agents.Parsers(vibeAgents())[vibe.AdapterName](), vibe.AdapterName).TailAndProcess()
	if err != nil {
		t.Fatal(err)
	}
	unrolledTotal := m.CumInputTokens + m.CumCacheReadTokens + m.CumOutputTokens
	if unrolledTotal != vibeTurn2Total {
		t.Fatalf("unrolled total = %d, want the envelope's %d", unrolledTotal, vibeTurn2Total)
	}

	f := newVibeFixture(t)
	f.write(vibeSeg1, vibeRecords(t, vibeSeg1)...)
	f.seed(session.StateWorking, vibeSeg1, nil)
	f.start()
	f.send(agent.EventActivity, vibeSeg1)
	f.awaitStored("segment 0001's total", func(s *session.SessionState) bool { return vibeSessionTotal(s) == vibeTurn1Total })

	f.rotate(vibeSeg15, "")
	if got := vibeSessionTotal(f.load()); got != vibeTurn1Total {
		t.Fatalf("total across the rotation = %d, want %d kept while segment 0015 is empty", got, vibeTurn1Total)
	}
	f.appendThrough(vibeSeg15, 41)
	s := f.awaitStored("a pass read all of segment 0015", func(s *session.SessionState) bool {
		return s.LastTranscriptSize == f.size(vibeSeg15)
	})
	if got := vibeSessionTotal(s); got != unrolledTotal {
		t.Fatalf("rolled total = %d, want the unrolled %d", got, unrolledTotal)
	}
}

// Measurement (#2188, carried over from #2191): what Vibe writes first into a
// new segment that opens a turn. Every such segment of the capture starts command_reserved
// (turn/start), core_input, projection_delta; the poller's first non-empty
// copy of each held four records, but a 0.1 s poll cannot rule out a pass
// over only the first one or two. #2191 skips the metrics pass for a zero-byte
// segment only, and a pass whose lines the parser all skips erases
// LastEventType. Here a ready session rotated onto 0015 sees only the first
// one or two records of the next turn: the turn start is read (LastEventType
// is not erased) and the session goes working, as the user's prompt says.
func TestSessionDetector_VibeUnified_NewSegmentPrefixReadsAsTurnStart(t *testing.T) {
	for _, last := range []int{15, 16} {
		t.Run(strings.Repeat("I", last-14)+" record(s)", func(t *testing.T) {
			f := newVibeFixture(t)
			f.write(vibeSeg1, vibeRecords(t, vibeSeg1)...)
			f.write(vibeSeg15)
			f.seed(session.StateReady, vibeSeg15, &session.SessionMetrics{LastEventType: "turn_done"})
			f.start()

			f.appendThrough(vibeSeg15, last)
			s := f.awaitStored("a pass read the prefix", func(s *session.SessionState) bool {
				return s.LastTranscriptSize == f.size(vibeSeg15)
			})
			if s.Metrics == nil || s.Metrics.LastEventType == "" {
				t.Fatalf("LastEventType after the prefix = %q, want a turn start (not erased)", lastEventType(s))
			}
			f.awaitState(session.StateWorking)
		})
	}
}

func lastEventType(s *session.SessionState) string {
	if s.Metrics == nil {
		return ""
	}
	return s.Metrics.LastEventType
}

// Measurement (#2188, carried over from #2191): a daemon restart after the
// segment the session was saved on was deleted while the daemon was down. The
// saved TranscriptPath names a missing file; on disk are the finished second
// turn (0015) and the empty segment Vibe created at its end (0042).
//
// Measured: the startup re-evaluation leaves the saved state and metrics
// alone. The startup scan's create events for the two segments on disk move
// the session to the newest one (0042) and, because 0042 is zero bytes, read
// nothing from it; 0015 is never read, so until the next turn the session
// shows the tokens it was saved with — the restart cost the triage accepted.
// The first write to 0042 then reads as the next turn, and its first envelope
// carries the session total, 0015's turn included.
func TestSessionDetector_VibeUnified_RestartAfterTheSavedSegmentWasUnlinked(t *testing.T) {
	f := newVibeFixture(t)
	f.write(vibeSeg15, vibeRecords(t, vibeSeg15)...)
	f.write(vibeSeg42)
	f.seed(session.StateReady, vibeSeg1, &session.SessionMetrics{
		LastEventType: "turn_done", CumInputTokens: 3831, CumCacheReadTokens: 6912, CumOutputTokens: 3,
	})
	f.start()
	if s := f.load(); s.State != session.StateReady || vibeSessionTotal(s) != vibeTurn1Total {
		t.Fatalf("after the startup re-evaluation: state %q total %d, want ready and the saved %d",
			s.State, vibeSessionTotal(s), vibeTurn1Total)
	}

	f.send(agent.EventNewSession, vibeSeg15)
	f.send(agent.EventNewSession, vibeSeg42)
	f.barrier()
	s := f.load()
	if s.TranscriptPath != f.segment(vibeSeg42) || s.State != session.StateReady {
		t.Fatalf("after the startup scan: transcript %q state %q, want the newest segment and ready kept",
			s.TranscriptPath, s.State)
	}
	if got := f.removed(); len(got) != 0 {
		t.Fatalf("recorded transcript_removed %+v, want none", got)
	}

	f.appendThrough(vibeSeg42, 44)
	f.awaitState(session.StateWorking)
	f.awaitStored("the session total from 0042's first envelope", func(s *session.SessionState) bool {
		return vibeSessionTotal(s) == vibeTurn2Total
	})
}

// Lock (#2188): the rolling-segment opt-in is per adapter, so a Vibe 2.x
// session — messages.jsonl, one file for the session's life — runs under it
// too. Its lifecycle reads the same with the vibe resolver declared as with
// none: an empty transcript at creation changes nothing, a prompt goes
// working, and removing messages.jsonl ends the session as
// "transcript removed" even with a segment-named sibling beside it.
func TestSessionDetector_VibeLegacySessionUnchangedByTheOptIn(t *testing.T) {
	base := newLegacyVibeRun(t, nil).lifecycle()
	optedIn := newLegacyVibeRun(t, agents.CurrentTranscripts(vibeAgents())).lifecycle()
	if strings.Join(base, " | ") != strings.Join(optedIn, " | ") {
		t.Fatalf("2.x lifecycle with the opt-in = %v, want the same as without it: %v", optedIn, base)
	}
	if len(optedIn) == 0 || optedIn[len(optedIn)-1] != session.StateReady+" (transcript removed)" {
		t.Fatalf("2.x lifecycle = %v, want it to end ready on \"transcript removed\"", optedIn)
	}
}

// legacyVibeRun is one Vibe 2.x session — <id>/messages.jsonl, with a
// segment-named sibling — under a detector given resolvers.
type legacyVibeRun struct {
	t          *testing.T
	transcript string
	repo       *mockRepo
	rec        *mockRecorder
	tw         *mockAgentWatcher
}

const legacyVibeID = "session_20260706_101952_48e134e3"

func newLegacyVibeRun(t *testing.T, resolvers map[string]agent.CurrentTranscriptFunc) *legacyVibeRun {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(t.TempDir(), legacyVibeID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &legacyVibeRun{
		t: t, transcript: filepath.Join(dir, "messages.jsonl"),
		repo: newMockRepo(), rec: &mockRecorder{},
		tw: newMockAgentWatcher().withIdentity(agent.Identity{Name: vibe.AdapterName}),
	}
	for p, content := range map[string]string{r.transcript: "", filepath.Join(dir, "0000000000000001.jsonl"): "{}\n"} {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.repo.states[legacyVibeID] = &session.SessionState{
		SessionID: legacyVibeID, Adapter: vibe.AdapterName, State: session.StateReady, CWD: dir,
		PID: os.Getpid(), TranscriptPath: r.transcript,
	}
	det := services.NewSessionDetector([]inbound.Watcher{r.tw}, services.SessionDetectorDeps{
		PW: newMockProcessWatcher(), Repo: r.repo, Log: &mockLogger{}, Git: &mockGit{},
		Metrics: metrics.New(metrics.Registry{Parsers: agents.Parsers(vibeAgents())}), Version: "test",
		CurrentTranscripts: resolvers,
	})
	det.SetRecorder(r.rec)
	runDetector(t, det)
	return r
}

// lifecycle drives the session through an empty transcript, a prompt and the
// transcript's removal, and returns what the detector recorded for it.
func (r *legacyVibeRun) lifecycle() []string {
	r.t.Helper()
	r.send(agent.EventActivity)
	// The pass over the empty transcript has to end before the prompt is
	// written. A pass reads first and takes the file's size after that, so a
	// line that lands in between counts as seen in the next pass, which then
	// gives another reason for the same ready → working.
	vibeBarrier(r.t, r.tw, r.repo)
	appendTranscriptLine(r.t, r.transcript, `{"role":"user","content":"go","injected":false,"message_id":"u1"}`+"\n")
	r.send(agent.EventActivity)
	r.await(session.StateWorking)
	if err := os.Remove(r.transcript); err != nil {
		r.t.Fatal(err)
	}
	r.send(agent.EventRemoved)
	r.await(session.StateReady)
	return r.trail()
}

func (r *legacyVibeRun) send(typ agent.EventType) {
	r.tw.ch <- agent.Event{Type: typ, SessionID: legacyVibeID, TranscriptPath: r.transcript}
}

func (r *legacyVibeRun) await(want string) {
	r.t.Helper()
	if !pollUntil(rotationDeadline, func() bool {
		s, err := r.repo.Load(legacyVibeID)
		return err == nil && s.State == want
	}) {
		r.t.Fatalf("legacy session never reached %q", want)
	}
}

// trail is the session's recorded transitions (with reasons) and removals.
func (r *legacyVibeRun) trail() []string {
	var trail []string
	for _, ev := range r.rec.snapshot() {
		if ev.SessionID != legacyVibeID {
			continue
		}
		switch ev.Kind {
		case lifecycle.KindStateTransition:
			trail = append(trail, ev.NewState+" ("+ev.Reason+")")
		case lifecycle.KindTranscriptRemoved:
			trail = append(trail, "transcript_removed")
		}
	}
	return trail
}

// Red-first (#2188 review), for the cwd half of the stale-transcript rescue: a
// 3.x segment older than orphanTranscriptAge is admitted when a live process
// owns its cwd. The detector finds that cwd through the git adapter's
// transcript fallbacks; the vibe fallback knew only messages.jsonl, so every
// 3.x segment came back with no cwd and was skipped as an orphan. Uses the
// real git adapter, as the startup scan's create events for both segments on
// disk arrive.
//
// What this test does NOT show (by reading, confirmed by the third review's
// trace of the daemon wiring): its LiveCWDs stub answers for any process name. In the daemon,
// HasLiveProcessInCWD looks up processes by agents.ProcessNames' name, which
// for a CommandPattern adapter is the adapter's own name — `pgrep -x
// mistral-vibe` — and neither Vibe 2.x (python) nor 3.x (vibe-rs) runs under
// that name. So the cwd half fixed here is necessary, but in production the
// stale-transcript admission still finds no live vibe process; that gap
// predates #2188 and is shared with 2.x.
//
// Measured (second review): the session is admitted on the newest segment,
// which Vibe created empty at the last turn end, so it reads ready but shows
// no model or tokens until its next turn writes there — the restart cost the
// issue accepted (#2188 §1, as opencode 2.x did in #2106). The finished
// segment beside it is not read.
func TestSessionDetector_VibeUnified_StaleSegmentIsAdmittedWhenALiveProcessOwnsItsCWD(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newVibeFixture(t)
	f.cwd = rescueCWD(t)
	f.writeMeta()
	finished := f.write(vibeSeg71, vibeRecords(t, vibeSeg71)...)
	newest := f.write(vibeSeg79)
	idle := time.Now().Add(-10 * time.Minute)
	for i, p := range []string{finished, newest} {
		at := idle.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}

	det := services.NewSessionDetector([]inbound.Watcher{f.tw}, services.SessionDetectorDeps{
		PW: newMockProcessWatcher(), Repo: f.repo, Log: &mockLogger{}, Git: gitadapter.New(),
		Metrics:            metrics.New(metrics.Registry{Parsers: agents.Parsers(vibeAgents())}),
		Version:            "test",
		CurrentTranscripts: agents.CurrentTranscripts(vibeAgents()),
		ProcessNames:       agents.ProcessNames(vibeAgents()),
		LiveCWDs:           liveCWDSet(f.cwd),
	})
	runDetector(t, det)
	f.send(agent.EventNewSession, vibeSeg71)
	f.send(agent.EventNewSession, vibeSeg79)

	if !pollUntil(rotationDeadline, func() bool {
		_, err := f.repo.Load(vibeFixtureID)
		return err == nil
	}) {
		t.Fatalf("after %v the live idle 3.x session was never created: skipped as an orphan transcript", rotationDeadline)
	}
	f.awaitState(session.StateReady)
}
