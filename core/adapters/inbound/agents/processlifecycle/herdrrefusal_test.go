package processlifecycle

import (
	"context"
	"strings"
	"testing"

	"irrlicht/core/internal/contracttesting"
	"irrlicht/core/internal/fakeherdr"
)

// captureRefusals installs a fresh log and forgets what was logged before.
func captureRefusals(t *testing.T) *contracttesting.RecordingLogger {
	t.Helper()
	log := &contracttesting.RecordingLogger{}
	reset := func() {
		herdrRefusals.mu.Lock()
		defer herdrRefusals.mu.Unlock()
		herdrRefusals.logged = map[herdrRefusal]bool{}
	}
	reset()
	LogHerdrRefusals(log)
	t.Cleanup(func() { LogHerdrRefusals(nil); reset() })
	return log
}

// Every method this package calls, asked of a server that refuses a request
// without params as herdr 0.8.0 does (#2374).
func TestHerdrAcceptsEveryRequestTheDaemonSends(t *testing.T) {
	log := captureRefusals(t)
	dir := shortTempDir(t)
	f := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{"w1:p1": {CWD: "/work", ShellPID: 100, Foreground: []int{101}}}}
	sock := startHerdr(t, f, dir, "factory")

	if panes, ok := herdrPanes(context.Background(), sock); !ok || len(panes) != 1 {
		t.Errorf("pane.list: panes=%v answered=%v, want the one pane", panes, ok)
	}
	if info, ok := herdrPaneProcessInfo(context.Background(), sock, "w1:p1"); !ok || !processInfoNames(info, 101) {
		t.Errorf("pane.process_info: info=%+v answered=%v, want process 101", info, ok)
	}
	if len(log.Errors()) != 0 {
		t.Errorf("the server refused a request: %v", log.Errors())
	}
}

// A refusal is logged once per server and code, with the server's name, the
// method and the code. A second code from the same server gets its own line:
// pane_not_found is ordinary, and must not hide an invalid_request.
func TestHerdrRefusalIsLoggedOncePerServerAndCode(t *testing.T) {
	log := captureRefusals(t)
	dir := shortTempDir(t)
	var socks []string
	var servers []*fakeherdr.Server
	for _, name := range []string{"factory", "other"} {
		f := &fakeherdr.Server{}
		f.Refuse("invalid_request")
		socks, servers = append(socks, startHerdr(t, f, dir, name)), append(servers, f)
	}
	for range 3 {
		for _, sock := range socks {
			if _, ok := herdrPanes(context.Background(), sock); ok {
				t.Fatal("a refused request counted as answered")
			}
		}
	}
	if servers[0].Calls("pane.list") != 3 {
		t.Fatalf("server saw %d requests, want 3", servers[0].Calls("pane.list"))
	}
	if len(log.Errors()) != 2 {
		t.Fatalf("lines = %q, want one per server", log.Errors())
	}
	for _, want := range []string{`"factory"`, "pane.list", `"invalid_request"`} {
		if !strings.Contains(log.Errors()[0], want) {
			t.Errorf("line %q does not name %s", log.Errors()[0], want)
		}
	}

	f := &fakeherdr.Server{}
	sock := startHerdr(t, f, dir, "third")
	herdrPaneProcessInfo(context.Background(), sock, "w9:p9")
	f.Refuse("invalid_request")
	herdrPanes(context.Background(), sock)
	if len(log.Errors()) != 4 || !strings.Contains(log.Errors()[2], "pane_not_found") || !strings.Contains(log.Errors()[3], "invalid_request") {
		t.Errorf("lines = %q, want a line for each of the third server's two codes", log.Errors()[2:])
	}
}
