package recorder

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"irrlicht/core/domain/lifecycle"
)

func TestJSONLRecorder_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	rec, err := NewJSONLRecorder(dir)
	if err != nil {
		t.Fatalf("NewJSONLRecorder: %v", err)
	}

	now := time.Now().Truncate(time.Millisecond)
	events := []lifecycle.Event{
		{Seq: 1, Timestamp: now, Kind: lifecycle.KindTranscriptNew, SessionID: "sess-1", Adapter: "claude-code", TranscriptPath: "/tmp/test.jsonl"},
		{Seq: 2, Timestamp: now.Add(time.Second), Kind: lifecycle.KindPIDDiscovered, SessionID: "sess-1", PID: 12345},
		{Seq: 3, Timestamp: now.Add(2 * time.Second), Kind: lifecycle.KindStateTransition, SessionID: "sess-1", PrevState: "ready", NewState: "working", Reason: "transcript activity"},
	}

	for _, ev := range events {
		rec.Record(ev)
	}
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Read back and verify.
	f, err := os.Open(rec.Path())
	if err != nil {
		t.Fatalf("open recording: %v", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	var got []lifecycle.Event
	for scanner.Scan() {
		var ev lifecycle.Event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		got = append(got, ev)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}

	if len(got) != len(events) {
		t.Fatalf("got %d events, want %d", len(got), len(events))
	}
	for i, ev := range got {
		verifyRoundTrippedEvent(t, i, ev, events[i])
	}
}

// verifyRoundTrippedEvent asserts that a round-tripped event's fields match
// the event that was originally recorded.
func verifyRoundTrippedEvent(t *testing.T, i int, got, want lifecycle.Event) {
	t.Helper()
	if got.Seq != want.Seq {
		t.Errorf("event %d: seq=%d, want %d", i, got.Seq, want.Seq)
	}
	if got.Kind != want.Kind {
		t.Errorf("event %d: kind=%s, want %s", i, got.Kind, want.Kind)
	}
	if got.SessionID != want.SessionID {
		t.Errorf("event %d: sessionID=%s, want %s", i, got.SessionID, want.SessionID)
	}
}

func TestJSONLRecorder_ConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	rec, err := NewJSONLRecorder(dir)
	if err != nil {
		t.Fatalf("NewJSONLRecorder: %v", err)
	}

	const goroutines = 10
	const eventsPerGoroutine = 100

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < eventsPerGoroutine; i++ {
				rec.Record(lifecycle.Event{
					Seq:       int64(gid*eventsPerGoroutine + i),
					Timestamp: time.Now(),
					Kind:      lifecycle.KindTranscriptActivity,
					SessionID: "sess-concurrent",
				})
			}
		}(g)
	}
	wg.Wait()

	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Verify we got all events (no corruption from races).
	f, err := os.Open(rec.Path())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	count := 0
	for scanner.Scan() {
		var ev lifecycle.Event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			t.Fatalf("line %d: unmarshal: %v", count+1, err)
		}
		count++
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}

	want := goroutines * eventsPerGoroutine
	if count != want {
		t.Errorf("got %d events, want %d", count, want)
	}
}

func TestJSONLRecorder_CreatesDir(t *testing.T) {
	dir := t.TempDir()
	nested := dir + "/a/b/c"

	rec, err := NewJSONLRecorder(nested)
	if err != nil {
		t.Fatalf("NewJSONLRecorder: %v", err)
	}
	rec.Record(lifecycle.Event{Seq: 1, Kind: lifecycle.KindTranscriptNew, SessionID: "s"})
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := os.Stat(rec.Path()); err != nil {
		t.Fatalf("recording file not created: %v", err)
	}
}

// TestJSONLRecorder_SubSecondRestartDoesNotCollide ensures two recorders
// created in the same wall-clock second land on distinct files thanks to
// the random filename suffix. Previously the filename used second-precision
// timestamps only, so a tight restart loop would silently overwrite the
// prior recording.
func TestJSONLRecorder_SubSecondRestartDoesNotCollide(t *testing.T) {
	dir := t.TempDir()
	r1, err := NewJSONLRecorder(dir)
	if err != nil {
		t.Fatalf("NewJSONLRecorder #1: %v", err)
	}
	r2, err := NewJSONLRecorder(dir)
	if err != nil {
		t.Fatalf("NewJSONLRecorder #2: %v", err)
	}
	if r1.Path() == r2.Path() {
		t.Errorf("sub-second restart produced identical paths: %s", r1.Path())
	}
	_ = r1.Close()
	_ = r2.Close()
}

// TestJSONLRecorder_CloseIsSafeWithRunningFlushLoop exercises the
// Close→periodicFlush race. Using a very short flushInterval is not
// practical (it's a package const) so we just hammer Close after writes
// and confirm no panic or error.
func TestJSONLRecorder_CloseIsSafeWithRunningFlushLoop(t *testing.T) {
	for i := 0; i < 20; i++ {
		dir := t.TempDir()
		rec, err := NewJSONLRecorder(dir)
		if err != nil {
			t.Fatalf("NewJSONLRecorder: %v", err)
		}
		for j := 0; j < 10; j++ {
			rec.Record(lifecycle.Event{Seq: int64(j), Kind: lifecycle.KindTranscriptNew, SessionID: "s"})
		}
		if err := rec.Close(); err != nil {
			t.Errorf("Close #%d: %v", i, err)
		}
	}
}

// TestJSONLTracer_WritesBesideItsRecording pins where the decision trace
// (#2222) goes: <recordings>/trace/<recording-stem>.jsonl, a subdirectory so
// no reader of the recordings directory takes it for a recording, and the
// recording's own stem so the pair is unambiguous. Lines round-trip.
func TestJSONLTracer_WritesBesideItsRecording(t *testing.T) {
	dir := t.TempDir()
	rec, err := NewJSONLRecorder(dir)
	if err != nil {
		t.Fatalf("NewJSONLRecorder: %v", err)
	}
	defer rec.Close()
	tr, err := NewJSONLTracer(rec.Path())
	if err != nil {
		t.Fatalf("NewJSONLTracer: %v", err)
	}
	if want := filepath.Join(dir, TraceDirName, filepath.Base(rec.Path())); tr.Path() != want {
		t.Errorf("trace path = %s, want %s", tr.Path(), want)
	}

	want := lifecycle.PassTrace{Seq: 7, SessionID: "s", Pass: lifecycle.PassActivity, PrevState: "waiting", State: "waiting",
		Dwell: &lifecycle.TraceDwell{Held: true, RemainingMS: 4000}}
	tr.Trace(want)
	if err := tr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, err := os.ReadFile(tr.Path())
	if err != nil {
		t.Fatal(err)
	}
	var got lifecycle.PassTrace
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if got.Seq != 7 || got.Pass != want.Pass || got.Dwell == nil || !got.Dwell.Held || got.Dwell.RemainingMS != 4000 {
		t.Errorf("round-tripped %+v, want %+v", got, want)
	}

	top, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil || len(top) != 1 || top[0] != rec.Path() {
		t.Errorf("the recordings directory's top-level *.jsonl = %v, want only the recording %s", top, rec.Path())
	}
}
