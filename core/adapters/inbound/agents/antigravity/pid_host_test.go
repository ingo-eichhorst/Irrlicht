package antigravity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/internal/fakeproc"
)

// startStandIn runs a stand-in process as argv bin args... in project.
func startStandIn(t *testing.T, project, bin string, args ...string) int {
	t.Helper()
	return startStandInWith(t, project, bin, nil, args...)
}

// startStandInWith is startStandIn with a file open, which it closes here.
func startStandInWith(t *testing.T, project, bin string, open *os.File, args ...string) int {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := fakeproc.Command(t, bin, args...)
	cmd.Dir = project
	if open != nil {
		cmd.ExtraFiles = []*os.File{open}
		defer open.Close()
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// waitForPID polls DiscoverPID until it names want, to a deadline: a process is
// not in the process table with its own argv until its exec completes.
func waitForPID(t *testing.T, project string, want int) {
	t.Helper()
	start := time.Now()
	for {
		got, err := DiscoverPID(project, "", nil)
		if err == nil && got == want {
			return
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("DiscoverPID = (%d, %v) after %s, want the CLI process %d", got, err, elapsed, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestDiscoverPID_FindsTheCLIUnderBothNames runs the host's real process
// observer against live stand-ins. The second row is #2330's defect: Homebrew's
// `agy` is a script that execs a binary called `antigravity`.
func TestDiscoverPID_FindsTheCLIUnderBothNames(t *testing.T) {
	for name, bin := range map[string]string{
		"agy":                     "bin/agy",
		"agy below a spaced path": "Application Support/agy",
		"the Homebrew cask":       "Caskroom/antigravity-cli/1.6.4,4620199824064512/antigravity",
	} {
		t.Run(name, func(t *testing.T) {
			project := t.TempDir()
			waitForPID(t, project, startStandIn(t, project, filepath.Join(t.TempDir(), bin), "--model", "x"))
		})
	}
}

// TestDiscoverPID_LeavesOtherProcessesAlone: the IDE's binary is also called
// `antigravity` on Linux, and an editor may have a file called agy open. Both
// run in the project here, and the CLI beside them is the only match — which
// also proves the lookup ran.
func TestDiscoverPID_LeavesOtherProcessesAlone(t *testing.T) {
	project := t.TempDir()
	cli := startStandIn(t, project, filepath.Join(t.TempDir(), "bin/agy"))
	ide := startStandIn(t, project, filepath.Join(t.TempDir(), "antigravity/antigravity"), "--type=renderer")
	editor := startStandIn(t, project, filepath.Join(t.TempDir(), "bin/vim"), "/usr/local/bin/agy")
	waitForPID(t, project, cli)
	// Asked only when more than one process matched.
	pid, err := DiscoverPID(project, "", func(pids []int) int {
		t.Errorf("candidates %v, want only the CLI %d (the IDE is %d, the editor %d)", pids, cli, ide, editor)
		return 0
	})
	if err != nil || pid != cli {
		t.Errorf("DiscoverPID = (%d, %v), want the CLI %d", pid, err, cli)
	}
}

// TestHostGatePID_NamesOnlyTheNativeCLI: the host gate goes on judging the CLI
// called `agy` and no other. That DiscoverPID finds the Homebrew one in the same
// folder shows that it was there to be found.
func TestHostGatePID_NamesOnlyTheNativeCLI(t *testing.T) {
	project := t.TempDir()
	brew := startStandIn(t, project, filepath.Join(t.TempDir(), "Caskroom/antigravity-cli/1.6.4/antigravity"))
	waitForPID(t, project, brew)
	if pid, err := hostGatePID(project, "", nil); err != nil || pid != 0 {
		t.Errorf("hostGatePID = (%d, %v) beside the Homebrew CLI %d, want none", pid, err, brew)
	}
	native := t.TempDir()
	agy := startStandIn(t, native, filepath.Join(t.TempDir(), "bin/agy"))
	waitForPID(t, native, agy)
	if pid, err := hostGatePID(native, "", nil); err != nil || pid != agy {
		t.Errorf("hostGatePID = (%d, %v), want the native CLI %d", pid, err, agy)
	}
}

// TestDiscoverPID_FindsTheProcessThatHasItOpen asks the host's real process
// observer. The process runs in another folder than the conversation, so the
// folder cannot have named it.
func TestDiscoverPID_FindsTheProcessThatHasItOpen(t *testing.T) {
	for name, pathOf := range map[string]func(string) string{
		"the presence lock": presenceLockPath,
		"the store":         storePathForTranscript,
	} {
		t.Run(name, func(t *testing.T) {
			transcript := conversation{}.write(t)
			f, err := os.OpenFile(pathOf(transcript), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			want := startStandInWith(t, t.TempDir(), filepath.Join(t.TempDir(), "bin/agy"), f)
			start := time.Now()
			for {
				got, err := DiscoverPID(t.TempDir(), transcript, nil)
				if err == nil && got == want {
					break
				}
				if elapsed := time.Since(start); elapsed > 10*time.Second {
					t.Fatalf("DiscoverPID = (%d, %v) after %s, want %d", got, err, elapsed, want)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

// proc is a process of a row below: none, or a stand-in that runs.
type proc string

const (
	nobody proc = ""
	asked  proc = "agy"        // the one the question is about
	second proc = "second agy" // another CLI
	server proc = "server"     // `agy server run`, which has the files of other terminals open
	failed proc = "failed"     // the lookup cannot run
	folder      = "folder"     // DiscoverPID's answer when it matched by folder
)

// conversation is one in a fresh HOME, and which process has its files open.
type conversation struct {
	lock, store proc
	ide         bool
}

// write lays the conversation out and returns its transcript.
func (c conversation) write(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli")
	if c.ide {
		root = filepath.Join(t.TempDir(), ".gemini", "antigravity")
	}
	transcript := filepath.Join(root, "brain", "abc-123", systemGeneratedDirName, logsDirName, transcriptFilename)
	for _, path := range []string{presenceLockPath(transcript), storePathForTranscript(transcript), transcript} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return transcript
}

// whoRow is one conversation and what the rules must answer for it.
type whoRow struct {
	name       string
	c          conversation
	found      proc // DiscoverPID's answer
	free, held bool // whether it may have a free process, and that of one that is on no screen
}

// whoRows are the states a conversation can be in (see runsIn). It may never have
// a process another one is on the screen of.
var whoRows = []whoRow{
	{"on its screen", conversation{lock: asked, store: asked}, asked, true, true},
	{"on its screen, idle", conversation{lock: asked}, asked, true, true},
	{"a subagent, or in a second agy that got no lock", conversation{store: asked}, asked, true, true},
	{"that no process has open", conversation{}, folder, true, false},
	{"on another agy's screen", conversation{lock: second, store: second}, second, false, false},
	{"open in another agy", conversation{store: second}, second, false, false},
	{"on the screen of a shared server's terminal", conversation{lock: server, store: server}, folder, true, true},
	{"left open in a shared server", conversation{store: server}, folder, false, false},
	{"in the IDE", conversation{lock: asked, store: asked, ide: true}, nobody, false, false},
	{"in the IDE, that no process has open", conversation{ide: true}, nobody, false, false},
	{"whose lock cannot be looked up", conversation{lock: failed, store: asked}, failed, false, false},
	{"whose store cannot be looked up", conversation{store: failed}, failed, false, false},
}

type (
	discoverFunc = func(cwd, transcriptPath string, disambiguate func([]int) int) (int, error)
	claimFunc    = func(pid int, transcriptPath, holderPath string) bool
)

// whoFixture runs the processes and answers lookups from the rows.
type whoFixture struct {
	pids    map[proc]int
	writers map[string]proc // path -> who has it open
}

func newWhoFixture(t *testing.T) *whoFixture {
	t.Helper()
	bin := func() string { return filepath.Join(t.TempDir(), "bin/agy") }
	f := &whoFixture{writers: map[string]proc{}, pids: map[proc]int{
		asked:  startStandIn(t, t.TempDir(), bin()),
		second: startStandIn(t, t.TempDir(), bin()),
		server: startStandIn(t, t.TempDir(), bin(), "server", "run"),
		folder: 1 << 30,
	}}
	// Its argv is what tells the server, and is there once its exec completed.
	start := time.Now()
	for !isServer(processlifecycle.ReadArgv(f.pids[server])) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("argv of the server stand-in after 10s: %q", processlifecycle.ReadArgv(f.pids[server]))
		}
		time.Sleep(10 * time.Millisecond)
	}
	stubDiscover(t, []int{f.pids[folder]})
	orig := writerOf
	writerOf = func(path string) (int, error) {
		if f.writers[path] == failed {
			return 0, errors.New("lsof was killed")
		}
		return f.pids[f.writers[path]], nil
	}
	t.Cleanup(func() { writerOf = orig })
	return f
}

func (f *whoFixture) write(t *testing.T, c conversation) string {
	t.Helper()
	transcript := c.write(t)
	f.writers[presenceLockPath(transcript)] = c.lock
	f.writers[storePathForTranscript(transcript)] = c.store
	return transcript
}

// wrong returns what the two rules answer differently from the rows.
func (f *whoFixture) wrong(t *testing.T, discover discoverFunc, mayClaim claimFunc) (wrong []string) {
	t.Helper()
	offScreen := f.write(t, conversation{store: asked})
	onScreen := f.write(t, conversation{lock: asked})
	elsewhere := f.write(t, conversation{lock: second})
	inServer := f.write(t, conversation{lock: server})
	unknown := f.write(t, conversation{lock: failed})
	for _, row := range whoRows {
		transcript := f.write(t, row.c)
		pid, err := discover("/work/repo", transcript, nil)
		if pid != f.pids[row.found] || (err != nil) != (row.found == failed) {
			wrong = append(wrong, fmt.Sprintf("%s: DiscoverPID = (%d, %v), want %q of %v", row.name, pid, err, row.found, f.pids))
		}
		for _, q := range []struct {
			name, holder string
			want         bool
		}{
			{"a free process", "", row.free},
			{"that of one that is on no screen", offScreen, row.held},
			{"that of one that is on its screen", onScreen, false},
			{"that of one that is on another agy's screen", elsewhere, row.found == asked},
			{"that of one on the screen of a shared server's terminal", inServer, row.found == asked},
			{"that of one whose lock cannot be looked up", unknown, false},
		} {
			if got := mayClaim(f.pids[asked], transcript, q.holder); got != q.want {
				wrong = append(wrong, fmt.Sprintf("%s: may have %s: %v, want %v", row.name, q.name, got, q.want))
			}
		}
	}
	return wrong
}

func TestWhoGetsTheProcess(t *testing.T) {
	for _, w := range newWhoFixture(t).wrong(t, DiscoverPID, mayClaimPID) {
		t.Error(w)
	}
}

// TestWhoGetsTheProcess_Mutations is the committed mutation of each guard in the
// two rules: a copy of them with that guard taken out must be reported by a row.
// The copy without a mutation must not be, so that it is the rules it copies.
func TestWhoGetsTheProcess_Mutations(t *testing.T) {
	f := newWhoFixture(t)
	if wrong := f.wrong(t, discoverWithout(""), claimWithout("")); len(wrong) != 0 {
		t.Fatalf("the copy is not the rule:\n%s", strings.Join(wrong, "\n"))
	}
	for _, guard := range []string{"IDE", "error", "server", "asks the lock", "asks the store"} {
		if len(f.wrong(t, discoverWithout(guard), mayClaimPID)) == 0 {
			t.Errorf("no row reports DiscoverPID without the guard %q", guard)
		}
	}
	for _, guard := range []string{
		"IDE", "holder's error", "holder on pid's screen", "error", "runs in pid", "runs nowhere", "free",
		"holder on no screen", "on the server's screen", "server", "asks the lock", "asks the store",
	} {
		if len(f.wrong(t, DiscoverPID, claimWithout(guard))) == 0 {
			t.Errorf("no row reports mayClaimPID without the guard %q", guard)
		}
	}
}

func runsInWithout(guard, transcript string) (pid int, onScreen bool, err error) {
	if guard != "asks the lock" {
		if pid, err = writerOf(presenceLockPath(transcript)); err != nil || pid != 0 {
			return pid, true, err
		}
	}
	if guard != "asks the store" {
		pid, err = writerOf(storePathForTranscript(transcript))
	}
	return pid, false, err
}

func discoverWithout(guard string) discoverFunc {
	return func(cwd, transcript string, disambiguate func([]int) int) (int, error) {
		if guard != "IDE" && isIDEConversation(transcript) {
			return 0, nil
		}
		pid, _, err := runsInWithout(guard, transcript)
		server := guard != "server" && isServer(processlifecycle.ReadArgv(pid))
		if guard != "error" && err != nil || pid != 0 && !server {
			return pid, err
		}
		return discoverByCWD(processCmdPattern, cwd, lowestPID, isOtherProcess)
	}
}

// serverGivesWithout copies mayClaimPID's last rule: a guessed pid goes from a
// holder that is on no screen to a conversation on the screen of a shared
// server's terminal.
func serverGivesWithout(guard string, runs, holderShownBy int, onScreen bool) bool {
	return (guard == "holder on no screen" || holderShownBy == 0) &&
		(guard == "on the server's screen" || onScreen) &&
		(guard == "server" || isServer(processlifecycle.ReadArgv(runs)))
}

func claimWithout(guard string) claimFunc {
	return func(pid int, transcript, holder string) bool {
		if guard != "IDE" && isIDEConversation(transcript) {
			return false
		}
		holderShownBy, err := writerOf(presenceLockPath(holder))
		if guard != "holder's error" && err != nil || guard != "holder on pid's screen" && holderShownBy == pid {
			return false
		}
		runs, onScreen, err := runsInWithout(guard, transcript)
		switch {
		case guard != "error" && err != nil:
			return false
		case guard != "runs in pid" && runs == pid:
			return true
		case guard != "runs nowhere" && runs == 0:
			return guard == "free" || holder == ""
		}
		return serverGivesWithout(guard, runs, holderShownBy, onScreen)
	}
}

// TestIsServer: only the subcommand makes a server, not a prompt or
// a folder of that name.
func TestIsServer(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want bool
	}{
		{[]string{"/opt/homebrew/Caskroom/antigravity-cli/1.6.4/antigravity", "server", "run"}, true},
		{[]string{"agy", "remote-control", "start"}, true},
		{[]string{"agy", "--server", "-i", "server"}, false},
		{[]string{"agy", "-i", "server"}, false},
	} {
		if got := isServer(tc.argv); got != tc.want {
			t.Errorf("isServer(%q) = %v, want %v", tc.argv, got, tc.want)
		}
		if got := isOtherProcess(tc.argv); got != tc.want {
			t.Errorf("isOtherProcess(%q) = %v, want %v", tc.argv, got, tc.want)
		}
	}
}

// TestIsUsageRun: `agy usage` is no session, and nothing else is taken for it.
func TestIsUsageRun(t *testing.T) {
	for line, want := range map[string]bool{
		"agy --log-file /dev/null usage --json": true,
		"agy --log-file=/dev/null usage --json": true,
		"agy usage --json":                      true,
		"/opt/homebrew/Caskroom/antigravity-cli/1.6.7/antigravity --log-file /dev/null usage --json": true,
		"agy":                      false,
		"agy -p usage":             false,
		"agy --model usage":        false,
		"agy --log-file usage":     false,
		"agy --log-file /tmp/l -i": false,
		"agy --log-file=usage":     false,
		"":                         false,
	} {
		if got := isUsageRun(strings.Fields(line)); got != want {
			t.Errorf("isUsageRun(%q) = %v, want %v", line, got, want)
		}
	}
}
