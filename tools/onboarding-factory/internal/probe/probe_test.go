package probe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func snap(entries map[entryKey]entry) snapshot {
	return snapshot{entries: entries}
}

func TestDiffSnapshots(t *testing.T) {
	prev := snap(map[entryKey]entry{
		{"home", "kept"}:        {typ: typeFile, size: 1, mtime: 1},
		{"home", "grown"}:       {typ: typeFile, size: 1, mtime: 1},
		{"home", "touched"}:     {typ: typeFile, size: 1, mtime: 1},
		{"home", "gone"}:        {typ: typeFile, size: 1, mtime: 1},
		{"home", ".claude"}:     {typ: typeDir, size: 64, mtime: 1},
		{"cwd", "became-a-dir"}: {typ: typeFile, size: 1, mtime: 1},
	})
	cur := snap(map[entryKey]entry{
		{"home", "kept"}:        {typ: typeFile, size: 1, mtime: 1},
		{"home", "grown"}:       {typ: typeFile, size: 9, mtime: 1},
		{"home", "touched"}:     {typ: typeFile, size: 1, mtime: 2},
		{"home", ".claude"}:     {typ: typeDir, size: 96, mtime: 2}, // its mtime moves with its entries
		{"home", "new"}:         {typ: typeFile, size: 3, mtime: 2},
		{"cwd", "became-a-dir"}: {typ: typeDir, size: 64, mtime: 2},
	})
	var got []string
	for _, c := range diffSnapshots(prev, cur) {
		got = append(got, c.key.root+":"+c.key.path+" "+c.kind)
	}
	want := []string{
		"cwd:became-a-dir modified",
		"home:gone deleted",
		"home:grown modified",
		"home:new created",
		"home:touched modified",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("diff = %v; want %v", got, want)
	}
}

func TestWriteLogFoldsRepeatsAndBrackets(t *testing.T) {
	t0 := time.Unix(1000, 0)
	at := func(msOff int) time.Time { return t0.Add(time.Duration(msOff) * time.Millisecond) }
	w := newWriteLog(t0)
	p1 := snapshot{start: at(-20), end: at(-19)}
	p2 := snapshot{start: at(90), end: at(95)}
	p3 := snapshot{start: at(190), end: at(196)}
	c := change{key: entryKey{"home", "t.jsonl"}, kind: KindModified, typ: typeFile, size: 10}
	w.add([]change{c}, p1, p2)
	c.size = 20
	w.add([]change{c}, p2, p3)
	got := w.writes()
	want := []Write{{Root: "home", Path: "t.jsonl", Kind: KindModified, Type: "file", EarliestMS: -20, LatencyMS: 95, LastMS: 196, Events: 2, Size: 20}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %+v; want %+v", got, want)
	}
}

func TestTakeSnapshotRefusesAnUnreadableRoot(t *testing.T) {
	_, err := takeSnapshot([]Root{{"home", filepath.Join(t.TempDir(), "missing")}})
	if err == nil || !strings.Contains(err.Error(), "cannot read watched root home") {
		t.Fatalf("err = %v; want a refusal naming the root", err)
	}
}

func TestTakeSnapshotListsWhatItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 directory")
	}
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	s, err := takeSnapshot([]Root{{"home", dir}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.unreadable) != 1 || !strings.HasPrefix(s.unreadable[0], "home:locked: ") {
		t.Fatalf("unreadable = %q; want the locked directory listed", s.unreadable)
	}
}

func TestSplitFields(t *testing.T) {
	f, rest := splitFields("  123   1  123 /Applications/Google Chrome Helper", 3)
	if !slices.Equal(f, []string{"123", "1", "123"}) || rest != "/Applications/Google Chrome Helper" {
		t.Fatalf("fields=%q rest=%q", f, rest)
	}
	if f, rest := splitFields("42", 1); !slices.Equal(f, []string{"42"}) || rest != "" {
		t.Fatalf("fields=%q rest=%q", f, rest)
	}
}

func TestTrackerFollowsDescendantsAndALeadersGroup(t *testing.T) {
	table := map[int]psRow{
		1:   {PID: 1, PPID: 0, PGID: 1, Start: "s1", Args: "launchd"},
		10:  {PID: 10, PPID: 9, PGID: 10, Start: "s10", Args: "agent"},
		11:  {PID: 11, PPID: 10, PGID: 10, Start: "s11", Args: "child"},
		12:  {PID: 12, PPID: 11, PGID: 10, Start: "s12", Args: "grandchild"},
		13:  {PID: 13, PPID: 1, PGID: 10, Start: "s13", Args: "daemonised"},
		20:  {PID: 20, PPID: 1, PGID: 20, Start: "s20", Args: "unrelated"},
		999: {PID: 999, PPID: 9, PGID: 9, Start: "s999", Args: "the agent's parent"},
	}
	var pids []int
	for _, r := range newTracker(10).update(table) {
		pids = append(pids, r.PID)
	}
	if want := []int{10, 11, 12, 13}; !slices.Equal(pids, want) {
		t.Fatalf("members = %v; want %v", pids, want)
	}

	// A pane process that does not lead its group shares it with whatever
	// started it; only its descendants are its own. The group rule stays off
	// for it, so not even a group carrying its pid (14) is adopted.
	notLeader := map[int]psRow{
		10: {PID: 10, PPID: 1, PGID: 5, Start: "s10", Args: "agent"},
		11: {PID: 11, PPID: 10, PGID: 5, Start: "s11", Args: "child"},
		5:  {PID: 5, PPID: 1, PGID: 5, Start: "s5", Args: "go test"},
		6:  {PID: 6, PPID: 5, PGID: 5, Start: "s6", Args: "sibling"},
		14: {PID: 14, PPID: 1, PGID: 10, Start: "s14", Args: "in a group named by the pane's pid"},
	}
	pids = nil
	for _, r := range newTracker(10).update(notLeader) {
		pids = append(pids, r.PID)
	}
	if want := []int{10, 11}; !slices.Equal(pids, want) {
		t.Fatalf("members = %v; want %v", pids, want)
	}
}

func TestTrackerKeepsAnOrphanAndRefusesARecycledPID(t *testing.T) {
	tr := newTracker(10)
	tr.update(map[int]psRow{
		10: {PID: 10, PPID: 1, PGID: 5, Start: "s10", Args: "agent"},
		11: {PID: 11, PPID: 10, PGID: 5, Start: "s11", Args: "child"},
	})
	// The agent exits; its child is reparented to pid 1 and stays a member.
	rows := tr.update(map[int]psRow{11: {PID: 11, PPID: 1, PGID: 5, Start: "s11", Args: "child"}})
	if len(rows) != 1 || rows[0].PID != 11 {
		t.Fatalf("rows = %+v; want the orphaned child", rows)
	}
	if !tr.stillOurs(rows[0]) {
		t.Fatal("the orphan has the start time it joined with; it is still ours")
	}
	if tr.stillOurs(psRow{PID: 11, PPID: 1, PGID: 77, Start: "s11-recycled", Args: "someone else"}) {
		t.Fatal("a recycled pid with another start time is not ours")
	}
	if tr.stillOurs(psRow{PID: 11, PPID: 1, PGID: 5, Args: "child"}) {
		t.Fatal("a row with no start time matched a member")
	}
}

func TestParseElicits(t *testing.T) {
	for name, tc := range map[string]struct {
		src  string
		want []string
		ok   bool
	}{
		"double quotes":    {"x=1\nDRIVE_ELICITS=\"send slash wait_turn\"\n", []string{"send", "slash", "wait_turn"}, true},
		"single + comment": {"DRIVE_ELICITS='slash send'   # live set\n", []string{"send", "slash"}, true},
		"first wins":       {"DRIVE_ELICITS=\"send\"\nDRIVE_ELICITS=\"slash\"\n", []string{"send"}, true},
		"indented ignored": {"  DRIVE_ELICITS=\"send\"\n", nil, false},
		"absent":           {"echo hi\n", nil, false},
	} {
		got, ok := ParseElicits(tc.src)
		if ok != tc.ok || !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v %v; want %v %v", name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestClassifyPrimitive(t *testing.T) {
	for name, tc := range map[string]struct {
		run  DriverRun
		want string
	}{
		"ok":                    {DriverRun{ExitCode: 0, Reason: "ok", ReasonFound: true}, ResultWorks},
		"stub line":             {DriverRun{ExitCode: 3, Reason: "nonzero(3)", ReasonFound: true, Output: "[driver] STUB: step type 'resume' not yet ported"}, ResultNotImplemented},
		"no arm":                {DriverRun{ExitCode: 2, Reason: "nonzero(2)", ReasonFound: true, Output: "[driver] unknown step type: resume"}, ResultNotImplemented},
		"code 3 alone":          {DriverRun{ExitCode: 3, Reason: "nonzero(3)", ReasonFound: true, Output: "[driver] REFUSED: slash '/x' is not staged"}, ResultFailed},
		"another step stubbed":  {DriverRun{ExitCode: 3, Reason: "nonzero(3)", ReasonFound: true, Output: "[driver] STUB: step type 'exit_clean' not yet ported"}, ResultFailed},
		"exit 0, no reason":     {DriverRun{ExitCode: 0}, ResultFailed},
		"exit 0, other reason":  {DriverRun{ExitCode: 0, Reason: "readiness_timeout", ReasonFound: true}, ResultFailed},
		"exit 1 with reason ok": {DriverRun{ExitCode: 1, Reason: "ok", ReasonFound: true}, ResultFailed},
		"timed out":             {DriverRun{ExitCode: -1, TimedOut: true}, ResultFailed},
		"did not start":         {DriverRun{ExitCode: -1, StartErr: "permission denied"}, ResultFailed},
	} {
		if got, why := ClassifyPrimitive("resume", tc.run); got != tc.want {
			t.Errorf("%s: %s (%s); want %s", name, got, why, tc.want)
		}
	}
}

func TestRecipeForStartsWithATurn(t *testing.T) {
	for _, p := range Primitives {
		var steps []recipeStep
		if err := json.Unmarshal([]byte(RecipeFor(p)), &steps); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if len(steps) < 3 || steps[0].Type != "send" || steps[1].Type != "wait_turn" || steps[2].Type != p {
			t.Errorf("%s: recipe %+v; want send, wait_turn, then %s", p, steps, p)
		}
	}
}

func TestScrubbedEnvDropsTheCallersAgentVariables(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/real/.claude")
	t.Setenv("CODEX_HOME", "/real/.codex")
	t.Setenv("XDG_CONFIG_HOME", "/real/.config")
	t.Setenv("OFP_TEST_KEY", "k")
	env := scrubbedEnv("/tmp/ofp-x/home", "/tmp/ofp-x/tmp", []string{"OFP_TEST_KEY"})
	joined := strings.Join(env, "\n")
	for _, leaked := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "XDG_CONFIG_HOME"} {
		if strings.Contains(joined, leaked+"=") {
			t.Errorf("%s reached the agent's environment", leaked)
		}
	}
	for _, want := range []string{"HOME=/tmp/ofp-x/home", "TMPDIR=/tmp/ofp-x/tmp", "OFP_TEST_KEY=k", "HERDR_SESSION=qa-none"} {
		if !slices.Contains(env, want) {
			t.Errorf("env lacks %s", want)
		}
	}
}

func TestMarkdownNamesBlindSpotsAndErrors(t *testing.T) {
	md := Markdown(&Report{Agent: "x", Error: "boom", BlindSpots: BlindSpots, Smoke: SkippedSmoke("--skip-smoke")})
	for _, want := range []string{"**ERROR: boom**", "What this probe cannot see", "Skipped: --skip-smoke"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
}

// TestMarkdownSaysStoppedEarlyOnlyWhenItDid: an error after all five actions
// ran (phase B's, or teardown's) is reported as that error; it did not stop
// the probe early, and the five actions it watched stand.
func TestMarkdownSaysStoppedEarlyOnlyWhenItDid(t *testing.T) {
	rep := &Report{Agent: "x", Error: "the driver declares no DRIVE_ELICITS"}
	for _, name := range []string{"start", "prompt", "approve", "interrupt", "exit"} {
		rep.Actions = append(rep.Actions, Action{Name: name, AgentAliveAtEnd: true})
	}
	md := Markdown(rep)
	if strings.Contains(md, "stopped early") {
		t.Errorf("probe.md says the probe stopped early, but all five actions ran:\n%s", md)
	}
	if !strings.Contains(md, "still alive when the probe ended it") {
		t.Errorf("probe.md does not say the agent was alive when the probe ended it:\n%s", md)
	}
}

func TestTrackerAdoptsNothingFromARootAtOrBelowInit(t *testing.T) {
	table := map[int]psRow{
		0:  {PID: 0, PPID: 0, PGID: 0, Start: "s0", Args: "kernel_task"},
		1:  {PID: 1, PPID: 0, PGID: 1, Start: "s1", Args: "launchd"},
		50: {PID: 50, PPID: 1, PGID: 50, Start: "s50", Args: "everything else"},
	}
	for _, root := range []int{0, 1} {
		if rows := newTracker(root).update(table); len(rows) != 0 {
			t.Fatalf("root %d adopted %+v; a root at or below init must track nothing", root, rows)
		}
	}
	// A real root whose parent is init still never adopts init itself.
	tr := newTracker(50)
	for _, r := range tr.update(table) {
		if r.PID <= 1 {
			t.Fatalf("tracker adopted pid %d", r.PID)
		}
	}
	if tr.stillOurs(table[1]) || tr.stillOurs(table[0]) {
		t.Fatal("init or below reads as ours")
	}
}

func TestKillableRefusesInitAndTheProbe(t *testing.T) {
	for _, pid := range []int{-1, 0, 1, os.Getpid(), os.Getppid()} {
		if killable(pid) {
			t.Errorf("killable(%d) = true", pid)
		}
	}
}
