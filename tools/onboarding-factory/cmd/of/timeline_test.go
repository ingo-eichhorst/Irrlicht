package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// timelineFixture is the synthetic run bundle the timeline tests read
// (internal/timeline/testdata/README.md says what each file exercises).
const timelineFixture = "../../internal/timeline/testdata/bundle"

// ofTimeline runs `of timeline` with --log-tz UTC, so daemon.log's zoneless
// stamps read the same on every host.
func ofTimeline(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runOf(append([]string{"timeline", "--log-tz", "UTC"}, args...)...)
}

// copyTimelineFixture copies the fixture bundle into a temp dir, so a test can
// take a source away without touching the committed files.
func copyTimelineFixture(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "bundle")
	if err := os.CopyFS(dst, os.DirFS(timelineFixture)); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	return dst
}

// TestTimelineMergesTheBundleIntoOneTimeSortedView is the golden test: every
// lane of the synthetic bundle, merged and time-sorted, with the lane header.
func TestTimelineMergesTheBundleIntoOneTimeSortedView(t *testing.T) {
	code, stdout, stderr := ofTimeline(t, timelineFixture)
	if code != exitOK {
		t.Fatalf("exit %d, want %d; stderr:\n%s", code, exitOK, stderr)
	}
	want, err := os.ReadFile("../../internal/timeline/testdata/bundle.timeline.golden")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if stdout != string(want) {
		t.Fatalf("timeline differs from bundle.timeline.golden\n--- got ---\n%s\n--- want ---\n%s", stdout, want)
	}
}

// TestTimelineReportsAnAbsentDecisionLaneAndStillPrintsTheRest: a bundle from
// a daemon without #2222's trace names the decision lane as absent, and every
// other lane still prints.
func TestTimelineReportsAnAbsentDecisionLaneAndStillPrintsTheRest(t *testing.T) {
	dir := copyTimelineFixture(t)
	if err := os.RemoveAll(filepath.Join(dir, "recordings", "trace")); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := ofTimeline(t, dir)
	if code != exitOK {
		t.Fatalf("exit %d, want %d; stderr:\n%s", code, exitOK, stderr)
	}
	if !strings.Contains(stdout, "\n  decision    absent (file not in bundle)\n              recordings/trace/*.jsonl\n") {
		t.Errorf("the header does not name the decision lane as absent:\n%s", stdout)
	}
	if strings.Contains(stdout, "  decision    sess-") {
		t.Errorf("a decision entry printed with no trace in the bundle:\n%s", stdout)
	}
	for _, lane := range []string{"driver", "screen", "transcript", "daemon", "ui", "log"} {
		if !strings.Contains(stdout, "\n  "+padLane(lane)+"present  ") {
			t.Errorf("lane %s is not reported present:\n%s", lane, stdout)
		}
		if !strings.Contains(stdout, "Z  "+padLane(lane)) {
			t.Errorf("no %s entry printed:\n%s", lane, stdout)
		}
	}
}

func padLane(lane string) string { return lane + strings.Repeat(" ", 12-len(lane)) }

// TestTimelineSessionKeepsOnlyThatSessionAndTheSessionlessLanes: --session
// drops other sessions' entries and keeps the ones that carry no session
// (driver steps, screens, log lines, session-less frames), and says so.
func TestTimelineSessionKeepsOnlyThatSessionAndTheSessionlessLanes(t *testing.T) {
	code, stdout, stderr := ofTimeline(t, timelineFixture, "--session", "sess-b")
	if code != exitOK {
		t.Fatalf("exit %d; stderr:\n%s", code, stderr)
	}
	if strings.Contains(stdout, "sess-a  ") {
		t.Errorf("an sess-a entry survived --session sess-b:\n%s", stdout)
	}
	for _, want := range []string{
		"filter: session sess-b (entries that carry no session are kept), the whole run",
		"decision    sess-b  bypass:new-session → ready (new session created)",
		"driver      -       step 1 send, slot 1",
		"log         -       shutdown requested",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("missing %q:\n%s", want, stdout)
		}
	}
}

// TestTimelineRefusesASessionNoLaneNames: an unknown or ambiguous --session is
// an error, never an empty view that reads as "nothing happened".
func TestTimelineRefusesASessionNoLaneNames(t *testing.T) {
	code, _, stderr := ofTimeline(t, timelineFixture, "--session", "sess-zz")
	if code != exitFail || !strings.Contains(stderr, `"sess-zz" appears in no lane`) {
		t.Errorf("unknown session: exit %d, stderr %q", code, stderr)
	}
	code, _, stderr = ofTimeline(t, timelineFixture, "--session", "sess-")
	if code != exitFail || !strings.Contains(stderr, "ambiguous") {
		t.Errorf("ambiguous prefix: exit %d, stderr %q", code, stderr)
	}
}

// TestTimelineWindowIsInclusiveAndTakesBothStampForms: --from and --to take
// RFC 3339 or epoch milliseconds, and both bounds are inclusive.
func TestTimelineWindowIsInclusiveAndTakesBothStampForms(t *testing.T) {
	code, stdout, stderr := ofTimeline(t, timelineFixture,
		"--from", "2026-12-17T10:00:03.510Z", "--to", "1797501604005")
	if code != exitOK {
		t.Fatalf("exit %d; stderr:\n%s", code, stderr)
	}
	_, body, _ := strings.Cut(stdout, "\n\n")
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != 5 {
		t.Fatalf("got %d entries in the window, want 5:\n%s", len(lines), body)
	}
	if !strings.HasPrefix(lines[0], "2026-12-17T10:00:03.510Z  daemon") ||
		!strings.HasPrefix(lines[4], "2026-12-17T10:00:04.005Z  decision") {
		t.Errorf("window bounds are not inclusive:\n%s", body)
	}
	if !strings.Contains(stdout, "filter: every session, from 2026-12-17T10:00:03.510Z to 2026-12-17T10:00:04.005Z") {
		t.Errorf("the filter line does not name the window:\n%s", stdout)
	}
}

// TestTimelineRefusesADirectoryWithNoLaneSource: a directory where every lane
// is absent is not a run bundle; seven "absent" lines and exit 0 would read as
// a run that did nothing.
func TestTimelineRefusesADirectoryWithNoLaneSource(t *testing.T) {
	code, _, stderr := ofTimeline(t, t.TempDir())
	if code != exitFail || !strings.Contains(stderr, "no lane source") {
		t.Errorf("exit %d, stderr %q; want exit %d naming no lane source", code, stderr, exitFail)
	}
	code, _, stderr = ofTimeline(t, filepath.Join(t.TempDir(), "missing"))
	if code != exitFail {
		t.Errorf("a missing bundle dir: exit %d, stderr %q", code, stderr)
	}
}

// TestTimelineJSONCarriesEveryLaneAndTheSortedEntries checks the --json shape:
// all seven lanes in tie-break order, and the entries in time order.
func TestTimelineJSONCarriesEveryLaneAndTheSortedEntries(t *testing.T) {
	code, stdout, stderr := ofTimeline(t, timelineFixture, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr:\n%s", code, stderr)
	}
	var got struct {
		Lanes []struct {
			Lane, Status string
			Entries      int
		} `json:"lanes"`
		Entries []struct {
			TS   int64  `json:"ts_ms"`
			Lane string `json:"lane"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, stdout)
	}
	var names []string
	for _, l := range got.Lanes {
		names = append(names, l.Lane+"="+l.Status)
	}
	want := "driver=present screen=present transcript=present daemon=present decision=present ui=present log=present"
	if strings.Join(names, " ") != want {
		t.Errorf("lanes = %v, want %s", names, want)
	}
	if len(got.Entries) != 26 {
		t.Errorf("got %d entries, want 26", len(got.Entries))
	}
	for i := 1; i < len(got.Entries); i++ {
		if got.Entries[i].TS < got.Entries[i-1].TS {
			t.Errorf("entry %d (%d) sorts before entry %d (%d)", i, got.Entries[i].TS, i-1, got.Entries[i-1].TS)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// TestTimelineAWriteErrorIsNotAUsageError (review finding 7): a view that
// could not be written exits 1, not 2, which means the command was mistyped.
func TestTimelineAWriteErrorIsNotAUsageError(t *testing.T) {
	var errOut bytes.Buffer
	code := run([]string{"timeline", "--log-tz", "UTC", timelineFixture}, failingWriter{}, &errOut)
	if code != exitFail {
		t.Errorf("exit %d, want %d; stderr %q", code, exitFail, errOut.String())
	}
}

// TestTimelineRefusesAnInvertedWindow (review finding 8): --from later than
// --to can match nothing, so it is refused rather than printed as an empty
// view that reads as "nothing happened".
func TestTimelineRefusesAnInvertedWindow(t *testing.T) {
	code, _, stderr := ofTimeline(t, timelineFixture, "--from", "1797501606000", "--to", "1797501600000")
	if code != exitUsage || !strings.Contains(stderr, "--from 2026-12-17T10:00:06.000Z is later than --to 2026-12-17T10:00:00.000Z") {
		t.Errorf("exit %d, stderr %q; want a usage refusal naming both bounds", code, stderr)
	}
}
