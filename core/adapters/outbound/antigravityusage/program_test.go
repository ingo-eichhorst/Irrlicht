package antigravityusage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"irrlicht/core/ports/outbound"
)

// No test here runs the real agy: each one names a script it wrote itself, and
// TestInstalledAgy_OnlyTheDaemonsWiringNamesIt keeps the real one's finder out of
// every test.

// patient is a ceiling for scripts that exit at once, not a measured time: a busy
// host can take seconds to start a new program.
const patient = 60 * time.Second

// secret is in everything the scripts print that must not get through.
const secret = "someone@example.com"

const answer = `{"status":"SUCCESS","email":"` + secret + `","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-5h","remaining_fraction":0.5,"reset_time":"2027-01-01T18:00:00Z"}]}]}}}`

// fakeAgy writes a script in agy's place. It records its arguments, its folder,
// its environment and its process id in the returned directory, called DIR in script,
// then does what script says.
func fakeAgy(t *testing.T, script string) (agy Program, dir string) {
	t.Helper()
	dir = t.TempDir()
	path := filepath.Join(dir, "agy")
	body := "#!/bin/sh\necho \"$@\" >> 'DIR/args'\npwd -P > 'DIR/cwd'\nenv > 'DIR/env'\n" +
		"echo $$ > 'DIR/pid'\ncat > 'DIR/stdin'\n" + script + "\n"
	body = strings.ReplaceAll(body, "DIR", dir)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return Program{Find: func() (string, error) { return path, nil }, Timeout: patient}, dir
}

func fetch(ctx context.Context, p Program) (string, error) {
	resp, err := p.Fetch(ctx, outbound.AccountQuotaRequest{DestinationKey: DestinationKey})
	return string(resp.Body), err
}

func recorded(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// TestProgram_RunsTheOneCommand: the exact arguments, the home folder, an
// environment without the daemon's own secrets, and nothing on standard input.
func TestProgram_RunsTheOneCommand(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/a/folder/of/the/daemon")
	t.Setenv("HTTPS_PROXY", "http://proxy:3128")
	t.Setenv("LC_ALL", "C")
	for _, v := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "ANTHROPIC_API_KEY", "IRRLICHT_HOME"} {
		t.Setenv(v, secret)
	}
	agy, dir := fakeAgy(t, "echo '"+answer+"'")
	got, err := fetch(context.Background(), agy)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(answer, `"email":"`+secret+`",`, "", 1); got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	if args := recorded(t, dir, "args"); args != "--log-file /dev/null usage --json" {
		t.Errorf("agy ran with %q", args)
	}
	if cwd := recorded(t, dir, "cwd"); cwd != home {
		t.Errorf("agy ran in %q, want the home folder %q", cwd, home)
	}
	if in := recorded(t, dir, "stdin"); in != "" {
		t.Errorf("agy could read %q", in)
	}
	env := strings.Split(recorded(t, dir, "env"), "\n")
	for _, want := range []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HTTPS_PROXY=http://proxy:3128",
		"LC_ALL=C", "AGY_CLI_DISABLE_AUTO_UPDATE=true"} {
		if !slices.Contains(env, want) {
			t.Errorf("agy did not get %s", want)
		}
	}
	for _, entry := range env {
		if strings.Contains(entry, secret) {
			t.Errorf("agy got %s", entry)
		}
	}
}

// TestProgram_FailuresAreClassifiedAndRepeatNothing: what agy prints, on either
// output, is in no failure.
func TestProgram_FailuresAreClassifiedAndRepeatNothing(t *testing.T) {
	for name, c := range map[string]struct {
		script string
		want   outbound.QuotaFailureReason
	}{
		"not signed in":              {"echo 'Error: Please sign in, " + secret + "' >&2; exit 1", outbound.QuotaFailureProvider},
		"an answer, then a failure":  {"echo '" + answer + "'; exit 1", outbound.QuotaFailureProvider},
		"an agy without the command": {"echo 'Error: unknown command \"usage\" for \"agy\"' >&2; exit 1", outbound.QuotaFailureProvider},
		"an agy that prints help":    {"echo 'Usage: agy, " + secret + "'", outbound.QuotaFailureProvider},
		"nothing printed":            {"exit 0", outbound.QuotaFailureProvider},
		"broken JSON":                {"echo '{\"status\":\"" + secret + "'", outbound.QuotaFailureProvider},
		"killed":                     {"kill -9 $$", outbound.QuotaFailureProvider},
		"too much":                   {"echo '" + answer + "'; head -c 70000 /dev/zero", outbound.QuotaFailureResponseTooLarge},
	} {
		agy, _ := fakeAgy(t, c.script)
		body, err := fetch(context.Background(), agy)
		requireFailure(t, name, err, c.want)
		if body != "" {
			t.Errorf("%s: an answer came back beside the failure", name)
		}
	}
}

func requireFailure(t *testing.T, name string, err error, want outbound.QuotaFailureReason) {
	t.Helper()
	var q *outbound.QuotaError
	if !errors.As(err, &q) || q.Reason != want {
		t.Errorf("%s: err = %v, want %s", name, err, want)
		return
	}
	if strings.Contains(err.Error(), "example.com") {
		t.Errorf("%s: the failure repeats what agy printed: %v", name, err)
	}
}

// TestProgram_WithoutAgyNothingRuns, and neither does it for a key that is not its
// own.
func TestProgram_WithoutAgyNothingRuns(t *testing.T) {
	missing := Program{Find: func() (string, error) { return "", errors.New("not there") }}
	for name, p := range map[string]Program{"not installed": missing, "no finder": {}} {
		_, err := fetch(context.Background(), p)
		requireFailure(t, name, err, outbound.QuotaFailureProvider)
	}
	agy, dir := fakeAgy(t, "echo '"+answer+"'")
	_, err := agy.Fetch(context.Background(), outbound.AccountQuotaRequest{DestinationKey: "another"})
	requireFailure(t, "another key", err, outbound.QuotaFailureUnknownDestination)
	if _, err := os.Stat(filepath.Join(dir, "args")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("agy ran for a key that is not its own (%v)", err)
	}
}

// TestProgram_IsBounded: an agy that hangs is ended at the time limit.
func TestProgram_IsBounded(t *testing.T) {
	agy, _ := fakeAgy(t, "exec sleep 60")
	agy.Timeout = 200 * time.Millisecond
	start := time.Now()
	_, err := fetch(context.Background(), agy)
	requireFailure(t, "a hanging agy", err, outbound.QuotaFailureTimeout)
	if took := time.Since(start); took > 40*time.Second {
		t.Errorf("a hanging agy was waited for %s", took)
	}
}

// TestProgram_ACancelEndsEverythingAgyStarted: a revoke cancels the context, and
// then neither agy nor a child of its own is left.
func TestProgram_ACancelEndsEverythingAgyStarted(t *testing.T) {
	agy, dir := fakeAgy(t, "sleep 60 & echo $! > 'DIR/child'\nwait")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := fetch(ctx, agy); done <- err }()
	child := processIn(t, filepath.Join(dir, "child"))
	cancel()
	requireFailure(t, "a cancelled run", <-done, outbound.QuotaFailureNetwork)
	for name, pid := range map[string]int{"agy": processIn(t, filepath.Join(dir, "pid")), "its child": child} {
		if took, gone := endsWithin(pid, 20*time.Second); !gone {
			t.Errorf("%s, process %d, still runs %s after the cancel", name, pid, took)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// processIn waits for the process id a script writes to path.
func processIn(t *testing.T, path string) int {
	t.Helper()
	start := time.Now()
	for time.Since(start) < 40*time.Second {
		if b, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(b), "\n") {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s names no process after %s", path, time.Since(start))
	return 0
}

// endsWithin polls until pid is gone, and says how long that took.
func endsWithin(pid int, limit time.Duration) (took time.Duration, gone bool) {
	start := time.Now()
	for {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return time.Since(start), true
		}
		if took = time.Since(start); took > limit {
			return took, false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestInstalledAgy_LooksInFixedFoldersOnly looks for the file; nothing is run. A
// host with agy in a system folder answers with that one, before the home folder's.
func TestInstalledAgy_LooksInFixedFoldersOnly(t *testing.T) {
	_, dir := fakeAgy(t, "exit 0")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", dir)
	system, err := InstalledAgy()
	if err == nil && (filepath.Dir(system) == dir || !filepath.IsAbs(system)) {
		t.Fatalf("InstalledAgy = %q, found through PATH", system)
	}
	own := filepath.Join(home, ".local", "bin", "agy")
	if err := os.MkdirAll(filepath.Dir(own), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(own, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := InstalledAgy(); got != system {
		t.Errorf("InstalledAgy = %q for a file that is no program", got)
	}
	if err := os.Chmod(own, 0o755); err != nil {
		t.Fatal(err)
	}
	want := system
	if want == "" {
		want = own
	}
	if got, err := InstalledAgy(); got != want || err != nil {
		t.Errorf("InstalledAgy = %q, %v, want %q", got, err, want)
	}
}

// TestInstalledAgy_OnlyTheDaemonsWiringNamesIt: a Program with the real finder runs
// the real agy, so no test may hold one, nor build the daemon's parts that do. Only
// the live probe has it, which needs a build tag. The scan covers every .go file of
// core but this one, which names what it forbids.
func TestInstalledAgy_OnlyTheDaemonsWiringNamesIt(t *testing.T) {
	root, here := filepath.Join("..", "..", ".."), filepath.Join("adapters", "outbound", "antigravityusage")
	wiring := filepath.Join("cmd", "irrlichd", "antigravityusage_effects.go")
	probe := filepath.Join(here, "live_probe_test.go")
	allowed := map[string][]string{
		"InstalledAgy":             {filepath.Join(here, "installed.go"), probe, wiring},
		"antigravityUsageEffects(": {wiring, filepath.Join("cmd", "irrlichd", "main.go")},
	}
	seen := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == filepath.Join(here, "program_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for name := range allowed {
			if strings.Contains(string(src), name) {
				seen[name] = append(seen[name], rel)
			}
		}
		if rel == probe && !strings.HasPrefix(string(src), "//go:build live_probe\n") {
			t.Errorf("%s is built without the live_probe tag", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range allowed {
		slices.Sort(seen[name])
		if !slices.Equal(seen[name], want) {
			t.Errorf("%s is in %q, want it in exactly %q: a test that has it runs the real agy", name, seen[name], want)
		}
	}
}
