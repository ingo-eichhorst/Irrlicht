package claudeusage

import (
	"context"
	"encoding/json"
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

// No test here runs the real claude: each one names a script it wrote itself, and
// TestInstalledClaude_OnlyTheDaemonsWiringNamesIt keeps the real one's finder out of
// every test.

// patient is a ceiling for scripts that exit at once, not a measured time: a busy
// host can take seconds to start a new program.
const patient = 60 * time.Second

// secret is in everything the scripts print that must not get through.
const secret = "someone@example.com"

// usage is the body of an answer with a limit for one model.
const usage = `{"account":"` + secret + `","rate_limits_available":true,"rate_limits":{"limits":[` +
	`{"kind":"weekly_scoped","percent":7,"resets_at":"2027-01-09T07:00:00Z","scope":{"model":{"display_name":"Fable"}}}]}}`

// kept is what is kept of usage.
const kept = `{"limits":[{"name":"Fable","percent":7,"resets_at":"2027-01-09T07:00:00Z"}]}`

// reply is a line that answers the question with body.
func reply(body string) string {
	return `{"type":"control_response","response":{"subtype":"success","request_id":"` + questionID + `","response":` + body + `}}`
}

// fakeClaude writes a script in claude's place. It records its arguments, its folder,
// its environment, its process id and the first line it is sent in the returned
// directory, called DIR in script, then does what script says.
func fakeClaude(t *testing.T, script string) (claude Program, dir string) {
	t.Helper()
	dir = t.TempDir()
	path := filepath.Join(dir, "claude")
	body := "#!/bin/sh\nfor a; do echo \"[$a]\"; done > 'DIR/args'\npwd -P > 'DIR/cwd'\nenv > 'DIR/env'\n" +
		"echo $$ > 'DIR/pid'\nIFS= read -r line\nprintf '%s\\n' \"$line\" > 'DIR/question'\n" + script + "\n"
	body = strings.ReplaceAll(body, "DIR", dir)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return Program{Find: func() (string, error) { return path, nil }, WorkDir: filepath.Join(dir, "data", "run"), Timeout: patient}, dir
}

// answering is a script that prints lines, and ends when its input does, as claude
// does. What it is sent after the question goes to DIR/more.
func answering(lines ...string) string {
	return "echo '" + strings.Join(lines, "'\necho '") + "'\ncat > 'DIR/more'\necho ended > 'DIR/ended'"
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

// TestProgram_AsksOneQuestion: the exact arguments and message, an empty folder, an
// environment without the daemon's own secrets, and an end that claude comes to by
// itself.
func TestProgram_AsksOneQuestion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/a/folder/of/the/daemon")
	t.Setenv("HTTPS_PROXY", "http://proxy:3128")
	t.Setenv("LC_ALL", "C")
	t.Setenv("CLAUDE_CONFIG_DIR", "/the/daemons/own")
	for _, v := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_BASE_URL",
		"CLAUDE_CODE_USE_BEDROCK", "IRRLICHT_HOME"} {
		t.Setenv(v, secret)
	}
	claude, dir := fakeClaude(t, answering(`{"type":"system","text":"`+secret+`"}`, "no JSON, "+secret,
		`{"type":"control_response","response":{"subtype":"success","request_id":"another","response":{}}}`, reply(usage))+
		"\necho '"+secret+"' >&2")
	claude.ConfigDir = "/home/of/a second account"
	got, err := fetch(context.Background(), claude)
	if err != nil {
		t.Fatal(err)
	}
	if got != kept {
		t.Errorf("kept %s, want %s", got, kept)
	}
	if args, want := recorded(t, dir, "args"), "["+strings.Join(Args(), "]\n[")+"]"; args != want {
		t.Errorf("claude ran with\n%s\nwant\n%s", args, want)
	}
	if q := recorded(t, dir, "question"); q+"\n" != question || !json.Valid([]byte(q)) {
		t.Errorf("claude was asked %s", q)
	}
	if more := recorded(t, dir, "more"); more != "" {
		t.Errorf("claude was also sent %q", more)
	}
	if recorded(t, dir, "ended") != "ended" {
		t.Error("claude was ended before it had ended by itself")
	}
	work, err := filepath.EvalSymlinks(claude.WorkDir)
	if err != nil {
		t.Fatal(err)
	}
	if cwd := recorded(t, dir, "cwd"); cwd != work {
		t.Errorf("claude ran in %q, want Irrlicht's own folder %q", cwd, work)
	}
	env := strings.Split(recorded(t, dir, "env"), "\n")
	for _, want := range []string{"HOME=" + home, "PATH=" + programPath + ":" + dir, "HTTPS_PROXY=http://proxy:3128", "LC_ALL=C",
		"CLAUDE_CONFIG_DIR=/home/of/a second account", "DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1"} {
		if !slices.Contains(env, want) {
			t.Errorf("claude did not get %s", want)
		}
	}
	for _, entry := range env {
		if strings.Contains(entry, secret) {
			t.Errorf("claude got %s", entry)
		}
	}
}

// TestProgram_TheDefaultFolderIsNotNamed, because claude then looks for the login in
// another place.
func TestProgram_TheDefaultFolderIsNotNamed(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/the/daemons/own")
	claude, dir := fakeClaude(t, answering(reply(usage)))
	if _, err := fetch(context.Background(), claude); err != nil {
		t.Fatal(err)
	}
	if env := recorded(t, dir, "env"); strings.Contains(env, "CLAUDE_CONFIG_DIR") {
		t.Errorf("claude got a folder: %s", env)
	}
}

// TestProgram_AnAnswerStandsWhateverComesAfterIt: claude may end with an error or not
// at all once it has answered, and it may leave something running.
func TestProgram_AnAnswerStandsWhateverComesAfterIt(t *testing.T) {
	for name, script := range map[string]string{
		"an exit code":         "echo '" + reply(usage) + "'\nexit 3",
		"killed":               "echo '" + reply(usage) + "'\nkill -9 $$",
		"a process that hangs": "sleep 60 &\necho $! > 'DIR/child'\necho '" + reply(usage) + "'",
	} {
		claude, dir := fakeClaude(t, script)
		got, err := fetch(context.Background(), claude)
		if err != nil || got != kept {
			t.Errorf("%s: kept %q, %v", name, got, err)
		}
		if strings.Contains(script, "child") {
			requireEnded(t, map[string]int{"what claude left running": processIn(t, filepath.Join(dir, "child"))})
		}
	}
}

// TestProgram_FailuresSayWhyAndRepeatNothing: what claude prints, on either output, is
// in no failure.
func TestProgram_FailuresSayWhyAndRepeatNothing(t *testing.T) {
	refused := `{"type":"control_response","response":{"subtype":"error","request_id":"` + questionID + `","error":"Unsupported control request subtype: get_usage ` + secret + `"}}`
	for name, c := range map[string]struct {
		script string
		reason outbound.QuotaFailureReason
		says   string
	}{
		"not signed in":           {answering(reply(`{"rate_limits_available":false,"rate_limits":null}`)), outbound.QuotaFailureProvider, "not signed in with a subscription"},
		"limits it could not get": {answering(reply(`{"rate_limits_available":true,"rate_limits":null}`)), outbound.QuotaFailureProvider, "could not read the limits"},
		"an unknown request":      {answering(refused), outbound.QuotaFailureProvider, "does not know it"},
		"an unknown kind":         {answering(reply(strings.Replace(usage, "weekly_scoped", secret, 1))), outbound.QuotaFailureProvider, "a form Irrlicht does not know"},
		"another shape":           {answering(reply(`{"usage":"` + secret + `"}`)), outbound.QuotaFailureProvider, "expected shape"},
		"an older claude":         {"echo 'error: unknown option --tools, " + secret + "' >&2; exit 1", outbound.QuotaFailureProvider, "without an answer"},
		"prose":                   {"echo 'Please log in, " + secret + "'", outbound.QuotaFailureProvider, "without an answer"},
		"half an answer":          {"printf '" + reply(usage) + "'", outbound.QuotaFailureProvider, "without an answer"},
		"killed":                  {"kill -9 $$", outbound.QuotaFailureProvider, "without an answer"},
		"too much":                {"head -c 300000 /dev/zero", outbound.QuotaFailureResponseTooLarge, "more than an answer"},
		"too many lines":          {"yes '{\"type\":\"system\",\"text\":\"" + secret + "\"}'", outbound.QuotaFailureResponseTooLarge, "more than an answer"},
	} {
		claude, dir := fakeClaude(t, c.script)
		body, err := fetch(context.Background(), claude)
		requireFailure(t, name, err, c.reason, c.says)
		if body != "" {
			t.Errorf("%s: an answer came back beside the failure", name)
		}
		requireEnded(t, map[string]int{name: processIn(t, filepath.Join(dir, "pid"))})
	}
}

func requireFailure(t *testing.T, name string, err error, reason outbound.QuotaFailureReason, says string) {
	t.Helper()
	var q *outbound.QuotaError
	if !errors.As(err, &q) || q.Reason != reason || !strings.Contains(err.Error(), says) {
		t.Errorf("%s: err = %v, want %s with %q", name, err, reason, says)
		return
	}
	if strings.Contains(err.Error(), "example.com") {
		t.Errorf("%s: the failure repeats what claude printed: %v", name, err)
	}
}

// TestProgram_WithoutClaudeNothingRuns, and neither does it for a key that is not its
// own, nor without a folder to run in.
func TestProgram_WithoutClaudeNothingRuns(t *testing.T) {
	missing := Program{Find: func() (string, error) { return "", errors.New("not there") }, WorkDir: t.TempDir()}
	for name, p := range map[string]Program{"not installed": missing, "no finder": {WorkDir: t.TempDir()}} {
		_, err := fetch(context.Background(), p)
		requireFailure(t, name, err, outbound.QuotaFailureProvider, "in none of the places")
	}
	claude, dir := fakeClaude(t, answering(reply(usage)))
	_, err := claude.Fetch(context.Background(), outbound.AccountQuotaRequest{DestinationKey: "another"})
	requireFailure(t, "another key", err, outbound.QuotaFailureUnknownDestination, "")
	for _, folder := range []string{"", filepath.Join(dir, "claude", "below a file")} {
		claude.WorkDir = folder
		_, err = fetch(context.Background(), claude)
		requireFailure(t, "no folder", err, outbound.QuotaFailureProvider, "no folder")
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("claude ran (%v)", err)
	}
	gone := Program{Find: func() (string, error) { return filepath.Join(dir, "gone"), nil }, WorkDir: t.TempDir()}
	_, err = fetch(context.Background(), gone)
	requireFailure(t, "a program that is gone", err, outbound.QuotaFailureProvider, "could not be run")
}

// TestProgram_IsBounded: a claude that says nothing is told to end at the time limit,
// and one that does not listen is killed.
func TestProgram_IsBounded(t *testing.T) {
	for name, script := range map[string]string{
		"a hanging claude":           "exec sleep 60",
		"a claude that will not end": "trap '' TERM\nwhile :; do sleep 1; done",
	} {
		claude, dir := fakeClaude(t, script)
		claude.Timeout = 2 * time.Second
		start := time.Now()
		_, err := fetch(context.Background(), claude)
		requireFailure(t, name, err, outbound.QuotaFailureTimeout, "in time")
		if took := time.Since(start); took > 40*time.Second {
			t.Errorf("%s was waited for %s", name, took)
		}
		requireEnded(t, map[string]int{name: processIn(t, filepath.Join(dir, "pid"))})
	}
}

// TestProgram_AClaudeThatAnswersAndStaysIsBounded: one that does not end with its
// input is ended at the time limit, and its answer counts.
func TestProgram_AClaudeThatAnswersAndStaysIsBounded(t *testing.T) {
	claude, dir := fakeClaude(t, "echo '"+reply(usage)+"'\nexec sleep 60")
	claude.Timeout = 2 * time.Second
	got, err := fetch(context.Background(), claude)
	if err != nil || got != kept {
		t.Errorf("kept %q, %v", got, err)
	}
	requireEnded(t, map[string]int{"claude": processIn(t, filepath.Join(dir, "pid"))})
}

// TestProgram_ACancelEndsEverythingClaudeStarted: a revoke cancels the context, and
// then neither claude nor a child of its own is left.
func TestProgram_ACancelEndsEverythingClaudeStarted(t *testing.T) {
	claude, dir := fakeClaude(t, "sleep 60 & echo $! > 'DIR/child'\nwait")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := fetch(ctx, claude); done <- err }()
	child := processIn(t, filepath.Join(dir, "child"))
	cancel()
	requireFailure(t, "a cancelled run", <-done, outbound.QuotaFailureNetwork, "cancelled")
	requireEnded(t, map[string]int{"claude": processIn(t, filepath.Join(dir, "pid")), "its child": child})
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

// requireEnded polls until each process is gone.
func requireEnded(t *testing.T, processes map[string]int) {
	t.Helper()
	for name, pid := range processes {
		start := time.Now()
		for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			if took := time.Since(start); took > 20*time.Second {
				t.Errorf("%s, process %d, still runs after %s", name, pid, took)
				_ = syscall.Kill(pid, syscall.SIGKILL)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// TestInstalledClaude_LooksInFixedFoldersOnly looks for the file; nothing is run. A
// host with claude in a system folder answers with that one, before the home folder's.
func TestInstalledClaude_LooksInFixedFoldersOnly(t *testing.T) {
	_, dir := fakeClaude(t, "exit 0")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", dir)
	system, err := InstalledClaude()
	if err == nil && (filepath.Dir(system) == dir || !filepath.IsAbs(system)) {
		t.Fatalf("InstalledClaude = %q, found through PATH", system)
	}
	own := filepath.Join(home, ".local", "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(own), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(own, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := InstalledClaude(); got != system {
		t.Errorf("InstalledClaude = %q for a file that is no program", got)
	}
	if err := os.Chmod(own, 0o755); err != nil {
		t.Fatal(err)
	}
	want := system
	if want == "" {
		want = own
	}
	if got, err := InstalledClaude(); got != want || err != nil {
		t.Errorf("InstalledClaude = %q, %v, want %q", got, err, want)
	}
}

// TestInstalledClaude_OnlyTheDaemonsWiringNamesIt: a Program with the real finder runs
// the real claude, so no test may hold one, nor build the daemon's parts that do. Only
// the live probe has it, which needs a build tag. The scan covers every .go file of
// core but this one, which names what it forbids.
func TestInstalledClaude_OnlyTheDaemonsWiringNamesIt(t *testing.T) {
	root, here := filepath.Join("..", "..", ".."), filepath.Join("adapters", "outbound", "claudeusage")
	wiring := filepath.Join("cmd", "irrlichd", "claudeusage_effects.go")
	probe := filepath.Join(here, "live_probe_test.go")
	allowed := map[string][]string{
		"InstalledClaude":     {filepath.Join(here, "installed.go"), probe, wiring},
		"claudeUsageEffects(": {wiring, filepath.Join("cmd", "irrlichd", "main.go")},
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
			t.Errorf("%s is in %q, want it in exactly %q: a test that has it runs the real claude", name, seen[name], want)
		}
	}
}
