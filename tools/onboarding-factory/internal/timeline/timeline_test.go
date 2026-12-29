package timeline

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeBundle lays out files (slash-separated path → content) under a temp
// bundle dir.
func writeBundle(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bundle")
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func load(t *testing.T, dir string, f Filter) *Report {
	t.Helper()
	r, err := Load(dir, Options{LogZone: time.UTC, Filter: f})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return r
}

func laneOf(r *Report, lane Lane) LaneReport {
	for _, l := range r.Lanes {
		if l.Lane == lane {
			return l
		}
	}
	return LaneReport{}
}

// TestEqualTimestampsKeepTheFixedLaneOrder is a LOCK, green by construction:
// one entry in every lane at the same millisecond must come out of Load in
// Lanes order. Run it with -count=20 to show the order does not vary between
// runs. Load appends the lanes in Lanes order before a stable sort, so this
// test sees a wrong tie-break (mutation row 6) but not a missing one; the
// direct sortEntries test below covers that (row 8).
func TestEqualTimestampsKeepTheFixedLaneOrder(t *testing.T) {
	const ms = "1797501605000"
	dir := writeBundle(t, map[string]string{
		"ui-updates.jsonl":   `{"recv_ms":` + ms + `,"frame":{"type":"session_updated","session":{"session_id":"s","state":"ready"},"seq":9}}` + "\n",
		"daemon.log":         "2026/12/17 10:00:05 a log line\n",
		"driver-steps.jsonl": `{"ts_ms":` + ms + `,"n":1,"step":"send","slot":1,"pane":"panes/001-send.txt"}` + "\n",
		"panes/001-send.txt": "> prompt\n",
		"recordings/trace/r.jsonl": `{"seq":1,"ts":"2026-12-17T10:00:05.000Z","session_id":"s","pass":"bypass:force-ready",` +
			`"prev_state":"working","state":"ready","reason":"forced"}` + "\n",
		"recordings/r.jsonl": `{"seq":1,"ts":"2026-12-17T10:00:05.000Z","kind":"state_transition","session_id":"s",` +
			`"prev_state":"working","new_state":"ready","reason":"forced"}` + "\n",
		"replaydata/agents/a/scenarios/f/transcript.jsonl": `{"type":"assistant","timestamp":"2026-12-17T10:00:05.000Z"}` + "\n",
	})
	r := load(t, dir, Filter{})
	var got []string
	for _, e := range r.Entries {
		got = append(got, string(e.Lane))
	}
	want := "driver screen transcript daemon decision ui log"
	if strings.Join(got, " ") != want {
		t.Fatalf("lane order at one millisecond = %v, want %s", got, want)
	}
}

// TestAMultiRunBundleReadsEachAdaptersStepsAndLeavesTheTranscriptSessionless:
// #2223 puts a multi run's driver-steps.jsonl and panes/ under <adapter>/, and
// stages one transcript per adapter, none of which is the manifest's session.
func TestAMultiRunBundleReadsEachAdaptersStepsAndLeavesTheTranscriptSessionless(t *testing.T) {
	dir := writeBundle(t, map[string]string{
		"run-manifest.json":                                             `{"scenario":"5-1_x","cross_adapter":["claudecode","codex"],"verdict":"STAGED"}`,
		"claudecode/driver-steps.jsonl":                                 `{"ts_ms":1797501600000,"n":1,"step":"send","slot":1,"pane":"panes/001-send.txt"}` + "\n",
		"claudecode/panes/001-send.txt":                                 "claude screen\n",
		"codex/driver-steps.jsonl":                                      `{"ts_ms":1797501600100,"n":1,"step":"send","slot":null,"pane":null,"pane_error":"no pane target"}` + "\n",
		"codex/driver.log.stdout.1":                                     "pane bytes\n",
		"replaydata/agents/claudecode/scenarios/5-1_x/transcript.jsonl": `{"type":"user","timestamp":"2026-12-17T10:00:00.200Z"}` + "\n",
		"replaydata/agents/codex/scenarios/5-1_x/transcript.md":         "# a markdown transcript\n",
	})
	r := load(t, dir, Filter{})
	if got := r.Run.describe(); got != "claudecode+codex 5-1_x, verdict STAGED" {
		t.Errorf("run = %q", got)
	}
	var lines []string
	for _, e := range r.Entries {
		lines = append(lines, string(e.Lane)+"|"+e.Session+"|"+e.Summary)
	}
	want := []string{
		"driver||claudecode: step 1 send, slot 1",
		"screen||claudecode/panes/001-send.txt: claude screen",
		"driver||codex: step 1 send, pane_error: no pane target",
		"transcript||line 1: user",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("entries:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	tr := laneOf(r, LaneTranscript)
	if len(tr.Sources) != 2 || tr.Sources[1].Note != "no per-line timestamps (.md)" {
		t.Errorf("the markdown transcript is not named untimed: %+v", tr.Sources)
	}
	if len(r.UntimedSources) != 1 || r.UntimedSources[0].Path != "codex/driver.log.stdout.1" {
		t.Errorf("untimed sources = %+v", r.UntimedSources)
	}
}

// TestASourceWithNoTimedLineIsUntimedNotAbsent: a daemon.log whose lines carry
// no stamp, and a transcript in a format with no per-line time, are listed as
// untimed and contribute no entry.
func TestASourceWithNoTimedLineIsUntimedNotAbsent(t *testing.T) {
	dir := writeBundle(t, map[string]string{
		"daemon.log": "starting\npanic: boom\n",
		"replaydata/agents/aider/scenarios/f/transcript.md": "# chat\n",
		"ui-updates.jsonl": `{"recv_ms":1797501600000,"frame":{"type":"session_created"}}` + "\n",
	})
	r := load(t, dir, Filter{})
	for lane, want := range map[Lane]Status{LaneLog: StatusUntimed, LaneTranscript: StatusUntimed, LaneDecision: StatusAbsent, LaneUI: StatusPresent} {
		if got := laneOf(r, lane).Status; got != want {
			t.Errorf("%s: status %q, want %q", lane, got, want)
		}
	}
	if s := laneOf(r, LaneLog).Sources[0]; s.Untimed != 2 || s.Entries != 0 {
		t.Errorf("daemon.log source = %+v, want 2 untimed lines", s)
	}
}

// TestAnUnreadableSourceIsReportedNotTreatedAsAbsent: a file or directory the
// reader cannot open is named in the header with its error, and Unreadable
// reports it; it never reads as "absent (file not in bundle)".
func TestAnUnreadableSourceIsReportedNotTreatedAsAbsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 file; the check needs an unprivileged user")
	}
	dir := writeBundle(t, map[string]string{
		"ui-updates.jsonl":   `{"recv_ms":1797501600000,"frame":{"type":"session_created"}}` + "\n",
		"recordings/r.jsonl": `{"seq":1,"ts":"2026-12-17T10:00:05.000Z","kind":"transcript_new","session_id":"s"}` + "\n",
		"daemon.log":         "2026/12/17 10:00:05 up\n",
	})
	for _, p := range []string{"ui-updates.jsonl", "recordings"} {
		path := filepath.Join(dir, p)
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
	}
	r := load(t, dir, Filter{})
	if !r.Unreadable() {
		t.Error("Unreadable() = false with two unreadable sources")
	}
	for _, lane := range []Lane{LaneUI, LaneDaemon} {
		l := laneOf(r, lane)
		if l.Status != StatusUnreadable || len(l.Sources) != 1 || !strings.Contains(l.Sources[0].Error, "permission denied") {
			t.Errorf("%s: %+v, want unreadable with the permission error", lane, l)
		}
	}
	var out bytes.Buffer
	if err := Format(&out, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "  ui          unreadable\n              ui-updates.jsonl: unreadable: ") {
		t.Errorf("the header does not name the unreadable ui source:\n%s", out.String())
	}
}

// TestALineLongerThanTheScannerDefaultIsRead: a websocket frame over 64 KiB
// (bufio.Scanner's default token) is one entry, not a lane error.
func TestALineLongerThanTheScannerDefaultIsRead(t *testing.T) {
	big := strings.Repeat("x", 200*1024)
	dir := writeBundle(t, map[string]string{
		"ui-updates.jsonl": `{"recv_ms":1797501600000,"frame":{"type":"session_updated","session":{"session_id":"s","state":"working","pad":"` + big + `"}}}` + "\n",
	})
	r := load(t, dir, Filter{})
	if l := laneOf(r, LaneUI); l.Status != StatusPresent || l.Entries != 1 {
		t.Fatalf("ui lane = %+v, want 1 entry", l)
	}
}

// TestLoadRefusesADirectoryWithNoLaneSource checks the sentinel the CLI keys
// its "not a bundle" exit on.
func TestLoadRefusesADirectoryWithNoLaneSource(t *testing.T) {
	_, err := Load(writeBundle(t, map[string]string{"run-manifest.json": "{}"}), Options{LogZone: time.UTC})
	if !errors.Is(err, ErrNoLaneSource) {
		t.Fatalf("err = %v, want ErrNoLaneSource", err)
	}
}

func TestOneLineKeepsASummaryOnItsLine(t *testing.T) {
	if got := oneLine("a\tb\n\x1b[0mc  d"); got != "a b [0mc d" {
		t.Errorf("oneLine = %q", got)
	}
	if got := []rune(oneLine(strings.Repeat("é", 500))); len(got) != maxSummary || got[maxSummary-1] != '…' {
		t.Errorf("oneLine did not cap at %d runes: %d", maxSummary, len(got))
	}
}

// TestASymlinkedDirectoryIsRead: a lane directory that is a symlink is read
// through, not reported absent.
func TestASymlinkedDirectoryIsRead(t *testing.T) {
	recordings := writeBundle(t, map[string]string{
		"r.jsonl": `{"seq":1,"ts":"2026-12-17T10:00:05.000Z","kind":"transcript_new","session_id":"s"}` + "\n",
	})
	dir := writeBundle(t, map[string]string{"daemon.log": "2026/12/17 10:00:05 up\n"})
	if err := os.Symlink(recordings, filepath.Join(dir, "recordings")); err != nil {
		t.Fatal(err)
	}
	if l := laneOf(load(t, dir, Filter{}), LaneDaemon); l.Status != StatusPresent || l.Entries != 1 {
		t.Fatalf("daemon lane through a symlinked recordings/ = %+v, want 1 entry", l)
	}
}

// TestAnEmptySourceIsPresentWithNoEntries: an empty daemon.log (irrlichd
// wrote nothing to stdout or stderr) is present with no entries, not
// "untimed", which would claim lines without a time.
func TestAnEmptySourceIsPresentWithNoEntries(t *testing.T) {
	dir := writeBundle(t, map[string]string{
		"daemon.log":         "",
		"recordings/r.jsonl": `{"seq":1,"ts":"2026-12-17T10:00:05.000Z","kind":"transcript_new","session_id":"s"}` + "\n",
	})
	l := laneOf(load(t, dir, Filter{}), LaneLog)
	if l.Status != StatusPresent || l.Entries != 0 || len(l.Sources) != 1 || l.Sources[0].Note != "empty" {
		t.Fatalf("log lane = %+v, want present, 0 entries, noted empty", l)
	}
}

// TestAKiroMetadataSidecarIsNotReadAsASecondTranscript (review finding 1):
// curate stages kiro-cli's <base>.json metadata as transcript.json beside the
// transcript (tools/curate-lifecycle-fixture.sh). It is not a transcript: it
// is listed as an untimed source, and the real transcript keeps the run's
// session.
func TestAKiroMetadataSidecarIsNotReadAsASecondTranscript(t *testing.T) {
	dir := writeBundle(t, map[string]string{
		"run-manifest.json": `{"adapter":"kiro-cli","scenario":"1-1_x","session_uuid":"kiro-sess","verdict":"STAGED"}`,
		"session.uuids":     "kiro-sess\n",
		"replaydata/agents/kiro-cli/scenarios/1-1_x/transcript.jsonl": `{"type":"user","timestamp":"2026-12-17T10:00:00.200Z"}` + "\n",
		"replaydata/agents/kiro-cli/scenarios/1-1_x/transcript.json":  `{"model":"m"}` + "\n",
	})
	r := load(t, dir, Filter{})
	tr := laneOf(r, LaneTranscript)
	if len(tr.Sources) != 1 || !strings.HasSuffix(tr.Sources[0].Path, "transcript.jsonl") {
		t.Errorf("transcript sources = %+v, want transcript.jsonl alone", tr.Sources)
	}
	if len(r.Entries) != 1 || r.Entries[0].Session != "kiro-sess" {
		t.Errorf("entries = %+v, want one line credited to kiro-sess", r.Entries)
	}
	if !hasUntimed(r, "replaydata/agents/kiro-cli/scenarios/1-1_x/transcript.json") {
		t.Errorf("the sidecar is not listed as an untimed source: %+v", r.UntimedSources)
	}
}

func hasUntimed(r *Report, path string) bool {
	for _, u := range r.UntimedSources {
		if u.Path == path {
			return true
		}
	}
	return false
}

// TestASourceWhoseEveryLineIsMalformedIsUnreadable (review finding 2): a
// source none of whose lines parses is not a healthy lane with no entries.
func TestASourceWhoseEveryLineIsMalformedIsUnreadable(t *testing.T) {
	dir := writeBundle(t, map[string]string{
		"ui-updates.jsonl": `{"recv_ms":17975016` + "\n" + `{"recv_ms":1797501600000,"frame":[1,2]}` + "\n",
		"daemon.log":       "2026/12/17 10:00:05 up\n",
	})
	r := load(t, dir, Filter{})
	l := laneOf(r, LaneUI)
	if l.Status != StatusUnreadable || len(l.Sources) != 1 || !strings.Contains(l.Sources[0].Error, "none of its 2 lines parses") {
		t.Errorf("ui lane = %+v, want unreadable: none of its 2 lines parses", l)
	}
	if !r.Unreadable() {
		t.Error("Unreadable() = false for a source no line of which parses")
	}
}

// TestAnUnreadableSubdirectoryKeepsTheReadableDriverSteps (review finding 3):
// a top-level directory the reader cannot open is reported, and the readable
// driver-steps.jsonl beside it is still read.
func TestAnUnreadableSubdirectoryKeepsTheReadableDriverSteps(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 directory; the check needs an unprivileged user")
	}
	dir := writeBundle(t, map[string]string{
		"driver-steps.jsonl": `{"ts_ms":1797501600000,"n":1,"step":"send","slot":1,"pane":"panes/001-send.txt"}` + "\n",
		"panes/001-send.txt": "> hi\n",
		"driverx/x.txt":      "x\n",
	})
	locked := filepath.Join(dir, "driverx")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	r := load(t, dir, Filter{})
	for _, lane := range []Lane{LaneDriver, LaneScreen} {
		if l := laneOf(r, lane); l.Status != StatusPresent || l.Entries != 1 {
			t.Errorf("%s lane = %+v, want the readable step's 1 entry", lane, l)
		}
	}
	if !r.Unreadable() {
		t.Error("Unreadable() = false with an unreadable directory in the bundle")
	}
}

// TestSortEntriesOrdersTiesByLaneWhateverTheInputOrder guards the tie-break
// itself (review finding 4): entries handed over in reverse lane order at one
// millisecond come out in Lanes order. Load happens to append lanes in that
// order already, so only a direct call shows the tie-break is there.
func TestSortEntriesOrdersTiesByLaneWhateverTheInputOrder(t *testing.T) {
	var entries []Entry
	for i := len(Lanes) - 1; i >= 0; i-- {
		entries = append(entries, Entry{TS: 1797501605000, Lane: Lanes[i]})
	}
	sortEntries(entries)
	for i, e := range entries {
		if e.Lane != Lanes[i] {
			t.Fatalf("tie %d sorted as %s, want %s (whole order: %v)", i, e.Lane, Lanes[i], entries)
		}
	}
}

// TestStagedSubagentTranscriptsAreRead (review finding 5): curate copies
// subagent transcripts into <scenario>/subagents/; their lines are transcript
// entries too. Their session is not the run's, so they carry none, and the
// main transcript keeps the run's session.
func TestStagedSubagentTranscriptsAreRead(t *testing.T) {
	dir := writeBundle(t, map[string]string{
		"run-manifest.json": `{"adapter":"claudecode","scenario":"3-1_x","session_uuid":"parent","verdict":"STAGED"}`,
		"replaydata/agents/claudecode/scenarios/3-1_x/transcript.jsonl":         `{"type":"user","timestamp":"2026-12-17T10:00:00.200Z"}` + "\n",
		"replaydata/agents/claudecode/scenarios/3-1_x/subagents/agent-a1.jsonl": `{"type":"assistant","timestamp":"2026-12-17T10:00:01.000Z"}` + "\n",
	})
	r := load(t, dir, Filter{})
	var got []string
	for _, e := range r.Entries {
		got = append(got, e.Session+"|"+e.Summary)
	}
	want := "parent|line 1: user\n|subagents/agent-a1.jsonl: line 1: assistant"
	if strings.Join(got, "\n") != want {
		t.Errorf("transcript entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

// TestAPaneNamedByAnUntimedStepIsNotCalledUnnamed (review finding 6): a
// snapshot whose step has no time is untimed, but a step does name it.
func TestAPaneNamedByAnUntimedStepIsNotCalledUnnamed(t *testing.T) {
	dir := writeBundle(t, map[string]string{
		"driver-steps.jsonl": `{"ts_ms":null,"n":1,"step":"send","slot":1,"pane":"panes/001-send.txt"}` + "\n",
		"panes/001-send.txt": "> hi\n",
	})
	var out bytes.Buffer
	if err := Format(&out, load(t, dir, Filter{})); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "(no driver step names it)") || !strings.Contains(out.String(), "1 untimed (no timed driver step names it): panes/001-send.txt") {
		t.Errorf("the snapshot's untimed note is wrong:\n%s", out.String())
	}
}

// TestAnUnreadableSessionListCreditsNoSession: a session.uuids that cannot be
// read may list several sessions, so the staged transcript's lines are not
// credited to the manifest's one session_uuid.
func TestAnUnreadableSessionListCreditsNoSession(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 file; the check needs an unprivileged user")
	}
	dir := writeBundle(t, map[string]string{
		"run-manifest.json": `{"adapter":"claudecode","scenario":"1-1_x","session_uuid":"one","verdict":"STAGED"}`,
		"session.uuids":     "one\ntwo\n",
		"replaydata/agents/claudecode/scenarios/1-1_x/transcript.jsonl": `{"type":"user","timestamp":"2026-12-17T10:00:00.200Z"}` + "\n",
	})
	if err := os.Chmod(filepath.Join(dir, "session.uuids"), 0); err != nil {
		t.Fatal(err)
	}
	r := load(t, dir, Filter{})
	if len(r.Entries) != 1 || r.Entries[0].Session != "" {
		t.Errorf("entries = %+v, want one transcript line credited to no session", r.Entries)
	}
}

// TestLoadRefusesAnInvertedWindow: the window check lives in the package, so a
// caller other than the CLI (which refuses it first) is refused too.
func TestLoadRefusesAnInvertedWindow(t *testing.T) {
	from, to := int64(1797501606000), int64(1797501600000)
	_, err := Load(writeBundle(t, map[string]string{"daemon.log": "2026/12/17 10:00:05 up\n"}),
		Options{LogZone: time.UTC, Filter: Filter{From: &from, To: &to}})
	if !errors.Is(err, ErrInvertedWindow) {
		t.Fatalf("err = %v, want ErrInvertedWindow", err)
	}
}

// TestAViewWithNoTimedEntryHasAnEmptyEntryList (delta review finding 1): the
// JSON view's entries is [] when no lane yielded a timed entry, never null,
// with or without a filter.
func TestAViewWithNoTimedEntryHasAnEmptyEntryList(t *testing.T) {
	data, err := json.Marshal(load(t, writeBundle(t, map[string]string{
		"replaydata/agents/aider/scenarios/s/transcript.md": "# chat\n",
	}), Filter{}))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"entries":[]`)) {
		t.Errorf("JSON view does not carry \"entries\":[]: %s", data)
	}
}

// TestAnIncompleteTranscriptListingCreditsNoSession (delta review finding 2):
// one transcript found beside a scenarios directory that could not be read is
// not known to be the only one, so the run's session is not credited to it.
func TestAnIncompleteTranscriptListingCreditsNoSession(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 directory; the check needs an unprivileged user")
	}
	dir := writeBundle(t, map[string]string{
		"run-manifest.json": `{"adapter":"a","scenario":"s","session_uuid":"one","verdict":"STAGED"}`,
		"replaydata/agents/a/scenarios/s/transcript.jsonl": `{"type":"user","timestamp":"2026-12-17T10:00:00.200Z"}` + "\n",
		"replaydata/agents/b/scenarios/t/transcript.jsonl": `{"type":"user","timestamp":"2026-12-17T10:00:00.300Z"}` + "\n",
	})
	locked := filepath.Join(dir, "replaydata/agents/b/scenarios")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	r := load(t, dir, Filter{})
	if len(r.Entries) != 1 || r.Entries[0].Session != "" {
		t.Errorf("entries = %+v, want the readable transcript's line credited to no session", r.Entries)
	}
	if !r.Unreadable() {
		t.Error("Unreadable() = false with an unreadable scenarios directory")
	}
}
