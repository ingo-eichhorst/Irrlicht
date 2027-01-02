package codexresets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"irrlicht/core/ports/outbound"
)

// No test here runs the real codex: each one names a script it wrote itself, and
// TestInstalledCodex_OnlyTheDaemonsWiringNamesIt keeps the real one's finder out of
// every test.

// patient is a ceiling for scripts that answer at once, not a measured time: a busy
// host can take seconds to start a new program.
const patient = 60 * time.Second

// The lines a codex with two open resets answers with, and some it sends unasked.
const (
	helloAnswer   = `{"id":1,"result":{"userAgent":"codex","codexHome":"/home/` + secret + `"}}`
	countAnswer   = `{"id":2,"result":{"accountId":"account-one","rateLimits":{"planType":"plus"},"rateLimitResetCredits":{"availableCount":2,"credits":null}}}`
	detailsAnswer = `{"id":3,"result":{"accountId":"account-one","rateLimitResetCredits":{"availableCount":2,"credits":[{"id":"` + secret + `","resetType":"codexRateLimits","status":"available","grantedAt":1,"expiresAt":1900500000,"title":"Full reset","description":"` + secret + `"}]}}}`
	refusal       = `{"id":2,"error":{"code":-32600,"message":"authentication required for ` + secret + `"}}`
	notification  = `{"method":"configWarning","params":{"summary":"` + secret + `"}}`
	ownRequest    = `{"id":2,"method":"account/chatgptAuthTokens/refresh","params":{"reason":"` + secret + `"}}`
	// Both answers of detailsAnswer's account as they are kept.
	countKept   = `{"rateLimitResetCredits":{"availableCount":2,"credits":null}}`
	detailsKept = `{"rateLimitResetCredits":{"availableCount":2,"credits":[{"status":"available","title":"Full reset","expiresAt":1900500000}]}}`
)

// fakeCodex writes a script in codex's place. It records its arguments, its folder,
// its environment, its process id and every line it is sent in the returned
// directory, called DIR in the commands, and runs the commands for the message with
// that id. It ends when its input does, as codex does, and records that too.
func fakeCodex(t *testing.T, onHello, onCount, onDetails string) (codex Program, dir string) {
	t.Helper()
	dir = t.TempDir()
	path := filepath.Join(dir, "codex")
	body := "#!/bin/sh\necho \"$@\" >> 'DIR/args'\npwd -P > 'DIR/cwd'\nenv > 'DIR/env'\necho $$ > 'DIR/pid'\n: > 'DIR/sent'\n" +
		"while IFS= read -r line; do\n  printf '%s\\n' \"$line\" >> 'DIR/sent'\n  case \"$line\" in\n" +
		"  '{\"id\":1,'*) " + onHello + " ;;\n  '{\"id\":2,'*) " + onCount + " ;;\n  '{\"id\":3,'*) " + onDetails + " ;;\n  esac\ndone\n: > 'DIR/ended'\n"
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(body, "DIR", dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	return Program{Find: func() (string, error) { return path, nil }, Home: "/the/codex/home", Account: account, Timeout: patient}, dir
}

// say is the command that prints lines.
func say(lines ...string) string {
	out := ""
	for _, line := range lines {
		out += "echo '" + line + "'; "
	}
	return out + ":"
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

// TestProgram_RunsTheOneCommand: the exact arguments, the home folder, and an
// environment without the daemon's own secrets and with the session's CODEX_HOME.
func TestProgram_RunsTheOneCommand(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/a/folder/of/the/daemon")
	t.Setenv("HTTPS_PROXY", "http://proxy:3128")
	t.Setenv("CODEX_HOME", "/the/daemons/own")
	for _, v := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "ANTHROPIC_API_KEY", "IRRLICHT_HOME"} {
		t.Setenv(v, secret)
	}
	codex, dir := fakeCodex(t, say(helloAnswer), say(countAnswer), say(detailsAnswer))
	got, err := fetch(context.Background(), codex)
	if err != nil || got != detailsKept {
		t.Errorf("body = %s, %v, want %s", got, err, detailsKept)
	}
	if args := recorded(t, dir, "args"); args != "app-server" {
		t.Errorf("codex ran with %q", args)
	}
	if cwd := recorded(t, dir, "cwd"); cwd != home {
		t.Errorf("codex ran in %q, want the home folder %q", cwd, home)
	}
	recorded(t, dir, "ended") // codex ended by itself when its input did
	env := strings.Split(recorded(t, dir, "env"), "\n")
	for _, want := range []string{"HOME=" + home, "CODEX_HOME=/the/codex/home", "HTTPS_PROXY=http://proxy:3128",
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin:/usr/local/bin:/opt/homebrew/bin"} {
		if !slices.Contains(env, want) {
			t.Errorf("codex did not get %s", want)
		}
	}
	for _, entry := range env {
		if strings.Contains(entry, secret) || entry == "CODEX_HOME=/the/daemons/own" {
			t.Errorf("codex got %s", entry)
		}
	}
}

// closedList is every line Irrlicht may ever send to codex.
var closedList = []string{
	`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"irrlicht","title":"Irrlicht","version":"1"}}}`,
	`{"method":"initialized"}`,
	`{"id":2,"method":"account/rateLimits/read","params":{"excludeResetCreditDetails":true}}`,
	`{"id":3,"method":"account/rateLimits/read","params":{"excludeResetCreditDetails":false}}`,
}

// TestProgram_SendsTheClosedList: what codex gets, whatever it answers. The dates cost
// OpenAI a second request, so they are asked for only when a reset is open.
func TestProgram_SendsTheClosedList(t *testing.T) {
	none := strings.Replace(countAnswer, `"availableCount":2`, `"availableCount":0`, 1)
	listed := strings.Replace(detailsAnswer, `{"id":3`, `{"id":2`, 1) // a codex that does not know the option
	refused := strings.Replace(refusal, `"id":2`, `"id":3`, 1)
	other := strings.Replace(detailsAnswer, "account-one", "account-two", 1)
	for name, c := range map[string]struct {
		onCount, onDetails string
		sent               int
		want               string
		fails              bool
	}{
		"none open":                    {say(none), "", 3, strings.Replace(countKept, "2", "0", 1), false},
		"two open":                     {say(countAnswer), say(detailsAnswer), 4, detailsKept, false},
		"the list came at once":        {say(listed), "", 3, detailsKept, false},
		"the dates are refused":        {say(countAnswer), say(refused), 4, countKept, false},
		"codex ends before the dates":  {say(countAnswer), "exit 1", 4, countKept, false},
		"the dates of another account": {say(countAnswer), say(other), 4, "", true},
		"other lines in between":       {say(notification, "not JSON", ownRequest, `{"id":"2"}`, `{"id":7,"result":{}}`, countAnswer), say(notification, detailsAnswer), 4, detailsKept, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			codex, dir := fakeCodex(t, say(helloAnswer), c.onCount, c.onDetails+" :")
			got, err := fetch(context.Background(), codex)
			if got != c.want || (err != nil) != c.fails {
				t.Errorf("body = %s, %v, want %s", got, err, c.want)
			}
			if sent := strings.Split(recorded(t, dir, "sent"), "\n"); !slices.Equal(sent, closedList[:c.sent]) {
				t.Errorf("codex was sent %q, want %q", sent, closedList[:c.sent])
			}
		})
	}
}

// TestNoProductCodeNamesTheMethodThatUsesAReset: a used reset cannot be given back, so
// nothing that ships, and no script here, may name the method. The scan covers the
// product's source, the tools, the site and the scripts that drive real agents, and not
// this file, which names it.
func TestNoProductCodeNamesTheMethodThatUsesAReset(t *testing.T) {
	pattern := regexp.MustCompile(`reset[_-]?credits?["'/_. ]*consume|consume[_-]?account[_-]?rate[_-]?limit`)
	// The pattern alone takes minutes over all of this under -race, and few lines have
	// the word that every match has.
	forbidden := func(src []byte) []byte {
		for line := range bytes.Lines(bytes.ToLower(src)) {
			if !bytes.Contains(line, []byte("consume")) {
				continue
			}
			if found := pattern.Find(line); found != nil {
				return found
			}
		}
		return nil
	}
	if forbidden([]byte("a\naccount/rateLimitResetCredit/consume")) == nil || forbidden([]byte("ConsumeAccountRateLimitResetCreditParams")) == nil {
		t.Fatal("vacuity: the pattern does not match the method's own name")
	}
	root := filepath.Join("..", "..", "..", "..")
	read := map[string]int{}
	for _, tree := range []string{"core", "platforms", "tools", "site", filepath.Join("replaydata", "agents")} {
		err := filepath.WalkDir(filepath.Join(root, tree), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if slices.Contains([]string{"node_modules", ".build", ".vscode-test", "bin", "recordings"}, d.Name()) {
					return fs.SkipDir
				}
				return nil
			}
			if !slices.Contains([]string{".go", ".js", ".mjs", ".ts", ".tsx", ".swift", ".sh", ".py", ".html", ".json"}, filepath.Ext(path)) ||
				strings.HasSuffix(path, filepath.Join("codexresets", "program_test.go")) {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			read[tree]++
			if found := forbidden(src); found != nil {
				t.Errorf("%s names the method that uses a reset: %s", path, found)
			}
			return nil
		})
		if err != nil || read[tree] == 0 {
			t.Errorf("%s: read %d files, %v", tree, read[tree], err)
		}
	}
}

// TestProgram_FailuresAreClassifiedAndRepeatNothing: what codex prints is in no
// failure, and no failure is a count.
func TestProgram_FailuresAreClassifiedAndRepeatNothing(t *testing.T) {
	for name, c := range map[string]struct {
		onHello, onCount string
		want             outbound.QuotaFailureReason
		detail           string
	}{
		"not signed in":            {say(helloAnswer), say(refusal), outbound.QuotaFailureProvider, "not signed in with ChatGPT"},
		"another account":          {say(helloAnswer), say(strings.Replace(countAnswer, "account-one", "account-two", 1)), outbound.QuotaFailureProvider, "not about the account"},
		"no account in the answer": {say(helloAnswer), say(strings.Replace(countAnswer, `"account-one"`, "null", 1)), outbound.QuotaFailureProvider, "not about the account"},
		"null":                     {say(helloAnswer), say(`{"id":2,"result":{"accountId":"account-one","rateLimitResetCredits":null}}`), outbound.QuotaFailureProvider, "does not say how many"},
		"an old codex":             {say(helloAnswer), say(`{"id":2,"result":{"accountId":"account-one","rateLimits":{}}}`), outbound.QuotaFailureProvider, "does not say how many"},
		"an unknown command":       {"echo '" + secret + "' >&2; exit 2", "", outbound.QuotaFailureProvider, "ended without an answer"},
		"broken JSON":              {say(helloAnswer), "printf '{\"id\":2,\"result\":{\"" + secret + "'; exit 0", outbound.QuotaFailureProvider, "ended without an answer"},
		"killed":                   {"kill -9 $$", "", outbound.QuotaFailureProvider, "ended without an answer"},
		"too much on one line":     {say(helloAnswer), "head -c 300000 /dev/zero; : > 'DIR/hung'; exec sleep 60;", outbound.QuotaFailureResponseTooLarge, ""},
		"too much in many lines":   {say(helloAnswer), "yes '" + notification + "'", outbound.QuotaFailureResponseTooLarge, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			codex, dir := fakeCodex(t, c.onHello, c.onCount+" :", ":")
			body, err := fetch(context.Background(), codex)
			requireFailure(t, err, c.want, c.detail)
			// The one that hangs would last until the time limit, patient.
			if hung, err := os.Stat(filepath.Join(dir, "hung")); err == nil && time.Since(hung.ModTime()) > 20*time.Second {
				t.Errorf("codex was waited for %s after it gave no answer", time.Since(hung.ModTime()))
			}
			requireGone(t, "codex", processIn(t, filepath.Join(dir, "pid")))
			if body != "" {
				t.Errorf("an answer came back beside the failure: %s", body)
			}
		})
	}
}

func requireFailure(t *testing.T, err error, want outbound.QuotaFailureReason, detail string) {
	t.Helper()
	var q *outbound.QuotaError
	if !errors.As(err, &q) || q.Reason != want || !strings.Contains(q.Detail, detail) {
		t.Errorf("err = %v, want %s with %q", err, want, detail)
		return
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "account-") {
		t.Errorf("the failure repeats what codex printed: %v", err)
	}
}

// TestProgram_NothingRunsWithoutALoginOrAProgram, nor for a key that is not its own.
// codex would create its files in a home that is empty.
func TestProgram_NothingRunsWithoutALoginOrAProgram(t *testing.T) {
	codex, dir := fakeCodex(t, say(helloAnswer), say(countAnswer), say(detailsAnswer))
	noHome, noAccount, missing, noFinder := codex, codex, codex, codex
	noHome.Home, noAccount.Account, noFinder.Find = "", "", nil
	missing.Find = func() (string, error) { return "", errors.New("not there") }
	for name, c := range map[string]struct {
		codex  Program
		detail string
	}{"no home": {noHome, "no ChatGPT login"}, "no account": {noAccount, "no ChatGPT login"}, "not installed": {missing, "none of the places"}, "no finder": {noFinder, "none of the places"}} {
		t.Run(name, func(t *testing.T) {
			_, err := fetch(context.Background(), c.codex)
			requireFailure(t, err, outbound.QuotaFailureProvider, c.detail)
		})
	}
	_, err := codex.Fetch(context.Background(), outbound.AccountQuotaRequest{DestinationKey: "another"})
	requireFailure(t, err, outbound.QuotaFailureUnknownDestination, "")
	if _, err := os.Stat(filepath.Join(dir, "args")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("codex ran (%v)", err)
	}
}

// TestProgram_IsBounded: a codex that hangs is ended at the time limit, before its
// answer or after it. An answer that came is not lost with it.
func TestProgram_IsBounded(t *testing.T) {
	const hang = ": > 'DIR/hung'; exec sleep 300;"
	quick, _ := fakeCodex(t, say(helloAnswer), say(countAnswer), say(detailsAnswer))
	start := time.Now()
	if _, err := fetch(context.Background(), quick); err != nil {
		t.Fatal(err)
	}
	answering := time.Since(start)
	for name, c := range map[string]struct {
		onCount string
		answers bool
	}{
		"before the answer": {hang, false},
		"after the answer":  {say(strings.Replace(countAnswer, `"availableCount":2`, `"availableCount":0`, 1)) + "; " + hang, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// A busy host can take seconds to start the script. A limit that came before
			// the hang says nothing about it, so the next one is longer. The last one is
			// judged whatever happened.
			for limit := max(500*time.Millisecond, 2*answering); ; limit *= 2 {
				codex, dir := fakeCodex(t, say(helloAnswer), c.onCount, "")
				codex.Timeout = limit
				start := time.Now()
				body, err := fetch(context.Background(), codex)
				took := time.Since(start)
				_, hung := os.Stat(filepath.Join(dir, "hung"))
				if limit < 40*time.Second && (hung != nil || c.answers && err != nil) {
					continue
				}
				if hung != nil || took > limit+30*time.Second {
					t.Errorf("codex was ended after %s with a limit of %s (%v)", took, limit, hung)
				}
				if c.answers != (body != "") || c.answers != (err == nil) {
					t.Errorf("body = %q, %v", body, err)
				}
				if !c.answers {
					requireFailure(t, err, outbound.QuotaFailureTimeout, "")
				}
				requireGone(t, "codex", processIn(t, filepath.Join(dir, "pid")))
				return
			}
		})
	}
}

// TestProgram_ACancelEndsEverythingCodexStarted: a revoke cancels the context, and
// then neither codex nor a child of its own is left.
func TestProgram_ACancelEndsEverythingCodexStarted(t *testing.T) {
	codex, dir := fakeCodex(t, say(helloAnswer), "sleep 60 & echo $! > 'DIR/child'; wait", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := fetch(ctx, codex); done <- err }()
	child := processIn(t, filepath.Join(dir, "child"))
	cancel()
	requireFailure(t, <-done, outbound.QuotaFailureNetwork, "cancelled")
	requireGone(t, "codex", processIn(t, filepath.Join(dir, "pid")))
	requireGone(t, "its child", child)
}

// TestProgram_ACancelEndsTheReadOfAnOutputHeldOpen, here by a process that left codex's
// group, so that the cancel does not end it. The next poll waits for this one.
func TestProgram_ACancelEndsTheReadOfAnOutputHeldOpen(t *testing.T) {
	codex, dir := fakeCodex(t, say(helloAnswer),
		`perl -MPOSIX -e 'POSIX::setsid(); open(F, ">DIR/child"); print F "$$\n"; close F; sleep 60' & wait`, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := fetch(ctx, codex); done <- err }()
	child := processIn(t, filepath.Join(dir, "child"))
	defer func() { _ = syscall.Kill(child, syscall.SIGKILL) }()
	if group, err := syscall.Getpgid(child); err != nil || group != child {
		t.Fatalf("the child is in group %d (%v), not in one of its own, so this tests nothing", group, err)
	}
	cancel()
	select {
	case err := <-done:
		requireFailure(t, err, outbound.QuotaFailureNetwork, "cancelled")
	case <-time.After(15 * time.Second): // the child sleeps for 60
		t.Fatal("the output was still read 15s after the cancel")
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

// requireGone polls until pid is gone.
func requireGone(t *testing.T, name string, pid int) {
	t.Helper()
	for start := time.Now(); !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH); time.Sleep(10 * time.Millisecond) {
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("%s, process %d, still runs after %s", name, pid, took)
			_ = syscall.Kill(pid, syscall.SIGKILL)
			return
		}
	}
}

// TestInstalledCodex_LooksInFixedFoldersOnly looks for the file; nothing is run. A
// host with codex in a system folder answers with that one, before the home folder's.
func TestInstalledCodex_LooksInFixedFoldersOnly(t *testing.T) {
	_, dir := fakeCodex(t, "", "", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", dir)
	system, err := InstalledCodex()
	if err == nil && (filepath.Dir(system) == dir || !filepath.IsAbs(system)) {
		t.Fatalf("InstalledCodex = %q, found through PATH", system)
	}
	own := filepath.Join(home, ".local", "bin", "codex")
	if err := os.MkdirAll(filepath.Dir(own), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(own, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	want := system
	if want == "" {
		want = own
	}
	if got, err := InstalledCodex(); got != want || err != nil {
		t.Errorf("InstalledCodex = %q, %v, want %q", got, err, want)
	}
}

// TestInstalledCodex_OnlyTheDaemonsWiringNamesIt: a Program with the real finder runs
// the real codex, so no test may hold one, nor build the daemon's parts that do. Only
// the live probe has it, which needs a build tag. The scan covers every .go file of
// core but this one, which names what it forbids.
func TestInstalledCodex_OnlyTheDaemonsWiringNamesIt(t *testing.T) {
	root, here := filepath.Join("..", "..", ".."), filepath.Join("adapters", "outbound", "codexresets")
	wiring := filepath.Join("cmd", "irrlichd", "codexresets_effects.go")
	probe := filepath.Join(here, "live_probe_test.go")
	allowed := map[string][]string{
		"InstalledCodex":      {filepath.Join(here, "installed.go"), probe, wiring},
		"codexResetsEffects(": {wiring, filepath.Join("cmd", "irrlichd", "main.go")},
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
			t.Errorf("%s is in %q, want it in exactly %q: a test that has it runs the real codex", name, seen[name], want)
		}
	}
}

// TestClosedListIsJSON keeps a typing mistake out of the four lines.
func TestClosedListIsJSON(t *testing.T) {
	for _, m := range []message{hello, helloDone, askCount, askDetails} {
		if !json.Valid([]byte(m)) || !slices.Contains(closedList, string(m)) {
			t.Errorf("%s is no JSON, or not in the closed list", m)
		}
	}
}
