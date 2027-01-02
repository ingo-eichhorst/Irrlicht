package services_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/access"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
)

// accessRig is a recorder over a real store, with permissions a test can change.
type accessRig struct {
	*services.AccessRecorder
	t             *testing.T
	dir           string
	store         *filesystem.AccessStore
	log           *mockLogger
	now           time.Time
	counts, names bool
	// known is what the daemon knows of sessions.
	known map[string]*session.SessionState
}

func newAccessRig(t *testing.T, counts, names bool) *accessRig {
	t.Helper()
	r := &accessRig{t: t, dir: t.TempDir(), now: time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC), counts: counts, names: names}
	r.store = filesystem.NewAccessStore(r.dir)
	r.restart()
	return r
}

// restart is a daemon that starts again over the same files.
func (r *accessRig) restart() {
	r.log = &mockLogger{}
	r.known = map[string]*session.SessionState{}
	r.AccessRecorder = services.NewAccessRecorder(r.store, map[string]bool{"reads": true, "claude-code": true}, r.log, func() time.Time { return r.now })
	r.SetGrants(func() bool { return r.counts }, func() bool { return r.names })
}

// readFile is a pass in which session id reads a file.
func (r *accessRig) readFile(id, callID, file string, change ...func(*session.SessionState)) *session.SessionState {
	s := &session.SessionState{SessionID: id, Adapter: "reads", CWD: "/w", TranscriptPath: "/t/" + id, Metrics: &session.SessionMetrics{
		PassAccess: &access.Pass{Calls: []access.Call{{ID: callID, Tool: "Read", At: r.now,
			Targets: []access.Target{{Area: access.File, Name: file, Use: access.Read, Source: access.FromToolCall}}}}},
	}}
	for _, c := range change {
		c(s)
	}
	r.known[id] = s
	r.Observe(s)
	if s.Metrics.PassAccess != nil {
		r.t.Errorf("%s: the accesses of the pass are still on the session", id)
	}
	return s
}

// ask returns the answer for one session, with its names.
func (r *accessRig) ask(id string) access.SessionDocument {
	r.t.Helper()
	doc, ok := r.Document([]string{id}, true, func(id string) *session.SessionState { return r.known[id] })
	if !ok || len(doc.Sessions) != 1 || doc.Schema != access.DocumentSchema {
		r.t.Fatalf("answer for %s: ok %v, %+v", id, ok, doc)
	}
	return doc.Sessions[0]
}

func (r *accessRig) calls(id string) int {
	r.t.Helper()
	if d := r.ask(id); d.Calls != nil {
		return d.Calls.Total
	}
	return -1
}

func targetNames(d access.SessionDocument) string {
	var names []string
	for _, t := range d.Targets {
		names = append(names, t.Name)
	}
	return strings.Join(names, " ")
}

// stored is everything on disk.
func (r *accessRig) stored() string {
	all, err := r.store.All()
	if err != nil {
		r.t.Fatal(err)
	}
	data, err := json.Marshal(all)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

func TestAccessRecorder_KeepsOnlyWhatIsAllowed(t *testing.T) {
	r := newAccessRig(t, false, false)
	r.readFile("s", "1", "/w/first")
	if _, ok := r.Document([]string{"s"}, false, nil); ok {
		t.Error("it answers without the permission")
	}
	if got := r.stored(); got != "null" {
		t.Errorf("stored without the permission: %s", got)
	}

	r.names = true // alone it allows nothing
	r.readFile("s", "2", "/w/second")
	if got := r.stored(); got != "null" {
		t.Errorf("stored with the names' permission alone: %s", got)
	}

	r.counts, r.names = true, false
	r.readFile("s", "3", "/w/third")
	if d := r.ask("s"); d.Calls.Total != 1 || d.Targets != nil || d.Unavailable["targets"] != services.NamesNotAllowed {
		t.Errorf("with counts only: %+v", d)
	}
	if strings.Contains(r.stored(), "third") {
		t.Error("a name was stored without its permission")
	}

	r.names = true
	r.readFile("s", "4", "/w/fourth")
	if d := r.ask("s"); d.Calls.Total != 2 || targetNames(d) != "/w/fourth" || *d.Unnamed != 1 || d.Unavailable != nil {
		t.Errorf("with names: %+v", d)
	}

	r.names = false
	if err := r.DropNames(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.stored(), "fourth") || r.calls("s") != 2 {
		t.Errorf("after the names were taken back: %s", r.stored())
	}
	r.names = true
	if d := r.ask("s"); d.Targets != nil || *d.Unnamed != 2 {
		t.Errorf("a new permission brought names back: %+v", d)
	}

	r.counts = false
	if err := r.DeleteAll(); err != nil {
		t.Fatal(err)
	}
	r.readFile("s", "5", "/w/fifth")
	if got := r.stored(); got != "null" {
		t.Errorf("after the record was taken back: %s", got)
	}
}

func noFolder(string, string) bool { return false }

// Permissions that were taken back while no daemon ran hold from the start.
func TestAccessRecorder_Settle(t *testing.T) {
	r := newAccessRig(t, true, true)
	r.readFile("s", "1", "/w/a")
	r.restart()
	if err := r.Settle(noFolder); err != nil || targetNames(r.ask("s")) != "/w/a" {
		t.Errorf("with both permissions: %v, %+v", err, r.ask("s"))
	}
	r.names = false
	r.restart()
	if err := r.Settle(noFolder); err != nil || strings.Contains(r.stored(), "/w/a") || r.calls("s") != 1 {
		t.Errorf("without the names' permission: %v, %s", err, r.stored())
	}
	r.counts = false
	r.restart()
	if err := r.Settle(noFolder); err != nil || r.stored() != "null" {
		t.Errorf("without the permission: %v, %s", err, r.stored())
	}
}

func TestAccessRecorder_NumbersOnlyFolder(t *testing.T) {
	r := newAccessRig(t, true, true)
	r.readFile("s", "1", "/open/a")
	r.readFile("s", "2", "/listed/b", func(s *session.SessionState) { s.NumbersOnly = session.NumbersOnlyFolder })
	if got := r.stored(); strings.Contains(got, "/open/a") || strings.Contains(got, "/listed/b") {
		t.Errorf("names are stored: %s", got)
	}
	if d := r.ask("s"); d.Calls.Total != 2 || d.Targets != nil || !strings.Contains(d.Unavailable["targets"], "numbers only") {
		t.Errorf("answer = %+v", d)
	}
}

// A folder can be listed after a session in it has ended.
func TestAccessRecorder_FolderListedLater(t *testing.T) {
	r := newAccessRig(t, true, true)
	r.readFile("s", "1", "/listed/a", func(s *session.SessionState) { s.CWD = "/listed" })
	r.readFile("sub", "1", "/listed/b", func(s *session.SessionState) { s.ParentSessionID = "s" })
	r.readFile("moved", "1", "/listed/c")
	r.readFile("other", "1", "/open/d")
	r.restart()
	if err := r.Settle(func(id, folder string) bool { return folder == "/listed" || id == "moved" }); err != nil {
		t.Fatal(err)
	}
	if got := r.stored(); strings.Contains(got, "/listed/") || !strings.Contains(got, "/open/d") {
		t.Errorf("stored after the start: %s", got)
	}
	for _, id := range []string{"s", "sub", "moved"} {
		if d := r.ask(id); d.Calls == nil || d.Calls.Total != 1 || !strings.Contains(d.Unavailable["targets"], "numbers only") {
			t.Errorf("%s: %+v, want its counts and why there are no names", id, d)
		}
	}
}

func TestAccessRecorder_SaysWhyThereIsNothing(t *testing.T) {
	r := newAccessRig(t, true, true)
	r.readFile("blind", "1", "/w/a", func(s *session.SessionState) { s.Adapter = "other" })
	r.readFile("no transcript", "1", "/w/a", func(s *session.SessionState) { s.TranscriptPath = "" })
	for id, want := range map[string]string{
		"blind": "does not read", "no transcript": "has not read a tool call", "nobody": "no record of accesses",
	} {
		if d := r.ask(id); d.Calls != nil || !strings.Contains(d.Unavailable["calls"], want) {
			t.Errorf("%s: %+v, want no numbers and %q", id, d, want)
		}
	}
	if !r.Records("reads") || r.Records("other") {
		t.Error("Records does not follow the adapters")
	}
	var none *services.AccessRecorder
	none.Observe(r.known["blind"])
	if none.Records("reads") {
		t.Error("a nil recorder records")
	}
}

func TestAccessRecorder_Delete(t *testing.T) {
	under := func(parent, dir string) func(*session.SessionState) {
		return func(s *session.SessionState) { s.ParentSessionID, s.CWD = parent, dir }
	}
	for _, c := range []struct {
		session, folder string
		want            string // the sessions that lose their record
	}{
		{"root", "", "root child grandchild"},
		{"child", "", "child grandchild"},
		{"nobody", "", ""},
		{"", "/w", "root child grandchild inside"},
		{"", "/w/in", "inside"},
		{"", "/", "root child grandchild inside beside"},
	} {
		r := newAccessRig(t, true, true)
		// The grandchild comes first, so one round over the records is not enough.
		r.readFile("grandchild", "1", "/x", under("child", "/elsewhere"))
		r.readFile("child", "1", "/x", under("root", "/w"))
		r.readFile("root", "1", "/x", under("", "/w"))
		r.readFile("inside", "1", "/x", under("", "/w/in/deep"))
		r.readFile("beside", "1", "/x", under("", "/www"))
		if c.folder == "/" {
			c.want = "root child grandchild inside beside"
		}
		n, err := r.Delete(c.session, c.folder)
		if err != nil || n != len(strings.Fields(c.want)) {
			t.Errorf("%+v: %d deleted (%v)", c, n, err)
		}
		r.restart()
		for _, id := range []string{"root", "child", "grandchild", "inside", "beside"} {
			gone := strings.Contains(" "+c.want+" ", " "+id+" ")
			if got := r.calls(id); (got == 0) != gone {
				t.Errorf("%+v: %s has %d calls, want it deleted: %v", c, id, got, gone)
			}
		}
	}
}

// What was deleted does not come back when the transcript is read again.
func TestAccessRecorder_DeletedStaysDeleted(t *testing.T) {
	r := newAccessRig(t, true, true)
	s := r.readFile("s", "1", "/w/old")
	old := access.Call{ID: "1", Tool: "Read", At: r.now, Targets: []access.Target{{Area: access.File, Name: "/w/old", Use: access.Read, Source: access.FromToolCall}}}
	r.now = r.now.Add(time.Minute)
	if _, err := r.Delete("s", ""); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.now = r.now.Add(time.Minute)
	later := old
	later.ID, later.At = "2", r.now
	s.Metrics.PassAccess = &access.Pass{FromStart: true, Start: old.At, Calls: []access.Call{old, later}}
	r.Observe(s)
	if d := r.ask("s"); d.Calls.Total != 1 || d.Complete {
		t.Errorf("after a read from the start: %+v, want the later call only", d)
	}
}

func TestAccessRecorder_ExpiresAndForgets(t *testing.T) {
	r := newAccessRig(t, true, true)
	r.readFile("old", "1", "/w/a")
	r.now = r.now.Add(time.Hour)
	r.readFile("new", "1", "/w/b")
	r.now = r.now.Add(services.AccessRetention - 2*time.Hour)
	r.names = false // writes each record again, which does not make it younger
	if err := r.DropNames(); err != nil {
		t.Fatal(err)
	}
	if r.Expire(); r.calls("old") != 1 {
		t.Error("gone before its time")
	}
	r.now = r.now.Add(90 * time.Minute)
	if r.Expire(); strings.Contains(r.stored(), `"old"`) || !strings.Contains(r.stored(), `"new"`) {
		t.Errorf("after the retention of the old one: %s", r.stored())
	}
	r.now = r.now.Add(2 * time.Hour)
	if got := r.calls("new"); got != -1 {
		t.Errorf("%d calls after the retention, want no record in an answer", got)
	}
}

// The transcript's name goes with each pass, so that a second one is told from
// the first one read again.
func TestAccessRecorder_SecondTranscript(t *testing.T) {
	r := newAccessRig(t, true, true)
	fromStart := func(path string) func(*session.SessionState) {
		return func(s *session.SessionState) { s.TranscriptPath, s.Metrics.PassAccess.FromStart = path, true }
	}
	r.readFile("s", "1", "/w/a", fromStart("/t/one"))
	r.readFile("s", "1", "/w/a", fromStart("/moved/one"))
	if got := r.calls("s"); got != 1 {
		t.Errorf("%d calls after the same transcript moved, want 1", got)
	}
	r.now = r.now.Add(time.Minute)
	r.readFile("s", "2", "/w/b", fromStart("/t/two"))
	if got := r.calls("s"); got != 2 {
		t.Errorf("%d calls after a second transcript began, want 2", got)
	}
}

// A record goes in time also when nobody asks and no agent runs.
func TestSessionDetector_ExpiresAccessRecords(t *testing.T) {
	r := newAccessRig(t, true, true)
	r.readFile("s", "1", "/w/a")
	_, _, det := numbersOnlyDetector(&mockGit{}, &freshMetrics{})
	det.RunRecordExpiryForTest() // without a recorder
	det.SetAccessRecorder(r.AccessRecorder)
	r.now = r.now.Add(services.AccessRetention + time.Minute)
	if det.RunRecordExpiryForTest(); r.stored() != "null" {
		t.Errorf("still stored: %s", r.stored())
	}
}

// failingAccessStore cannot read or write.
type failingAccessStore struct{ *filesystem.AccessStore }

func (failingAccessStore) Load(string) (*access.Record, error) { return nil, errors.New("no read") }
func (failingAccessStore) Save(*access.Record) error           { return errors.New("no write") }
func (failingAccessStore) Expire(time.Time) error              { return errors.New("no expiry") }

func TestAccessRecorder_LogsWhatFails(t *testing.T) {
	r := newAccessRig(t, true, true)
	r.AccessRecorder = services.NewAccessRecorder(failingAccessStore{r.store}, map[string]bool{"reads": true}, r.log, func() time.Time { return r.now })
	r.SetGrants(func() bool { return true }, func() bool { return true })
	r.readFile("s", "1", "/w/a")
	r.Expire()
	logged := strings.Join(r.log.errors, "\n")
	for _, want := range []string{"no read", "no write", "no expiry"} {
		if !strings.Contains(logged, want) {
			t.Errorf("%q is not in the log: %s", want, logged)
		}
	}
	if strings.Contains(logged, "/w/a") {
		t.Errorf("the log names a file: %s", logged)
	}
}

// accessOnRemoval lets the sweep remove a session whose transcript has one call
// more than the last pass saw, and returns what is recorded of it.
func accessOnRemoval(t *testing.T, r *accessRig, observe bool) access.SessionDocument {
	t.Helper()
	dir := t.TempDir()
	path := staleTranscript(t, dir, "child.jsonl", 5*time.Minute)
	metrics := &freshMetrics{path: path, fresh: &session.SessionMetrics{PassAccess: &access.Pass{Calls: []access.Call{{ID: "last", Tool: "Read", At: r.now}}}}}
	repo := newMockRepo()
	det := services.NewSessionDetector([]inbound.Watcher{newMockAgentWatcher()}, services.SessionDetectorDeps{
		PW: newMockProcessWatcher(), Repo: repo, Log: r.log, Git: &mockGit{}, Metrics: metrics,
		Broadcaster: &mockBroadcaster{}, Version: "test", ReadyTTL: sweepTestReadyTTL,
	})
	det.SetAccessRecorder(r.AccessRecorder)
	det.SetConsentGate(func(string) bool { return observe })
	now := time.Now().Unix()
	for _, s := range []*session.SessionState{
		{SessionID: "parent", State: session.StateWaiting, Adapter: "reads", TranscriptPath: staleTranscript(t, dir, "parent.jsonl", 0),
			FirstSeen: now - parentIdleSeconds, UpdatedAt: now - parentIdleSeconds, EventCount: 10, Metrics: &session.SessionMetrics{LastEventType: "assistant"}},
		{SessionID: "child", State: session.StateWorking, ParentSessionID: "parent", Adapter: "reads", TranscriptPath: path,
			FirstSeen: now, UpdatedAt: now, EventCount: 3, Metrics: &session.SessionMetrics{LastEventType: "tool_use"}},
	} {
		if err := repo.Save(s); err != nil {
			t.Fatal(err)
		}
	}
	det.RunPIDLivenessSweepForTest()
	waitForSessionDeleted(repo, "child", time.Second)
	if n := metrics.callsFor(path); (n > 0) != (observe && r.counts) {
		t.Errorf("the transcript was read %d times at the end (observe %v, counts %v)", n, observe, r.counts)
	}
	if !r.counts {
		r.counts = true
	}
	return r.ask("child")
}

// A session that ends is read once more, so that its last calls are recorded, but
// only as far as the user allows it.
func TestSessionDetector_RecordsTheLastAccesses(t *testing.T) {
	if d := accessOnRemoval(t, newAccessRig(t, true, true), true); d.Calls == nil || d.Calls.Total != 1 || d.ParentID != "parent" {
		t.Errorf("record = %+v, want the last call", d)
	}
	if d := accessOnRemoval(t, newAccessRig(t, true, true), false); d.Calls != nil {
		t.Errorf("without the permission to read the transcript: %+v", d)
	}
	if d := accessOnRemoval(t, newAccessRig(t, false, false), true); d.Calls != nil {
		t.Errorf("without the permission for the record: %+v", d)
	}
}

// Every pass over a transcript goes to the record, and none of it to the stored
// session.
func TestSessionDetector_RecordsEachPass(t *testing.T) {
	r := newAccessRig(t, true, true)
	metrics := &keeperMetrics{keep: map[string]bool{}}
	pass := 0
	metrics.fn = func(string, string) (*session.SessionMetrics, error) {
		metrics.mu.Lock()
		defer metrics.mu.Unlock()
		pass++
		return &session.SessionMetrics{LastEventType: "tool_use", LastCWD: "/open/a", PassAccess: &access.Pass{Calls: []access.Call{{
			ID: string(rune('0' + pass)), Tool: "Read", At: r.now, Targets: []access.Target{{Area: access.File, Name: "/w/a", Use: access.Read, Source: access.FromToolCall}},
		}}}}, nil
	}
	w, repo, det := numbersOnlyDetector(&mockGit{}, metrics)
	repo.viaJSON = false // so that what the detector hands over shows
	det.SetAccessRecorder(r.AccessRecorder)
	runDetector(t, det)
	path := staleTranscript(t, t.TempDir(), "s.jsonl", 0)
	for i, typ := range []agent.EventType{agent.EventNewSession, agent.EventActivity} {
		s := savedAfter(t, w, repo, agent.Event{Type: typ, SessionID: "s", ProjectDir: "p", TranscriptPath: path, Size: int64(i + 1)})
		if s.Metrics.PassAccess != nil {
			t.Errorf("the stored session has the accesses: %+v", s.Metrics.PassAccess)
		}
		var seen int
		var d access.SessionDocument
		waitForCondition(func() bool {
			metrics.mu.Lock()
			seen = pass
			metrics.mu.Unlock()
			d = r.ask("s")
			return seen > i && d.Calls != nil && d.Calls.Total == seen
		}, 10*time.Second)
		if seen <= i || d.Calls == nil || d.Calls.Total != seen || len(d.Targets) != 1 || d.Targets[0].Count != seen {
			t.Errorf("after %d passes: %+v", seen, d)
		}
	}
}

// The daemon reads transcripts while a program asks. What it gets is written out
// after the recorder let go of its lock. Run with -race, as the Go gate does.
func TestAccessRecorder_AskedWhileItRecords(t *testing.T) {
	r := newAccessRig(t, true, true)
	unknown := func(string) *session.SessionState { return nil }
	pass := func(n int) *session.SessionState {
		return &session.SessionState{SessionID: "s", Adapter: "reads", TranscriptPath: "/t/s", Metrics: &session.SessionMetrics{
			PassAccess: &access.Pass{Calls: []access.Call{{ID: fmt.Sprint(n), Tool: "Read", At: r.now,
				Targets: []access.Target{{Area: access.File, Name: fmt.Sprintf("/w/%d", n%5), Use: []access.Use{access.Read, access.Write}[n%2], Source: access.FromToolCall}}}}},
		}}
	}
	const passes = 300
	r.Observe(pass(0))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for n := 1; n < passes; n++ {
			r.Observe(pass(n))
		}
	}()
	asked := 0
	for running := true; running; asked++ {
		select {
		case <-done:
			running = false
		default:
		}
		doc, ok := r.Document([]string{"s"}, true, unknown)
		if _, err := json.Marshal(doc); err != nil || !ok {
			t.Fatalf("ok %v, error %v", ok, err)
		}
	}
	if got := r.calls("s"); got != passes || asked < 2 {
		t.Errorf("%d calls after %d answers, want %d calls and answers in between", got, asked, passes)
	}
}
