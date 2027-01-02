package services_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// fakeFolders covers /listed, clears /open and knows nothing else.
type fakeFolders struct{}

func (fakeFolders) Judge(dir string) string {
	switch {
	case strings.HasPrefix(dir, "/listed"):
		return session.NumbersOnlyFolder
	case strings.HasPrefix(dir, "/open"):
		return ""
	}
	return session.NumbersOnlyUnknown
}

func textSession(id, cwd, parent string) *session.SessionState {
	return &session.SessionState{SessionID: id, CWD: cwd, ParentSessionID: parent, State: session.StateReady,
		TranscriptPath: "/t/" + id + ".jsonl", Metrics: &session.SessionMetrics{SessionTitle: "title", TotalTokens: 7}}
}

func requireCovered(t *testing.T, s *session.SessionState, reason string) {
	t.Helper()
	wantTitle := ""
	if reason == "" {
		wantTitle = "title"
	}
	if s.NumbersOnly != reason || s.Metrics.SessionTitle != wantTitle || s.Metrics.TotalTokens != 7 {
		t.Errorf("%s: numbers_only %q, title %q, %d tokens; want %q, %q and 7",
			s.SessionID, s.NumbersOnly, s.Metrics.SessionTitle, s.Metrics.TotalTokens, reason, wantTitle)
	}
}

func TestNumbersOnlyGate_Reasons(t *testing.T) {
	repo := newMockRepo()
	for id, reason := range map[string]string{"open": "", "listed": session.NumbersOnlyFolder, "child": session.NumbersOnlyParent, "lost": session.NumbersOnlyUnknown} {
		_ = repo.Save(&session.SessionState{SessionID: id, NumbersOnly: reason})
	}
	g := services.NewNumbersOnlyGate(fakeFolders{}, repo)
	for name, c := range map[string]struct {
		cwd, alsoIn, visited, parent, before, want string
	}{
		"open folder":                 {cwd: "/open/a"},
		"listed folder":               {cwd: "/listed/a", want: session.NumbersOnlyFolder},
		"no folder yet":               {want: session.NumbersOnlyUnknown},
		"worked in a listed one too":  {cwd: "/open/a", alsoIn: "/listed/a", want: session.NumbersOnlyFolder},
		"worked in another open one":  {cwd: "/open/a", alsoIn: "/open/b"},
		"went through a listed one":   {cwd: "/open/a", visited: "/listed/a", want: session.NumbersOnlyFolder},
		"went through an open one":    {cwd: "/open/a", visited: "/open/b"},
		"went through a deleted one":  {cwd: "/open/a", visited: "/gone"},
		"listed one before unknown":   {cwd: "/gone", visited: "/listed/a", want: session.NumbersOnlyFolder},
		"open parent":                 {cwd: "/open/a", parent: "open"},
		"listed parent":               {cwd: "/open/a", parent: "listed", want: session.NumbersOnlyParent},
		"parent covered by its own":   {cwd: "/open/a", parent: "child", want: session.NumbersOnlyParent},
		"parent not known":            {cwd: "/open/a", parent: "nobody", want: session.NumbersOnlyUnknown},
		"parent in an unknown folder": {cwd: "/open/a", parent: "lost", want: session.NumbersOnlyUnknown},
		"known reason before unknown": {cwd: "/gone", parent: "listed", want: session.NumbersOnlyParent},
		"left the listed folder":      {cwd: "/open/a", before: session.NumbersOnlyFolder, want: session.NumbersOnlyFolder},
		"parent has left":             {cwd: "/open/a", before: session.NumbersOnlyParent, want: session.NumbersOnlyParent},
		"folder became known":         {cwd: "/open/a", before: session.NumbersOnlyUnknown},
		"settings were corrected":     {cwd: "/open/a", before: session.NumbersOnlySettings},
		"folder became known, listed": {cwd: "/listed/a", before: session.NumbersOnlyUnknown, want: session.NumbersOnlyFolder},
	} {
		s := textSession(name, c.cwd, c.parent)
		s.NumbersOnly = c.before
		if c.visited != "" {
			s.Metrics.PassCWDs = []string{c.visited}
		}
		if got := g.Apply(s, c.alsoIn); got != (c.want != "") {
			t.Errorf("%s: Apply = %v", name, got)
		}
		requireCovered(t, s, c.want)
	}
}

// A child can outlive its parent's row. It keeps what the parent was.
func TestNumbersOnlyGate_ParentGone(t *testing.T) {
	repo := newMockRepo()
	_ = repo.Save(textSession("parent", "/open/a", ""))
	g := services.NewNumbersOnlyGate(fakeFolders{}, repo)
	child := textSession("child", "/open/a", "parent")
	g.Apply(child, "")
	requireCovered(t, child, "")
	_ = repo.Delete("parent")
	g.Apply(child, "")
	requireCovered(t, child, "")
}

func TestNumbersOnlyGate_NilCoversNothing(t *testing.T) {
	var g *services.NumbersOnlyGate
	s := textSession("s", "", "")
	if g.Apply(s, "/listed") || g.CoversDir("/listed") {
		t.Error("a nil gate covers something")
	}
	requireCovered(t, s, "")
}

// orderedRepo lists its sessions by id, as a directory listing does.
type orderedRepo struct{ *mockRepo }

func (r orderedRepo) ListAll() ([]*session.SessionState, error) {
	all, err := r.mockRepo.ListAll()
	slices.SortFunc(all, func(a, b *session.SessionState) int { return strings.Compare(a.SessionID, b.SessionID) })
	return all, err
}

func TestSettleStoredSessions(t *testing.T) {
	repo := orderedRepo{newMockRepo()}
	// The ids sort against the order the generations have to be settled in.
	for _, s := range []*session.SessionState{
		textSession("c-root", "/listed/a", ""), textSession("b-child", "/open/a", "c-root"), textSession("a-grandchild", "/open/a", "b-child"),
		textSession("open", "/open/a", ""), textSession("open-child", "/open/a", "open"), textSession("lost", "", ""),
	} {
		_ = repo.Save(s)
	}
	was := textSession("was-unknown", "/open/a", "")
	was.NumbersOnly = session.NumbersOnlyUnknown
	_ = repo.Save(was)

	var ledgers []string
	log := &mockLogger{}
	services.SettleStoredSessions(services.NewNumbersOnlyGate(fakeFolders{}, repo), repo,
		func(path string) error { ledgers = append(ledgers, filepath.Base(path)); return nil }, log)
	for id, want := range map[string]string{
		"c-root": session.NumbersOnlyFolder, "b-child": session.NumbersOnlyParent, "a-grandchild": session.NumbersOnlyParent,
		"lost": session.NumbersOnlyUnknown, "open": "", "open-child": "", "was-unknown": "",
	} {
		s, err := repo.Load(id)
		if err != nil {
			t.Fatal(err)
		}
		requireCovered(t, s, want)
	}
	slices.Sort(ledgers)
	if want := []string{"a-grandchild.jsonl", "b-child.jsonl", "c-root.jsonl", "lost.jsonl"}; !slices.Equal(ledgers, want) {
		t.Errorf("ledgers cleaned: %v, want %v", ledgers, want)
	}
	if got, want := log.infoSnapshot(), []string{"4 of 7 stored sessions keep numbers only"}; !slices.Equal(got, want) {
		t.Errorf("log: %q, want %q", got, want)
	}
}

// With no folder listed the marks of an earlier time go, and nothing else is
// written.
func TestSettleStoredSessions_Off(t *testing.T) {
	repo := newMockRepo()
	marked := textSession("marked", "/listed/a", "")
	marked.NumbersOnly = session.NumbersOnlyFolder
	_ = repo.Save(marked)
	_ = repo.Save(textSession("open", "/open/a", ""))
	before := repo.saves
	services.SettleStoredSessions(nil, repo, func(string) error { t.Error("a ledger was cleaned"); return nil }, &mockLogger{})
	for _, id := range []string{"marked", "open"} {
		s, err := repo.Load(id)
		if err != nil {
			t.Fatal(err)
		}
		requireCovered(t, s, "")
	}
	if n := repo.saves - before; n != 1 {
		t.Errorf("%d sessions written, want only the marked one", n)
	}
}

// keeperMetrics is a collector that stores text, and notes what it was told.
type keeperMetrics struct {
	funcMetrics
	mu   sync.Mutex
	cwd  string          // the folder the next pass reads off the transcript
	keep map[string]bool // transcript → the last thing it was told
}

func (m *keeperMetrics) KeepLedgerText(path string, keep bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keep[path] = keep
}

var _ outbound.LedgerTextKeeper = (*keeperMetrics)(nil)

// numbersOnlyDetector is a detector over fakeFolders whose repository keeps
// what the one on disk would: a field without a JSON name does not survive.
func numbersOnlyDetector(git outbound.GitResolver, metrics outbound.MetricsCollector) (*mockAgentWatcher, *mockRepo, *services.SessionDetector) {
	w, repo := newMockAgentWatcher(), newMockRepo()
	repo.viaJSON = true
	deps := defaultSessionDetectorDeps(newMockProcessWatcher(), repo, nil)
	deps.Git, deps.Metrics = git, metrics
	det := services.NewSessionDetector([]inbound.Watcher{w}, deps)
	det.SetNumbersOnlyGate(services.NewNumbersOnlyGate(fakeFolders{}, repo))
	return w, repo, det
}

// savedAfter sends ev and returns the session as the detector saved it then.
func savedAfter(t *testing.T, w *mockAgentWatcher, repo *mockRepo, ev agent.Event) *session.SessionState {
	t.Helper()
	before := repo.savesCount()
	w.ch <- ev
	waitForCondition(func() bool { return repo.savesCount() > before }, 10*time.Second)
	s, err := repo.Load(ev.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestDetector_NumbersOnly runs sessions through a detector and looks at what
// it stored: a listed folder, an open one, a move from an open one into a
// listed one and back, and a background job, whose label is text as well.
func TestDetector_NumbersOnly(t *testing.T) {
	dir := t.TempDir()
	metrics := &keeperMetrics{keep: map[string]bool{}}
	metrics.fn = func(string, string) (*session.SessionMetrics, error) {
		metrics.mu.Lock()
		defer metrics.mu.Unlock()
		return &session.SessionMetrics{SessionTitle: "title", LastAssistantText: "Shall I go on?", LastEventType: "turn_done",
			TotalTokens: 7, LastCWD: metrics.cwd}, nil
	}
	w, repo, det := numbersOnlyDetector(&mockGit{}, metrics)
	det.SetBackgroundReader(func(int) *session.BackgroundAgent { return &session.BackgroundAgent{Name: "title"} })
	runDetector(t, det)

	send := func(id, in string, typ agent.EventType, size int64) *session.SessionState {
		t.Helper()
		path := filepath.Join(dir, id+".jsonl")
		if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		metrics.mu.Lock()
		metrics.cwd = in
		metrics.mu.Unlock()
		s := savedAfter(t, w, repo, agent.Event{Type: typ, SessionID: id, ProjectDir: "p", TranscriptPath: path, Size: size})
		if s.State != session.StateWaiting {
			t.Errorf("%s in %q: state %s, want waiting with and without the text", id, in, s.State)
		}
		metrics.mu.Lock()
		keep, asked := metrics.keep[path]
		metrics.mu.Unlock()
		if !asked || keep != (s.NumbersOnly == "") {
			t.Errorf("%s in %q: the ledger was told keep=%v (asked: %v)", id, in, keep, asked)
		}
		return s
	}
	requireCovered(t, send("listed", "/listed/a", agent.EventNewSession, 1), session.NumbersOnlyFolder)
	requireCovered(t, send("open", "/open/a", agent.EventNewSession, 1), "")
	requireCovered(t, send("mover", "/open/a", agent.EventNewSession, 1), "")
	requireCovered(t, send("mover", "/listed/a", agent.EventActivity, 2), session.NumbersOnlyFolder)
	requireCovered(t, send("mover", "/open/a", agent.EventActivity, 3), session.NumbersOnlyFolder)

	det.HandlePIDAssigned(4242, "listed")
	det.HandlePIDAssigned(4343, "open")
	for id, want := range map[string]string{"listed": "", "open": "title"} {
		s, err := repo.Load(id)
		if err != nil {
			t.Fatal(err)
		}
		if s.Background == nil || s.Background.Name != want {
			t.Errorf("%s: background %+v, want the name %q", id, s.Background, want)
		}
	}
}

// The lines of a session that goes from an open folder into a listed one and
// back, in Claude Code's format.
const (
	visitBefore = `{"type":"user","uuid":"u1","timestamp":"2027-01-01T10:00:00.000Z","cwd":"/open/a","message":{"role":"user","content":"Look at both"}}
`
	visitInside = `{"type":"assistant","uuid":"a1","timestamp":"2027-01-01T10:00:05.000Z","cwd":"/listed/a","message":{"id":"m1","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"It says zqsecret."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"cd /open/a"}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}}
{"type":"ai-title","aiTitle":"Read zqsecret"}
`
	visitAfter = `{"type":"user","uuid":"u2","timestamp":"2027-01-01T10:00:06.000Z","cwd":"/open/a","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
`
)

// TestDetector_NumbersOnly_VisitWithinOneRead is about a session that has left
// the listed folder again before Irrlicht reads that it was there.
func TestDetector_NumbersOnly_VisitWithinOneRead(t *testing.T) {
	for name, reads := range map[string][]string{
		"known before":     {visitBefore, visitInside + visitAfter},
		"first seen after": {visitBefore + visitInside + visitAfter},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir()) // the ledgers land under $HOME
			w, repo, det := numbersOnlyDetector(&mockGit{}, metrics.New(metrics.Registry{
				Parsers:            map[string]agents.ParserFactory{claudecode.AdapterName: func() tailer.TranscriptParser { return &claudecode.Parser{} }},
				FallbackName:       claudecode.AdapterName,
				LedgersWithoutText: true,
			}))
			runDetector(t, det)
			path := filepath.Join(t.TempDir(), "s.jsonl")
			text := ""
			var s *session.SessionState
			for i, lines := range reads {
				text += lines
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
				typ := agent.EventActivity
				if i == 0 {
					typ = agent.EventNewSession
				}
				s = savedAfter(t, w, repo, agent.Event{Type: typ, SessionID: "s", ProjectDir: "p", TranscriptPath: path, Size: int64(len(text))})
			}
			if s.CWD != "/open/a" {
				t.Errorf("the session is in %q, want /open/a: the last line was not read", s.CWD)
			}
			if s.NumbersOnly != session.NumbersOnlyFolder || s.Metrics.SessionTitle != "" || s.Metrics.LastAssistantText != "" {
				t.Errorf("numbers_only %q, title %q, last message %q; want %q and no text",
					s.NumbersOnly, s.Metrics.SessionTitle, s.Metrics.LastAssistantText, session.NumbersOnlyFolder)
			}
		})
	}
}

// A row can go while its session runs on, and come back. What its transcript
// holds has not changed by that.
func TestNumbersOnlyGate_RowGoneAndBack(t *testing.T) {
	g := services.NewNumbersOnlyGate(fakeFolders{}, newMockRepo())
	g.Apply(textSession("s", "/listed/a", ""), "")
	again := textSession("s", "/open/a", "")
	g.Apply(again, "")
	requireCovered(t, again, session.NumbersOnlyFolder)

	// A process without a transcript is named by its PID, which another
	// process gets one day.
	for _, c := range []struct{ cwd, want string }{{"/listed/a", session.NumbersOnlyFolder}, {"/open/a", ""}} {
		process := textSession("proc-42", c.cwd, "")
		process.TranscriptPath = ""
		g.Apply(process, "")
		requireCovered(t, process, c.want)
	}
}

// An idle session whose folder becomes known gets its text back with the same
// save that takes the mark away.
func TestDetector_NumbersOnly_FolderOfIdleSessionBecomesKnown(t *testing.T) {
	for dir, reason := range map[string]string{"/open/a": "", "/listed/a": session.NumbersOnlyFolder} {
		_, repo, det := numbersOnlyDetector(&cwdGit{cwd: dir}, &keeperMetrics{keep: map[string]bool{}, funcMetrics: funcMetrics{fn: func(string, string) (*session.SessionMetrics, error) {
			return &session.SessionMetrics{SessionTitle: "title", TotalTokens: 7}, nil
		}}})
		stored := textSession("s", "", "")
		stored.NumbersOnly = session.NumbersOnlyUnknown
		stored.DropText()
		if err := repo.Save(stored); err != nil {
			t.Fatal(err)
		}
		det.RunStaleSessionRefreshForTest()
		s, err := repo.Load("s")
		if err != nil {
			t.Fatal(err)
		}
		if s.CWD != dir {
			t.Fatalf("the folder is %q, want %q: the idle session was not looked at", s.CWD, dir)
		}
		requireCovered(t, s, reason)
	}
}
