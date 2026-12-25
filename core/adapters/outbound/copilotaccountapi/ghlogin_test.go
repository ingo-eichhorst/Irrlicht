package copilotaccountapi

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// No test here runs the real gh: each one names a script it wrote itself, and
// TestInstalledGH_OnlyTheDaemonsWiringNamesIt keeps the real one's finder out
// of every test.

// patient is a ceiling for scripts that exit at once, not a measured time: a
// busy host can take seconds to start a new program.
const patient = 60 * time.Second

const testToken = "gho_not-a-real-token-0123456789"

// fakeGH writes a script in gh's place. It records its arguments and its
// environment in the returned directory, called DIR in script, then does what
// script says.
func fakeGH(t *testing.T, script string) (login GHLogin, dir string) {
	t.Helper()
	dir = t.TempDir()
	path := filepath.Join(dir, "gh")
	body := "#!/bin/sh\necho \"$@\" >> 'DIR/args'\nenv > 'DIR/env'\n" + script + "\n"
	body = strings.ReplaceAll(body, "DIR", dir)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return GHLogin{Find: func() (string, error) { return path, nil }, Timeout: patient}, dir
}

// TestGHLogin_ReadsTheStoredLogin: the exact command, and an environment that
// cannot answer in the stored login's place.
func TestGHLogin_ReadsTheStoredLogin(t *testing.T) {
	for _, v := range tokenVariables {
		t.Setenv(v, "a-token-from-the-environment")
	}
	t.Setenv("HOME", "/home/of-the-user")
	login, dir := fakeGH(t, "echo '"+testToken+"'")
	cred, err := login.Resolve(context.Background())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := cred.Reveal(); got != testToken {
		t.Errorf("token = %q, want the one gh printed", got)
	}
	if args := readFile(t, filepath.Join(dir, "args")); string(args) != "auth token --hostname github.com\n" {
		t.Errorf("gh ran with %q, once, want `auth token --hostname github.com`", args)
	}
	env := strings.Split(string(readFile(t, filepath.Join(dir, "env"))), "\n")
	for _, v := range tokenVariables {
		if slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, v+"=") }) {
			t.Errorf("gh got %s, which it answers with instead of the stored login", v)
		}
	}
	for _, want := range append([]string{"HOME=/home/of-the-user"}, quietVariables...) {
		if !slices.Contains(env, want) {
			t.Errorf("gh did not get %s", want)
		}
	}
}

// TestGHLogin_FailuresSayWhatIsMissingAndNothingElse: a failure is classified
// as a missing credential, and never repeats what gh printed.
func TestGHLogin_FailuresSayWhatIsMissingAndNothingElse(t *testing.T) {
	const printed = "secret-in-the-output"
	long := strings.Repeat("a", maxTokenBytes+1)
	for name, c := range map[string]struct {
		script string
		want   error
	}{
		"no login":                   {"echo '" + printed + "' >&2; echo '" + printed + "'; exit 1", ErrNoLogin},
		"nothing printed":            {"exit 0", ErrNotAToken},
		"a sentence":                 {"echo 'not a token " + printed + "'", ErrNotAToken},
		"two lines":                  {"echo " + printed + "; echo " + printed, ErrNotAToken},
		"more than a token can hold": {"echo " + long, ErrNotAToken},
		"killed":                     {"kill -9 $$", ErrNoAnswer},
	} {
		login, _ := fakeGH(t, c.script)
		cred, err := login.Resolve(context.Background())
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
			continue
		}
		if cred.Reveal() != "" {
			t.Errorf("%s: a credential came back beside the failure", name)
		}
		if !strings.Contains(err.Error(), "credential unavailable") {
			t.Errorf("%s: %v does not say that the credential is unavailable", name, err)
		}
		if strings.Contains(err.Error(), printed) || strings.Contains(err.Error(), "aaaa") {
			t.Errorf("%s: the failure repeats what gh printed: %v", name, err)
		}
		if !KeepFailure(err) {
			t.Errorf("%s: gh would be started again on every retry, with a Keychain question each time", name)
		}
	}
}

// TestGHLogin_IsBounded: gh that hangs is ended at the timeout, and a revoke
// ends it at once. A child of its own that keeps its output open is not waited
// for.
func TestGHLogin_IsBounded(t *testing.T) {
	login, _ := fakeGH(t, "exec sleep 60")
	login.Timeout = 200 * time.Millisecond
	requireNoAnswerSoon(t, func() error { _, err := login.Resolve(context.Background()); return err })

	login, dir := fakeGH(t, "sleep 60 & echo $! > 'DIR/child'\nwait")
	child := childOf(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { child(); cancel() }()
	requireNoAnswerSoon(t, func() error { _, err := login.Resolve(ctx); return err })
	if child() == 0 {
		t.Error("vacuity: gh never started its child")
	}
}

// requireNoAnswerSoon: resolve ends as ErrNoAnswer well before the 60 s the
// scripts sleep.
func requireNoAnswerSoon(t *testing.T, resolve func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- resolve() }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoAnswer) {
			t.Errorf("err = %v, want %v", err, ErrNoAnswer)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("a hanging gh was still waited for after 40s")
	}
}

// childOf waits until the script in dir wrote its child's process id, returns
// it, and ends the child with the test.
func childOf(t *testing.T, dir string) func() int {
	t.Helper()
	read := sync.OnceValue(func() int {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			b, err := os.ReadFile(filepath.Join(dir, "child"))
			if err != nil || !strings.HasSuffix(string(b), "\n") {
				continue
			}
			pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			return pid
		}
		return 0
	})
	t.Cleanup(func() {
		if pid := read(); pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return read
}

func TestGHLogin_WithoutGHNothingRuns(t *testing.T) {
	missing := GHLogin{Find: func() (string, error) { return "", errors.New("not there") }}
	for name, login := range map[string]GHLogin{"not installed": missing, "no finder": {}} {
		_, err := login.Resolve(context.Background())
		if !errors.Is(err, ErrNoGH) {
			t.Errorf("%s: err = %v, want %v", name, err, ErrNoGH)
		}
		if KeepFailure(err) {
			t.Errorf("%s: the failure would outlive the installation of gh", name)
		}
	}
}

// TestInstalledGH_NeverSearchesPATH only looks for the file; nothing is run.
func TestInstalledGH_NeverSearchesPATH(t *testing.T) {
	_, dir := fakeGH(t, "exit 0")
	t.Setenv("PATH", dir)
	if got, err := InstalledGH(); err == nil && (filepath.Dir(got) == dir || !filepath.IsAbs(got)) {
		t.Errorf("InstalledGH = %q, found through PATH", got)
	}
}

// TestInstalledGH_OnlyTheDaemonsWiringNamesIt: a login reader with the real
// finder runs the real `gh auth token`, so no test may hold one, nor build the
// daemon's parts that do. The scan covers every .go file of core but this one,
// which names what it forbids.
func TestInstalledGH_OnlyTheDaemonsWiringNamesIt(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	wiring := filepath.Join("cmd", "irrlichd", "copilotaccountapi_effects.go")
	allowed := map[string][]string{
		"InstalledGH":               {filepath.Join("adapters", "outbound", "copilotaccountapi", "ghlogin.go"), wiring},
		"copilotAccountAPIEffects(": {wiring, filepath.Join("cmd", "irrlichd", "main.go")},
	}
	seen := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == filepath.Join("adapters", "outbound", "copilotaccountapi", "ghlogin_test.go") {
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
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range allowed {
		slices.Sort(seen[name])
		if !slices.Equal(seen[name], want) {
			t.Errorf("%s is in %q, want it in exactly %q: a test that has it runs the real gh", name, seen[name], want)
		}
	}
}
