package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/adapters/outbound/claudeusage"
	"irrlicht/core/adapters/outbound/copilotaccountapi"
	"irrlicht/core/application/services"
)

// TestDaemonStartupSmoke boots real irrlichd daemons in child processes and
// verifies the startup surface survives every commit. It is fully hermetic
// and parallel-safe: HOME and IRRLICHT_HOME both point at fresh temp dirs
// (so it neither reads nor mutates the production install or the user's
// ~/.claude config), and IRRLICHT_BIND_ADDR=127.0.0.1:0 binds an OS-assigned
// port (so N worktrees can run it at once).
//
// Two boots:
//   - demo: IRRLICHT_DEMO_MODE=1 (watchers off; the daemon serves only
//     what's wired at startup). Asserts the addr file, GET /api/v1/agents
//     over TCP and the unix socket, and clean SIGTERM shutdown.
//   - ask: production permission mode WITHOUT demo. Asserts consent-first
//     (#570) on the path where effects could actually run — every declared
//     permission is pending and ~/.claude/settings.json was never created
//     (the pre-#570 daemon auto-created it at startup; demo mode skips the
//     install path entirely, so asserting there would prove nothing).
func TestDaemonStartupSmoke(t *testing.T) {
	// Build the daemon binary once for both boots. Done lazily here (not in
	// TestMain) so unrelated `go test -run …` invocations don't pay the cost.
	bin := buildIrrlichd(t)

	t.Run("demo", func(t *testing.T) {
		d := bootSmokeDaemon(t, bin, "IRRLICHT_DEMO_MODE=1")

		// 1. TCP round-trip.
		assertAgentsEndpoint(t, http.DefaultClient, "http://"+d.addr+"/api/v1/agents")

		// 2. Unix socket round-trip.
		sockPath := filepath.Join(d.stateDir, "irrlichd.sock")
		unixClient := unixSocketClient(sockPath)
		assertAgentsEndpoint(t, unixClient, "http://unix/api/v1/agents")

		// 3. Diagnostics bundle (#736): localhost GET returns a valid .tar.gz.
		assertBundleEndpoint(t, http.DefaultClient, "http://"+d.addr+"/debug/bundle")

		unixClient.CloseIdleConnections()
		d.shutdown(t)
	})

	t.Run("ask", func(t *testing.T) {
		d := bootSmokeDaemon(t, bin)

		// Consent-first: a fresh install answers nothing, so every declared
		// permission is pending and no file under the user's home was
		// modified — in particular ~/.claude/settings.json must not exist.
		// This boot runs the REAL ask-mode startup (permService.Start), so a
		// regression re-introducing boot-time hook install is caught here.
		assertPermissionsAllPending(t, http.DefaultClient, "http://"+d.addr+"/api/v1/permissions")
		if _, err := os.Stat(filepath.Join(d.homeDir, ".claude", "settings.json")); !os.IsNotExist(err) {
			t.Errorf("~/.claude/settings.json exists on a fresh consent-first install (stat err = %v)", err)
		}
		assertEveryRoutedSweepStarted(t, d)
		assertSweepStarted(t, d, services.CopilotSweepStartedMessage, copilotaccountapi.Name)
		assertSweepStarted(t, d, services.AntigravitySweepStartedMessage, antigravityusage.Name)
		assertSweepStarted(t, d, services.ClaudeModelLimitsSweepStartedMessage, claudeusage.Name)

		d.shutdown(t)
	})
}

// assertEveryRoutedSweepStarted waits until the booted daemon's own log says
// that the sweep of every declared routed provider runs. Nothing else shows
// it: a provider whose sweep main.go did not start is offered in the wizard,
// can be granted, and then never shows a reading.
func assertEveryRoutedSweepStarted(t *testing.T, d *smokeDaemon) {
	t.Helper()
	if len(routedAccountProviders) == 0 {
		t.Fatal("no routed provider is declared; there is nothing to check")
	}
	for _, provider := range routedAccountProviders {
		assertSweepStarted(t, d, services.SweepStartedMessage(provider.key.Hosts()...), provider.permission)
	}
}

// assertSweepStarted waits until the booted daemon's log holds want, the start
// message of the sweep behind permission.
func assertSweepStarted(t *testing.T, d *smokeDaemon, want, permission string) {
	t.Helper()
	var log []byte
	var err error
	if !pollUntil(t, 10*time.Second, 20*time.Millisecond, func() bool {
		log, err = os.ReadFile(d.eventsLog())
		return bytes.Contains(log, []byte(want))
	}) {
		t.Errorf("the daemon did not log %q within 10s (reading its log: %v, %d bytes): the %s consent row is offered, but no sweep runs", want, err, len(log), permission)
	}
}

// smokeDaemon is one booted child daemon plus its teardown handles.
type smokeDaemon struct {
	cmd      *exec.Cmd
	exited   chan struct{}
	stopped  bool
	homeDir  string
	stateDir string
	addrPath string
	addr     string
}

// bootSmokeDaemon starts the built daemon with fresh HOME/IRRLICHT_HOME temp
// dirs, an ephemeral port, and any extra env entries, then waits for the
// addr file. A kill-backstop is registered via t.Cleanup.
func bootSmokeDaemon(t *testing.T, bin string, extraEnv ...string) *smokeDaemon {
	t.Helper()
	// homeDir isolates ~/.claude hooks + Application Support logs; stateDir is
	// IRRLICHT_HOME (socket, addr file, recordings, history, permissions.json).
	return bootSmokeDaemonIn(t, bin, t.TempDir(), t.TempDir(), extraEnv...)
}

// bootSmokeDaemonIn is bootSmokeDaemon over caller-owned directories, for a
// test that has to seed state — permissions.json, an agent config — before the
// daemon reads it at startup.
func bootSmokeDaemonIn(t *testing.T, bin, homeDir, stateDir string, extraEnv ...string) *smokeDaemon {
	t.Helper()
	return bootSmokeDaemonWriting(t, nil, bin, homeDir, stateDir, extraEnv...)
}

// bootSmokeDaemonWriting is bootSmokeDaemonIn with the daemon's own stdout and
// stderr written to output (nil discards them).
func bootSmokeDaemonWriting(t *testing.T, output io.Writer, bin, homeDir, stateDir string, extraEnv ...string) *smokeDaemon {
	t.Helper()
	d := &smokeDaemon{
		homeDir:  homeDir,
		stateDir: stateDir,
		exited:   make(chan struct{}),
	}
	d.cmd = exec.Command(bin)
	// Sanitized, not merely extended: TestDaemonStartupSmoke's "ask" boot
	// asserts the permission mode IS "ask", so an ambient
	// IRRLICHT_PERMISSION_MODE=grant-all — which the onboarding recording rig
	// exports — failed it for the machine's reasons rather than the code's.
	// See sanitizedChildEnv.
	d.cmd.Env = append(sanitizedChildEnv(d.homeDir, d.stateDir), "IRRLICHT_BIND_ADDR=127.0.0.1:0")
	d.cmd.Env = append(d.cmd.Env, extraEnv...)
	d.cmd.Stdout, d.cmd.Stderr = output, output
	if err := d.cmd.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	// A single reaper goroutine owns cmd.Wait(); the backstop and the SIGTERM
	// path coordinate through `exited` rather than calling Wait themselves, so
	// Wait is never invoked twice (which `go test -race` flags as "Wait was
	// already called").
	go func() { _ = d.cmd.Wait(); close(d.exited) }()
	t.Cleanup(func() {
		if !d.stopped {
			_ = d.cmd.Process.Kill()
			<-d.exited
		}
	})
	dumpLogsOnFail(t, d.eventsLog())

	// The daemon writes its resolved address here once listening. 15s (not
	// 5s) gives waitForAddr's poll enough headroom on a heavily loaded
	// machine — this is already poll-based (20ms interval), so widening the
	// ceiling doesn't slow down the common case, only how long a genuinely
	// contended run gets before failing (issue #967).
	d.addrPath = filepath.Join(d.stateDir, "irrlichd.addr")
	d.addr = waitForAddr(t, d.addrPath, 15*time.Second)
	return d
}

// eventsLog is where the booted daemon logs, on every platform
// (logging.appSupportDir under HOME).
func (d *smokeDaemon) eventsLog() string {
	return filepath.Join(d.homeDir, "Library", "Application Support", "Irrlicht", "logs", "events.log")
}

// shutdown SIGTERMs the daemon, asserts a clean exit, and checks the addr
// file was removed. The timeout exceeds the daemon's own 5s graceful-
// shutdown budget so a clean (but not instant) shutdown isn't mistaken for
// a hang.
func (d *smokeDaemon) shutdown(t *testing.T) {
	t.Helper()
	// Drop client-side keep-alive conns so the daemon's graceful shutdown
	// isn't waiting on them.
	http.DefaultClient.CloseIdleConnections()
	if err := d.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	select {
	case <-d.exited:
	case <-time.After(6 * time.Second):
		_ = d.cmd.Process.Kill()
		<-d.exited
		d.stopped = true
		t.Fatalf("daemon did not exit within 6s of SIGTERM")
	}
	d.stopped = true
	if _, err := os.Stat(d.addrPath); !os.IsNotExist(err) {
		t.Errorf("addr file %s should be removed after shutdown, stat err = %v", d.addrPath, err)
	}
}

// waitForAddr polls until the addr file exists and is non-empty, returning its
// contents (host:port). Fails the test if it never appears.
func waitForAddr(t *testing.T, path string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			if addr := strings.TrimSpace(string(b)); addr != "" {
				return addr
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("daemon never wrote addr file %s within %s", path, timeout)
	return ""
}

// assertAgentsEndpoint GETs /api/v1/agents through the given client and checks
// the returned adapter names exactly match agents.All() — the registry the
// dashboard and Swift app rely on.
func assertAgentsEndpoint(t *testing.T, client *http.Client, url string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d, want 200", url, resp.StatusCode)
	}
	var entries []struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&entries); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}

	got := make([]string, len(entries))
	for i, e := range entries {
		got[i] = e.Name
	}
	want := make([]string, 0)
	for _, a := range agents.All() {
		want = append(want, a.Identity.Name)
	}
	if len(want) == 0 {
		t.Fatal("agents.All() is empty — test cannot verify the registry")
	}
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("GET %s returned %d agents %v, want %d %v", url, len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("GET %s agent names = %v, want %v", url, got, want)
		}
	}
}

// assertBundleEndpoint GETs /debug/bundle and verifies it streams a gzip+tar
// that decodes and contains version.txt — the diagnostics bundle (#736) over
// the loopback path the reporter's one-line curl uses.
func assertBundleEndpoint(t *testing.T, client *http.Client, url string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d, want 200", url, resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/gzip" {
		t.Errorf("GET %s: Content-Type = %q, want application/gzip", url, ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	entries := readBundleEntries(t, body)
	if _, ok := entries["version.txt"]; !ok {
		t.Errorf("bundle from %s missing version.txt", url)
	}
	assertHooksCollectedInDaemon(t, url, entries["hooks.json"])
	assertProbesCollectedInDaemon(t, url, entries["probes.json"])
}

// readBundleEntries decodes the gzip+tar bundle into name → contents.
func readBundleEntries(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("bundle is not valid gzip: %v", err)
	}
	entries := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return entries
		}
		if err != nil {
			t.Fatalf("bundle is not a valid tar: %v", err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read %s from bundle: %v", hdr.Name, err)
		}
		entries[hdr.Name] = data
	}
}

// assertHooksCollectedInDaemon checks that the LIVE daemon's bundle reports its
// hook counters as daemon-collected (issue #1364).
//
// This is the only thing that proves startup_http.go passes liveHookHealth. Every
// other test of hooks.json builds the service itself, and the service's
// nil-HookHealth branch is a perfectly valid, perfectly quiet output — so a
// daemon that forgot to wire the snapshot would emit the CLI form here and no
// unit test anywhere would notice.
func assertHooksCollectedInDaemon(t *testing.T, url string, raw []byte) {
	t.Helper()
	if len(raw) == 0 {
		t.Fatalf("bundle from %s missing hooks.json", url)
	}
	var hooks struct {
		CollectedFrom string `json:"collected_from"`
	}
	if err := json.Unmarshal(raw, &hooks); err != nil {
		t.Fatalf("hooks.json is not valid JSON: %v\n%s", err, raw)
	}
	if hooks.CollectedFrom != "daemon" {
		t.Errorf("hooks.json collected_from = %q, want \"daemon\" — the running daemon did not wire its hook counters into the bundle", hooks.CollectedFrom)
	}
}

// assertProbesCollectedInDaemon checks that the LIVE daemon's bundle reports
// its probe counters as daemon-collected (issue #1534).
//
// It is the twin of assertHooksCollectedInDaemon and exists for the same
// reason: the service's nil-ProbeHealth branch is a perfectly valid, perfectly
// quiet output, so a daemon that forgot to wire liveProbeHealth would emit the
// CLI form here and no unit test anywhere would notice. It is the only thing
// that proves startup_http.go passes it.
func assertProbesCollectedInDaemon(t *testing.T, url string, raw []byte) {
	t.Helper()
	if len(raw) == 0 {
		t.Fatalf("bundle from %s missing probes.json", url)
	}
	var probes struct {
		CollectedFrom string `json:"collected_from"`
		Probes        []struct {
			Probe string `json:"probe"`
		} `json:"probes"`
		HostGate []struct {
			Outcome string `json:"outcome"`
		} `json:"host_gate"`
	}
	if err := json.Unmarshal(raw, &probes); err != nil {
		t.Fatalf("probes.json is not valid JSON: %v\n%s", err, raw)
	}
	if probes.CollectedFrom != "daemon" {
		t.Errorf("probes.json collected_from = %q, want \"daemon\" — the running daemon did not wire its probe counters into the bundle", probes.CollectedFrom)
	}
	// A daemon form with no rows would satisfy the field above while carrying
	// no measurement at all: the snapshot publishes every declared kind, so an
	// empty list means the conversion in liveProbeHealth dropped them.
	if len(probes.Probes) == 0 {
		t.Errorf("probes.json reports itself as daemon-collected but carries no probe rows — every declared kind is published, including one that never ran")
	}
	// The same argument for #1525's rows, and it is not covered by the one
	// above: they ride the same snapshot but travel through their own
	// conversion in liveProbeHealth, so one can be wired and the other dropped.
	if len(probes.HostGate) == 0 {
		t.Errorf("probes.json reports itself as daemon-collected but carries no host_gate rows — every declared outcome is published, including one that never happened (#1525)")
	}
}

// permissionsSnapshotAgent mirrors one entry of GET /api/v1/permissions'
// "agents" array, used by assertPermissionsAllPending.
type permissionsSnapshotAgent struct {
	Name        string `json:"name"`
	Permissions []struct {
		Key   string `json:"key"`
		State string `json:"state"`
	} `json:"permissions"`
}

// countAgentsWithDeclaredPermissions returns how many agent adapters declare
// at least one permission — the expected size of the permissions snapshot's
// "agents" array minus the daemon-wide entries wired outside agents.All().
func countAgentsWithDeclaredPermissions() int {
	n := 0
	for _, a := range agents.All() {
		if len(a.Permissions) > 0 {
			n++
		}
	}
	return n
}

// assertAllPermissionsPending checks that every snapshot agent has at least
// one permission and every permission is in the "pending" state — the
// consent-first fresh-install invariant.
func assertAllPermissionsPending(t *testing.T, snapAgents []permissionsSnapshotAgent) {
	t.Helper()
	for _, a := range snapAgents {
		if len(a.Permissions) == 0 {
			t.Errorf("agent %s has no permissions in the snapshot", a.Name)
		}
		for _, p := range a.Permissions {
			if p.State != "pending" {
				t.Errorf("%s/%s state = %q, want pending on fresh install", a.Name, p.Key, p.State)
			}
		}
	}
}

// permissionsSnapshot mirrors GET /api/v1/permissions' response body.
type permissionsSnapshot struct {
	Mode   string                     `json:"mode"`
	Agents []permissionsSnapshotAgent `json:"agents"`
}

// fetchPermissionsSnapshot GETs and decodes the permissions snapshot, failing
// the test on any transport, status or decode problem.
func fetchPermissionsSnapshot(t *testing.T, client *http.Client, url string) permissionsSnapshot {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d, want 200", url, resp.StatusCode)
	}
	var snap permissionsSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
	return snap
}

// assertPermissionsAllPending GETs /api/v1/permissions and checks that every
// agent with declared permissions appears and every permission is pending —
// the consent-first fresh-install state.
func assertPermissionsAllPending(t *testing.T, client *http.Client, url string) {
	t.Helper()
	snap := fetchPermissionsSnapshot(t, client, url)
	if snap.Mode != "ask" {
		t.Fatalf("permission mode = %q, want ask", snap.Mode)
	}
	// Every agent adapter with declared permissions, plus the daemon-wide entries
	// consentCatalog appends outside agents.All(): one per routedAccountProviders
	// entry and one per login of it that an agent stores (issue #2396), and these
	// twelve: the Gas Town orchestrator, launcher-identity
	// capture, the kitty config patch, endpoint-route observation (#2002),
	// Muse's account-quota permission (issue #2007), Claude Code's
	// account-identity read (issue #2095), the worker-list orchestrator
	// (issue #2148), Mistral Vibe's browser-session permission (issue #2012),
	// the GitHub Copilot plan quota (issue #2011), the Antigravity plan
	// quota (issue #2366), the labels and the state on a Herdr pane
	// (issue #2373), Claude's weekly limits per model (issue #2410), and the record
	// of what agents accessed (issue #2375).
	want := 13 + countAgentsWithDeclaredPermissions()
	for _, provider := range routedAccountProviders {
		want += 1 + len(provider.logins)
	}
	if len(snap.Agents) != want {
		t.Fatalf("GET %s returned %d agents, want %d", url, len(snap.Agents), want)
	}
	assertAllPermissionsPending(t, snap.Agents)
}

// dumpLogsOnFail registers a cleanup that prints the daemon's event log when
// the test fails, so CI failures aren't silent.
func dumpLogsOnFail(t *testing.T, logPath string) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		if b, err := os.ReadFile(logPath); err == nil {
			t.Logf("daemon events.log:\n%s", b)
		}
	})
}
