package filesystem

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

const (
	testPane   = "w1:p1"
	testSocket = "/tmp/herdr-a/herdr.sock"
)

// endedStore is a store on a file, with a clock the test moves.
type endedStore struct {
	*FinishedSessionStore
	t     *testing.T
	clock time.Time
}

func newEndedStore(t *testing.T) *endedStore {
	s := &endedStore{t: t, clock: time.Unix(1_800_000_000, 0)}
	s.open(filepath.Join(t.TempDir(), "state", FinishedSessionsFileName))
	return s
}

func (s *endedStore) open(path string) {
	s.FinishedSessionStore = NewFinishedSessionStoreWithPath(path)
	s.now = func() time.Time { return s.clock }
}

// restart is the next daemon's store over the same file.
func (s *endedStore) restart() { s.open(s.path) }

// end retains a session that ran for ran and ends now in pane.
func (s *endedStore) end(id, pane string, ran time.Duration) {
	s.t.Helper()
	if err := s.Retain(session.FinishedSession{
		SessionID: id, Adapter: "pi", HerdrPaneID: pane, HerdrSocketPath: testSocket,
		FirstSeen: s.clock.Add(-ran).Unix(), FinishedAt: s.clock.Unix(),
		Usage: &session.SessionMetrics{CumInputTokens: 600},
	}); err != nil {
		s.t.Fatal(err)
	}
}

func (s *endedStore) list(live ...*session.SessionState) []session.FinishedSession {
	s.t.Helper()
	recs, err := s.List(live)
	if err != nil {
		s.t.Fatal(err)
	}
	return recs
}

func endedIDs(recs []session.FinishedSession) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.SessionID
	}
	return out
}

func runningIn(id, pane, socket string) *session.SessionState {
	return &session.SessionState{SessionID: id, Launcher: &session.Launcher{HerdrPaneID: pane, HerdrSocketPath: socket}}
}

// The usage is kept for 10 minutes, also across a restart. After that the file
// too holds only the pane and the time, and after a day nothing.
func TestFinishedSessionStore_KeepsUsageForTenMinutes(t *testing.T) {
	for name, next := range map[string]func(*endedStore){
		"same daemon":    func(*endedStore) {},
		"daemon restart": (*endedStore).restart,
	} {
		t.Run(name, func(t *testing.T) {
			s := newEndedStore(t)
			s.end("one", testPane, time.Minute)
			ended := s.clock

			s.clock = ended.Add(10*time.Minute - time.Second)
			next(s)
			if got := s.list(); len(got) != 1 || got[0].SessionID != "one" || got[0].Usage.CumInputTokens != 600 {
				t.Fatalf("1s before the 10 minutes: %+v, want the session with its usage", got)
			}

			s.clock = ended.Add(10 * time.Minute)
			next(s)
			if err := s.Expire(); err != nil {
				t.Fatal(err)
			}
			want := session.FinishedSession{HerdrPaneID: testPane, HerdrSocketPath: testSocket, FinishedAt: ended.Unix()}
			if got := s.list(); len(got) != 1 || got[0] != want {
				t.Errorf("after 10 minutes: %+v, want only the pane and the time", got)
			}
			if raw := s.file(); strings.Contains(raw, "one") || strings.Contains(raw, "600") {
				t.Errorf("after 10 minutes the file still holds the session: %s", raw)
			}

			s.clock = ended.Add(24 * time.Hour)
			next(s)
			if err := s.Expire(); err != nil {
				t.Fatal(err)
			}
			if got, raw := s.list(), s.file(); len(got) != 0 || strings.Contains(raw, testPane) {
				t.Errorf("after a day: %+v, file %s, want nothing", got, raw)
			}
		})
	}
}

func (s *endedStore) file() string {
	s.t.Helper()
	raw, err := os.ReadFile(s.path)
	if err != nil {
		s.t.Fatal(err)
	}
	if info, err := os.Stat(s.path); err != nil || info.Mode().Perm() != 0o600 {
		s.t.Errorf("file mode %v (%v), want 0600", info.Mode(), err)
	}
	return string(raw)
}

// A record that was hidden behind another running session must not come back:
// a reader that charges a run with what is new in the pane would charge it with
// the older session.
func TestFinishedSessionStore_ARecordBehindARunningSessionIsGoneForGood(t *testing.T) {
	s := newEndedStore(t)
	s.end("one", testPane, time.Minute)
	s.end("other-pane", "w1:p2", time.Minute)

	// The session itself may still be listed as running while it is ending,
	// with a subagent in the same pane, and a pane of another herdr server may
	// have the same id.
	if got := s.list(runningIn("one", testPane, testSocket), runningIn("subagent-of-one", testPane, testSocket),
		runningIn("x", "w1:p2", "/tmp/herdr-b/herdr.sock")); len(got) != 2 {
		t.Fatalf("records = %v, want both kept: one is being removed, and nothing else runs in w1:p2", endedIDs(got))
	}
	if got := endedIDs(s.list(runningIn("two", testPane, testSocket))); !slices.Equal(got, []string{"other-pane"}) {
		t.Errorf("beside a session running in the pane: %v, want only other-pane", got)
	}
	if got := endedIDs(s.list()); !slices.Equal(got, []string{"other-pane"}) {
		t.Errorf("once that session is gone: %v, want one not to come back", got)
	}
	s.restart()
	if got := endedIDs(s.list()); !slices.Equal(got, []string{"other-pane"}) {
		t.Errorf("after a restart: %v, want one not to come back", got)
	}
}

// A write that failed is made up for by the next call, also when nothing changed
// since. Until then the file holds a record that was dropped, and a restart
// would bring it back.
func TestFinishedSessionStore_AFailedWriteIsRepeated(t *testing.T) {
	s := newEndedStore(t)
	s.end("one", testPane, time.Minute)
	file := s.path
	s.path = filepath.Join(file, "f.json") // its folder is a file
	if _, err := s.List([]*session.SessionState{runningIn("two", testPane, testSocket)}); err == nil {
		t.Fatalf("a write to %s reported no error", s.path)
	}
	s.path = file
	if raw := s.file(); !strings.Contains(raw, `"one"`) {
		t.Fatalf("the failed write changed the file: %s", raw)
	}
	if err := s.Expire(); err != nil {
		t.Fatal(err)
	}
	s.restart()
	if got := endedIDs(s.list()); len(got) != 0 {
		t.Errorf("after the next call and a restart: %v, want one not to come back", got)
	}
}

// Only the last agent of a pane is kept, but all of its sessions: two that
// overlapped ended with the same process.
func TestFinishedSessionStore_TheNextAgentOfThePaneReplacesTheRecord(t *testing.T) {
	s := newEndedStore(t)
	s.end("one", testPane, time.Minute)
	s.clock = s.clock.Add(2 * time.Minute)
	s.end("two", testPane, time.Minute)
	s.end("three", testPane, 30*time.Second)
	if got := endedIDs(s.list()); !slices.Equal(got, []string{"three", "two"}) {
		t.Errorf("records = %v, want three and two: one had ended before they began", got)
	}
	s.end("two", testPane, time.Minute)
	if got := endedIDs(s.list()); !slices.Equal(got, []string{"two", "three"}) {
		t.Errorf("records = %v, want two once, with its newer record", got)
	}
}
