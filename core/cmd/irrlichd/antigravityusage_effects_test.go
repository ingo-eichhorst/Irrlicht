package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/agentwiring"
	"irrlicht/core/adapters/inbound/agents/antigravity"
	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
	"irrlicht/core/internal/contracttesting"
)

// Issue #2366's daemon wiring, end to end: the production runner, parser,
// permission row, sweep and sessions endpoint, over a script in agy's place. No test
// here can run the real agy (a scan in antigravityusage's program_test.go). That
// runDaemon builds the parts with the real one and starts their sweep is
// TestDaemonStartupSmoke's.

// agySecret stands for everything in agy's output that Irrlicht must not keep.
const agySecret = "someone@example.com"

// agyScript is a script in agy's place that keeps a line for every run.
type agyScript struct {
	t    *testing.T
	path string
}

func newAgyScript(t *testing.T, body string) agyScript {
	t.Helper()
	a := agyScript{t: t, path: filepath.Join(t.TempDir(), "agy")}
	script := "#!/bin/sh\necho \"$@\" >> '" + a.path + ".runs'\n" + body + "\n"
	if err := os.WriteFile(a.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return a
}

// program is the production runner over the script. Its timeout is a ceiling for a
// busy host, not a measured time.
func (a agyScript) program() antigravityusage.Program {
	return antigravityusage.Program{Find: func() (string, error) { return a.path, nil }, Timeout: 60 * time.Second}
}

func (a agyScript) runs() []string {
	a.t.Helper()
	b, err := os.ReadFile(a.path + ".runs")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		a.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// agyAnswer is a paid plan's answer with resets still to come, because the daemon's
// parts run on the real clock, and with agySecret where agy prints prose.
func agyAnswer(now time.Time) (answer string, fiveHours, weekly time.Time) {
	fiveHours = now.Add(3 * time.Hour).UTC().Truncate(time.Second)
	weekly = now.Add(5 * 24 * time.Hour).UTC().Truncate(time.Second)
	answer = fmt.Sprintf(`{"status":"SUCCESS","response":"%[1]s","command":{"name":"usage","data":{"description":"%[1]s","groups":[`+
		`{"name":"%[1]s","buckets":[{"id":"gemini-weekly","description":"%[1]s","remaining_fraction":0.5,"reset_time":"%[2]s"},`+
		`{"id":"gemini-5h","remaining_fraction":0.75,"reset_time":"%[3]s"}]}]}}}`,
		agySecret, weekly.Format(time.RFC3339), fiveHours.Format(time.RFC3339))
	return answer, fiveHours, weekly
}

// antigravityDaemon is the daemon's own wiring of the Antigravity plan, over
// sessions whose metrics come from a recorded conversation and its store through the
// daemon's own metrics collector.
type antigravityDaemon struct {
	t       *testing.T
	repo    *filesystem.SessionRepository
	perms   *services.PermissionService
	sweeper *services.AntigravityUsageSweeper
	log     *keepingLog
	home    string // everything the daemon writes is below it
	http    *httptest.Server
}

func newAntigravityDaemon(t *testing.T, mode string, agy agyScript) *antigravityDaemon {
	t.Helper()
	d := &antigravityDaemon{t: t, home: t.TempDir(), log: &keepingLog{}}
	t.Setenv("HOME", d.home)
	t.Setenv("IRRLICHT_HOME", "")
	usage := newAntigravityUsage(services.NewAccountPoller(), agy.program())
	d.repo = filesystem.NewWithDir(filepath.Join(d.home, "instances"))
	push := services.NewPushService()
	detector := services.NewSessionDetector(nil, services.SessionDetectorDeps{
		PW: fsuProcessWatcher{}, Repo: d.repo, Log: d.log, Git: fsuGit{},
		Metrics: agentwiring.BuildMetricsCollector(agents.All()), Broadcaster: push, Version: "test",
	})
	d.perms = services.NewPermissionService(services.PermissionServiceDeps{
		Agents: []agent.Agent{antigravityusage.PermissionDeclaration(usage.Start, usage.Stop)},
		Store:  filesystem.NewPermissionStore(filepath.Join(d.home, "permissions")), Push: push, Log: d.log, Mode: mode,
	})
	d.perms.Start(context.Background())
	d.sweeper = usage.sweeper(detector, d.repo, d.perms, d.log)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions", handleGetSessions(&costAttachCache{}, d.repo, services.NewOrchestratorMonitor(nil, push, nil), nil, nil, nil, nil))
	d.http = httptest.NewServer(mux)
	t.Cleanup(d.http.Close)
	return d
}

// conversation lays a recorded agy conversation with its store out below folder,
// ".gemini/antigravity-cli" for the CLI or ".gemini/antigravity" for the desktop
// app, and saves the session the daemon makes of it, in this test's process.
func (d *antigravityDaemon) conversation(id, folder string) {
	d.t.Helper()
	const scenario = "../../../replaydata/agents/antigravity/scenarios/1-8_model-context-display/recordings/*/"
	path := filepath.Join(d.home, folder, "brain", id, ".system_generated", "logs", "transcript.jsonl")
	for pattern, to := range map[string]string{
		scenario + "transcript.jsonl":         path,
		scenario + "store/conversations/*.db": filepath.Join(d.home, folder, "conversations", id+".db"),
	} {
		found, err := filepath.Glob(pattern)
		if err != nil || len(found) != 1 {
			d.t.Fatalf("%s matches %q, %v, want one file", pattern, found, err)
		}
		b, err := os.ReadFile(found[0])
		if err != nil {
			d.t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			d.t.Fatal(err)
		}
		if err := os.WriteFile(to, b, 0o600); err != nil {
			d.t.Fatal(err)
		}
	}
	m, err := agentwiring.BuildMetricsCollector(agents.All()).ComputeMetrics(path, antigravity.AdapterName)
	if err != nil || m == nil || !strings.HasPrefix(m.ModelName, "gemini-") {
		d.t.Fatalf("ComputeMetrics = %+v, %v, want the store's gemini model id", m, err)
	}
	now := time.Now().Unix()
	if err := d.repo.Save(&session.SessionState{SessionID: id, Adapter: antigravity.AdapterName, State: session.StateReady,
		TranscriptPath: path, ProjectName: "p", PID: os.Getpid(), FirstSeen: now, UpdatedAt: now, Metrics: m}); err != nil {
		d.t.Fatal(err)
	}
}

func (d *antigravityDaemon) answer(grant bool) {
	d.t.Helper()
	if err := d.perms.Answer([]services.PermissionAnswer{{Agent: antigravityusage.Name, Permission: agent.AccountAPIPermissionKey, Grant: grant}}); err != nil {
		d.t.Fatal(err)
	}
}

// tick runs one sweep and returns the readings the API then serves, by session.
func (d *antigravityDaemon) tick() map[string]*session.RateLimitSnapshot {
	d.t.Helper()
	d.sweeper.RunOnce(context.Background())
	resp, err := http.Get(d.http.URL + "/api/v1/sessions")
	if err != nil {
		d.t.Fatal(err)
	}
	defer resp.Body.Close()
	var payload struct {
		Groups []struct {
			Agents []struct {
				SessionID string        `json:"session_id"`
				Metrics   metricsObject `json:"metrics"`
			} `json:"agents"`
		} `json:"groups"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		d.t.Fatal(err)
	}
	served := map[string]*session.RateLimitSnapshot{}
	for _, g := range payload.Groups {
		for _, a := range g.Agents {
			served[a.SessionID] = a.Metrics.RateLimit
		}
	}
	return served
}

// requireNothingElseKept: the consent text says that everything but the ids, shares
// and reset times is dropped.
func (d *antigravityDaemon) requireNothingElseKept() {
	d.t.Helper()
	files := 0
	err := filepath.WalkDir(d.home, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(b), agySecret) {
			d.t.Errorf("%s holds what agy printed beside the limits", path)
		}
		return err
	})
	if err != nil || files == 0 {
		d.t.Fatalf("looked at %d files below the daemon's home: %v", files, err)
	}
	if strings.Contains(strings.Join(d.log.lines, "\n"), agySecret) {
		d.t.Error("the log holds what agy printed beside the limits")
	}
}

// TestAntigravityPlan_EndToEnd follows a real agy conversation, and the same one as
// if the desktop app had written it, through a grant, a revoke and a second grant.
func TestAntigravityPlan_EndToEnd(t *testing.T) {
	answer, fiveHours, weekly := agyAnswer(time.Now())
	agy := newAgyScript(t, "echo '"+answer+"'\necho '"+agySecret+"' >&2")
	d := newAntigravityDaemon(t, config.PermissionModeAsk, agy)
	const cli, desktop = "cli-conversation", "desktop-conversation"
	d.conversation(cli, ".gemini/antigravity-cli")
	d.conversation(desktop, ".gemini/antigravity")
	want := []session.RateLimitWindow{
		{UsedPercent: 50, WindowMinutes: 10080, ResetsAt: weekly.Unix(), LimitKind: "allowance"},
		{UsedPercent: 25, WindowMinutes: 300, ResetsAt: fiveHours.Unix(), LimitKind: "allowance"},
	}
	for _, step := range []struct {
		when  string
		do    func()
		runs  int
		shown bool
	}{
		{"before any answer", func() {}, 0, false},
		{"granted", func() { d.answer(true) }, 1, true},
		{"a second tick", func() {}, 1, true},
		{"revoked", func() { d.answer(false) }, 1, false},
		{"granted again", func() { d.answer(true) }, 2, true},
	} {
		step.do()
		served := d.tick()
		got, listed := served[cli]
		if !listed || len(served) != 2 {
			t.Fatalf("%s: the API serves %d sessions, want both", step.when, len(served))
		}
		if step.shown && (got == nil || got.Provider != "google" || got.Product != "Antigravity (Gemini)" || !slices.Equal(got.Windows, want)) {
			t.Errorf("%s: the reading = %+v, want Antigravity with %+v", step.when, got, want)
		}
		if !step.shown && got != nil {
			t.Errorf("%s: a reading is shown: %+v", step.when, got)
		}
		if served[desktop] != nil {
			t.Errorf("%s: a conversation of the desktop app shows agy's plan: %+v", step.when, served[desktop])
		}
		if runs := agy.runs(); len(runs) != step.runs || slices.ContainsFunc(runs, func(r string) bool { return r != "--log-file /dev/null usage --json" }) {
			t.Errorf("%s: agy ran as %q, want `--log-file /dev/null usage --json` %d times", step.when, runs, step.runs)
		}
	}
	d.requireNothingElseKept()
}

// TestAntigravityPlan_GrantAllGrantsNothing: a grant-all daemon (the recording rig,
// ir:test-mac) must not run agy with the user's login.
func TestAntigravityPlan_GrantAllGrantsNothing(t *testing.T) {
	answer, _, _ := agyAnswer(time.Now())
	agy := newAgyScript(t, "echo '"+answer+"'")
	d := newAntigravityDaemon(t, config.PermissionModeGrantAll, agy)
	d.conversation("cli-conversation", ".gemini/antigravity-cli")
	if got, listed := d.tick()["cli-conversation"]; !listed || got != nil || len(agy.runs()) != 0 {
		t.Errorf("a grant-all daemon ran agy %d times and shows %+v (listed: %v)", len(agy.runs()), got, listed)
	}
}

// TestAntigravityPlan_RevokeEndsARunningAgy: a revoke does not wait for an agy that
// hangs, and ends it.
func TestAntigravityPlan_RevokeEndsARunningAgy(t *testing.T) {
	agy := newAgyScript(t, "exec sleep 60")
	d := newAntigravityDaemon(t, config.PermissionModeAsk, agy)
	d.conversation("cli-conversation", ".gemini/antigravity-cli")
	d.answer(true)
	ended := make(chan struct{})
	go func() { d.sweeper.RunOnce(context.Background()); close(ended) }()
	if !pollUntil(t, 30*time.Second, 10*time.Millisecond, func() bool { _, err := os.Stat(agy.path + ".runs"); return err == nil }) {
		t.Fatal("agy was not started within 30s")
	}
	d.answer(false)
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the sweep still waited for agy 30s after the revoke")
	}
}

// TestAntigravityPlan_EveryGrantLogsItsOwnFailure: turning the permission off and on
// is how a user tries again, so a try that fails the same way must say so again.
func TestAntigravityPlan_EveryGrantLogsItsOwnFailure(t *testing.T) {
	d := newAntigravityDaemon(t, config.PermissionModeAsk, newAgyScript(t, "exit 1"))
	d.conversation("cli-conversation", ".gemini/antigravity-cli")
	for grant := 1; grant <= 3; grant++ {
		d.answer(false)
		d.answer(true)
		d.tick()
		d.tick()
		failures := 0
		for _, line := range d.log.lines {
			if strings.Contains(line, "no current Antigravity plan reading for Gemini models") {
				failures++
			}
		}
		if failures != grant {
			t.Errorf("after grant %d and two ticks: %d failures logged, want %d: %q", grant, failures, grant, d.log.lines)
		}
	}
}

// openConversation holds one conversation that is open in agy, and takes the
// sweep's writes.
type openConversation struct{ snap *session.RateLimitSnapshot }

func (r *openConversation) ListAll() ([]*session.SessionState, error) {
	return []*session.SessionState{{SessionID: "c1", Adapter: antigravity.AdapterName, PID: 4711,
		TranscriptPath: "/home/.gemini/antigravity-cli/brain/c1/.system_generated/logs/transcript.jsonl",
		Metrics:        &session.SessionMetrics{ModelName: "gemini-4-helium", RateLimit: r.snap}}}, nil
}

func (r *openConversation) SetProviderRateLimit(_, _ string, snap *session.RateLimitSnapshot) bool {
	r.snap = snap
	return true
}

// TestAntigravityUsagePermission_GateContract drives the real effects behind the
// consent row through the shared contract. The observed effect is a conversation
// that shows the plan.
func TestAntigravityUsagePermission_GateContract(t *testing.T) {
	answer, _, _ := agyAnswer(time.Now())
	usage := newAntigravityUsage(services.NewAccountPoller(), &fixedBodyTransport{body: answer})
	repo := &openConversation{}
	var granted atomic.Bool
	sweeper := services.NewAntigravityUsageSweeper(services.AntigravityUsageSweeperDeps{
		Sessions: repo, Writer: repo, Poller: usage.poller, Transport: usage.agy, Granted: granted.Load, Grants: usage.grants.Load,
		Adapter: antigravity.AdapterName, IsCLI: antigravity.IsCLIConversation, Log: e2eLog{}, Interval: time.Minute,
	})
	perm := antigravityusage.PermissionDeclaration(usage.Start, usage.Stop).Permissions[0]
	contracttesting.AssertPermissionGated(t, contracttesting.PermissionGate{
		Key: perm.Key,
		// The declaration has one permission, so the key held open is a foreign
		// one (contracttesting.OnlyKey's doc).
		OtherKeys: []string{agent.HooksPermissionKey},
		SetState: contracttesting.OnlyKey(perm.Key, func(state permission.State) {
			granted.Store(state == permission.StateGranted)
			effect := func() error { return nil }
			switch state {
			case permission.StateGranted:
				effect = perm.Apply
			case permission.StateDenied:
				effect = perm.Remove
			}
			if err := effect(); err != nil {
				t.Errorf("the effect of %s: %v", state, err)
			}
		}),
		Exercise: func() { sweeper.RunOnce(context.Background()) },
		Observe:  func() bool { return repo.snap != nil },
	})
}
