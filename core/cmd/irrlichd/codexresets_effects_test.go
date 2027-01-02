package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/agentwiring"
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/outbound/codexresets"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
	"irrlicht/core/internal/contracttesting"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// Issue #2380's daemon wiring, end to end: the production runner, parser, permission
// row, sweep, transcript pass and sessions endpoint, over a script in codex's place.
// No test here can run the real codex (a scan in codexresets' program_test.go). That
// runDaemon builds the parts with the real one and starts their sweep is
// TestDaemonStartupSmoke's.

const (
	// codexSecret stands for everything in codex's output that Irrlicht must not keep.
	codexSecret    = "someone@example.com"
	codexAccount   = "account-one"
	codexResetsSID = "01999999-0000-7000-8000-000000002380"
)

// codexScript is a script in codex's place that keeps a line for every run, and
// answers each read with the commands in onRead. $id is the read's.
type codexScript struct {
	t    *testing.T
	path string
}

func newCodexScript(t *testing.T, onRead string) codexScript {
	t.Helper()
	c := codexScript{t: t, path: filepath.Join(t.TempDir(), "codex")}
	script := "#!/bin/sh\necho \"$@ in $CODEX_HOME\" >> '" + c.path + ".runs'\necho '" + codexSecret + "' >&2\n" +
		"while IFS= read -r line; do\n  id=${line#*:}; id=${id%%,*}\n  case \"$line\" in\n" +
		"  *initialize\\\"*) echo '{\"id\":1,\"result\":{\"userAgent\":\"" + codexSecret + "\"}}' ;;\n" +
		"  *rateLimits/read*) " + onRead + " ;;\n  esac\ndone\n"
	if err := os.WriteFile(c.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return c
}

// codexSays is the answer of a codex that has two resets open, and describes one.
func codexSays(account string, expires int64) string {
	return fmt.Sprintf(`echo "{\"id\":$id,\"result\":{\"accountId\":\"%s\",\"rateLimits\":{\"planType\":\"%[2]s\"},`+
		`\"rateLimitResetCredits\":{\"availableCount\":2,\"credits\":[{\"id\":\"%[2]s\",\"status\":\"available\",`+
		`\"resetType\":\"codexRateLimits\",\"expiresAt\":%[3]d,\"title\":\"Full reset\",\"description\":\"%[2]s\"}]}}}"`,
		account, codexSecret, expires)
}

// program is the production runner over the script. Its timeout is a ceiling for a
// busy host, not a measured time.
func (c codexScript) program(identityFile, account string) outbound.AccountQuotaTransport {
	return codexresets.Program{Find: func() (string, error) { return c.path, nil }, Home: codex.HomeOf(identityFile), Account: account, Timeout: 60 * time.Second}
}

func (c codexScript) runs() []string {
	c.t.Helper()
	b, err := os.ReadFile(c.path + ".runs")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		c.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// codexDaemon is the daemon's own wiring of the limit resets, over a Codex session
// whose reading comes from its rollout file and whose account comes from the login
// file beside it, both through the daemon's own readers.
type codexDaemon struct {
	t         *testing.T
	repo      *filesystem.SessionRepository
	perms     *services.PermissionService
	detector  *services.SessionDetector
	watcher   *codexWatcher
	rollout   string // the session's file
	sweeper   *services.CodexResetsSweeper
	log       *keepingLog
	home      string // everything the daemon writes is below it
	codexHome string
	http      *httptest.Server
}

func newCodexDaemon(t *testing.T, mode string, script codexScript) *codexDaemon {
	t.Helper()
	d := &codexDaemon{t: t, home: t.TempDir(), log: &keepingLog{}}
	d.codexHome = filepath.Join(d.home, "the-codex-home")
	t.Setenv("HOME", d.home)
	t.Setenv("IRRLICHT_HOME", "")
	t.Setenv("CODEX_HOME", "")
	resets := newCodexResets(services.NewAccountPoller(), script.program)
	d.repo = filesystem.NewWithDir(filepath.Join(d.home, "instances"))
	push := services.NewPushService()
	d.watcher = &codexWatcher{fsuWatcher{ch: make(chan agent.Event, 1)}}
	d.detector = services.NewSessionDetector([]inbound.Watcher{d.watcher}, services.SessionDetectorDeps{
		PW: fsuProcessWatcher{}, Repo: d.repo, Log: d.log, Git: fsuGit{},
		Metrics: agentwiring.BuildMetricsCollector(agents.All()), Broadcaster: push, Version: "test",
	})
	d.perms = services.NewPermissionService(services.PermissionServiceDeps{
		Agents: []agent.Agent{
			codexresets.PermissionDeclaration(resets.Start, resets.Stop),
			{Identity: agent.Identity{Name: codex.AdapterName}, Permissions: []agent.Permission{{Key: codex.PermissionKeyTranscripts, Kind: permission.KindObserve}}},
		},
		Store: filesystem.NewPermissionStore(filepath.Join(d.home, "permissions")), Push: push, Log: d.log, Mode: mode,
	})
	d.perms.Start(context.Background())
	d.answer(codex.AdapterName, codex.PermissionKeyTranscripts, true)
	d.detector.SetAccountBinder(services.NewAccountBinder(map[string]outbound.SessionAccountReader{
		codex.AdapterName: codex.NewAccountReader(func() bool { return d.perms.ObserveGranted(codex.AdapterName) }),
	}, nil, d.log, nil))
	d.sweeper = resets.sweeper(d.detector, d.repo, d.perms, d.log)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions", handleGetSessions(&costAttachCache{}, d.repo, services.NewOrchestratorMonitor(nil, push, nil), nil, nil, nil, nil))
	d.http = httptest.NewServer(mux)
	t.Cleanup(d.http.Close)
	d.session()
	return d
}

// login signs the home in to account, long before its session began.
func (d *codexDaemon) login(account string) {
	d.t.Helper()
	path := filepath.Join(d.codexHome, "auth.json")
	body := fmt.Sprintf(`{"auth_mode":"chatgpt","tokens":{"access_token":"%s","account_id":"%s"}}`, "a-token", account)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		d.t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		d.t.Fatal(err)
	}
}

func (d *codexDaemon) session() {
	d.t.Helper()
	at := time.Now().Add(-time.Hour)
	meta := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q}}`+"\n", at.UTC().Format(time.RFC3339Nano), codexResetsSID)
	writeCodexSession(d.t, d.codexHome, codexResetsSID, meta+codexLimitLine(at.Add(time.Minute), 31))
	d.login(codexAccount)
	found, err := filepath.Glob(filepath.Join(d.codexHome, "sessions", "*", "*", "*", "*.jsonl"))
	if err != nil || len(found) != 1 {
		d.t.Fatalf("rollouts = %q, %v", found, err)
	}
	d.rollout = found[0]
	if err := d.repo.Save(&session.SessionState{SessionID: codexResetsSID, Adapter: codex.AdapterName, State: session.StateReady,
		TranscriptPath: d.rollout, ProjectName: "p", PID: os.Getpid(), FirstSeen: at.Unix(), UpdatedAt: at.Unix()}); err != nil {
		d.t.Fatal(err)
	}
	d.transcriptPass(32)
}

// codexWatcher reports what happens to Codex's session files.
type codexWatcher struct{ fsuWatcher }

func (*codexWatcher) Identity() agent.Identity { return agent.Identity{Name: codex.AdapterName} }

// transcriptPass has the session use its limit up to used percent, and runs the
// detector until it has read that from the session's file.
func (d *codexDaemon) transcriptPass(used int) {
	d.t.Helper()
	f, err := os.OpenFile(d.rollout, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		d.t.Fatal(err)
	}
	_, err = f.WriteString(codexLimitLine(time.Now(), used))
	if err := errors.Join(err, f.Close()); err != nil {
		d.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.detector.Run(ctx) }()
	d.watcher.ch <- agent.Event{Type: agent.EventActivity, SessionID: codexResetsSID, TranscriptPath: d.rollout}
	read := pollUntil(d.t, 30*time.Second, 20*time.Millisecond, func() bool {
		st, err := d.repo.Load(codexResetsSID)
		return err == nil && st != nil && st.Metrics != nil && st.Metrics.RateLimit != nil && st.Metrics.RateLimit.Windows[0].UsedPercent == float64(used)
	})
	cancel()
	<-done
	if !read {
		d.t.Fatalf("the detector did not read %d%% from the session's file in 30s", used)
	}
}

func (d *codexDaemon) answer(adapter, key string, grant bool) {
	d.t.Helper()
	if err := d.perms.Answer([]services.PermissionAnswer{{Agent: adapter, Permission: key, Grant: grant}}); err != nil {
		d.t.Fatal(err)
	}
}

func (d *codexDaemon) allow(grant bool) {
	d.t.Helper()
	d.answer(codexresets.Name, agent.AccountAPIPermissionKey, grant)
}

// served is the reading the API serves for the session.
func (d *codexDaemon) served() *session.RateLimitSnapshot {
	d.t.Helper()
	resp, err := http.Get(d.http.URL + "/api/v1/sessions")
	if err != nil {
		d.t.Fatal(err)
	}
	defer resp.Body.Close()
	var payload struct {
		Groups []struct {
			Agents []struct {
				Metrics metricsObject `json:"metrics"`
			} `json:"agents"`
		} `json:"groups"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		d.t.Fatal(err)
	}
	if len(payload.Groups) != 1 || len(payload.Groups[0].Agents) != 1 || payload.Groups[0].Agents[0].Metrics.RateLimit == nil {
		d.t.Fatalf("the API serves %+v, want the one session with its limit", payload)
	}
	return payload.Groups[0].Agents[0].Metrics.RateLimit
}

func (d *codexDaemon) tick() *session.RateLimitSnapshot {
	d.t.Helper()
	d.sweeper.RunOnce(context.Background())
	return d.served()
}

// requireNothingElseKept: the consent text says that everything but the count, and the
// status, title and date of each reset, is dropped.
func (d *codexDaemon) requireNothingElseKept() {
	d.t.Helper()
	files := 0
	err := filepath.WalkDir(d.home, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(b), codexSecret) {
			d.t.Errorf("%s holds what codex said beside the resets", path)
		}
		return err
	})
	if err != nil || files == 0 {
		d.t.Fatalf("looked at %d files below the daemon's home: %v", files, err)
	}
	if log := strings.Join(d.log.lines, "\n"); strings.Contains(log, codexSecret) || strings.Contains(log, codexAccount) {
		d.t.Errorf("the log holds what codex said beside the resets, or the account: %s", log)
	}
}

// TestCodexLimitResets_EndToEnd follows a Codex session through a grant, a turn, a
// revoke and a second grant. Its usage limits are the transcript's all the time.
func TestCodexLimitResets_EndToEnd(t *testing.T) {
	expires := time.Now().Add(72 * time.Hour).Unix()
	script := newCodexScript(t, codexSays(codexAccount, expires))
	d := newCodexDaemon(t, config.PermissionModeAsk, script)
	used := 32
	for _, step := range []struct {
		when  string
		do    func()
		runs  int
		shown bool
	}{
		{"before any answer", func() {}, 0, false},
		{"granted", func() { d.allow(true) }, 1, true},
		{"a second tick", func() {}, 1, true},
		{"revoked", func() { d.allow(false) }, 1, false},
		{"granted again", func() { d.allow(true) }, 2, true},
		{"Codex's sessions may not be read any more", func() { d.answer(codex.AdapterName, codex.PermissionKeyTranscripts, false) }, 2, false},
	} {
		step.do()
		got := d.tick()
		want := &session.LimitResets{Available: 2, List: []session.LimitReset{{Title: "Full reset", ExpiresAt: expires}}}
		if !step.shown {
			want = nil
		} else if got.Resets != nil {
			want.SampledAt = got.Resets.SampledAt
		}
		if !reflect.DeepEqual(got.Resets, want) {
			t.Errorf("%s: the resets = %+v, want %+v", step.when, got.Resets, want)
		}
		if got.Provider != session.ProviderOpenAI || got.ConfirmedAccountRef != codexAccount || got.Windows[0].UsedPercent != float64(used) {
			t.Errorf("%s: the limit itself changed: %+v", step.when, got)
		}
		if runs := script.runs(); len(runs) != step.runs || slices.ContainsFunc(runs, func(r string) bool { return r != "app-server in "+d.codexHome }) {
			t.Errorf("%s: codex ran as %q, want `codex app-server` in the session's home %d times", step.when, runs, step.runs)
		}
		if step.when == "a second tick" {
			used = 57
			d.transcriptPass(used)
			if got := d.served(); got.Resets == nil || got.Resets.Available != 2 || got.Windows[0].UsedPercent != float64(used) {
				t.Errorf("after a turn: %+v, want %d%% and the resets", got, used)
			}
		}
	}
	d.requireNothingElseKept()
}

// TestCodexLimitResets_AnotherAccountsAnswerIsRefused: codex was signed in to another
// account between the daemon's look at the login and its own.
func TestCodexLimitResets_AnotherAccountsAnswerIsRefused(t *testing.T) {
	d := newCodexDaemon(t, config.PermissionModeAsk, newCodexScript(t, codexSays("account-two", time.Now().Add(72*time.Hour).Unix())))
	d.allow(true)
	if got := d.tick(); got.Resets != nil {
		t.Errorf("another account's resets are shown: %+v", got.Resets)
	}
	failures := 0
	for _, line := range d.log.lines {
		if strings.Contains(line, "no current limit resets for a Codex account") {
			failures++
		}
	}
	if failures != 1 {
		t.Errorf("%d failures logged, want 1: %q", failures, d.log.lines)
	}
	d.requireNothingElseKept()
}

// TestCodexLimitResets_GrantAllGrantsNothing: a grant-all daemon (the recording rig,
// ir:test-mac) must not run codex with the user's login.
func TestCodexLimitResets_GrantAllGrantsNothing(t *testing.T) {
	script := newCodexScript(t, codexSays(codexAccount, time.Now().Add(72*time.Hour).Unix()))
	d := newCodexDaemon(t, config.PermissionModeGrantAll, script)
	if got := d.tick(); got.Resets != nil || len(script.runs()) != 0 {
		t.Errorf("a grant-all daemon ran codex %d times and shows %+v", len(script.runs()), got.Resets)
	}
}

// TestCodexLimitResets_RevokeEndsARunningCodex: a revoke does not wait for a codex
// that hangs, and ends it.
func TestCodexLimitResets_RevokeEndsARunningCodex(t *testing.T) {
	script := newCodexScript(t, "exec sleep 60")
	d := newCodexDaemon(t, config.PermissionModeAsk, script)
	d.allow(true)
	ended := make(chan struct{})
	go func() { d.sweeper.RunOnce(context.Background()); close(ended) }()
	if !pollUntil(t, 30*time.Second, 10*time.Millisecond, func() bool { _, err := os.Stat(script.path + ".runs"); return err == nil }) {
		t.Fatal("codex was not started within 30s")
	}
	d.allow(false)
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the sweep still waited for codex 30s after the revoke")
	}
	if got := d.served(); got.Resets != nil {
		t.Errorf("resets are shown after the revoke: %+v", got.Resets)
	}
}

// codexSessionOf holds one session of an account, in a home that is signed in to it,
// and takes the sweep's refreshes.
type codexSessionOf struct {
	resets *services.AccountLimitResets
	shown  bool
}

func (*codexSessionOf) state() *session.SessionState {
	return &session.SessionState{SessionID: "c1", Adapter: codex.AdapterName, TranscriptPath: "/home/sessions/c1.jsonl",
		Metrics: &session.SessionMetrics{RateLimit: &session.RateLimitSnapshot{Provider: session.ProviderOpenAI, ConfirmedAccountRef: codexAccount}}}
}

func (r *codexSessionOf) ListAll() ([]*session.SessionState, error) {
	return []*session.SessionState{r.state()}, nil
}

func (r *codexSessionOf) RefreshLimitResets(string) bool {
	r.shown = r.resets.Stamp(r.state())
	return r.shown
}

func (*codexSessionOf) ReadHomeAccount(*session.SessionState) (outbound.HomeAccountObservation, bool) {
	return outbound.HomeAccountObservation{Home: "/home/auth.json", Ref: codexAccount}, true
}
func (*codexSessionOf) TranscriptStart(*session.SessionState) int64 { return 0 }
func (*codexSessionOf) Provider() string                            { return session.ProviderOpenAI }

// TestCodexResetsPermission_GateContract drives the real effects behind the consent
// row through the shared contract. The observed effect is a session that shows the
// resets.
func TestCodexResetsPermission_GateContract(t *testing.T) {
	resets := newCodexResets(services.NewAccountPoller(), func(string, string) outbound.AccountQuotaTransport {
		return &fixedBodyTransport{body: `{"rateLimitResetCredits":{"availableCount":2,"credits":null}}`}
	})
	var granted atomic.Bool
	store := services.NewAccountLimitResets(granted.Load)
	repo := &codexSessionOf{resets: store}
	sweeper := services.NewCodexResetsSweeper(services.CodexResetsSweeperDeps{
		Sessions: repo, Writer: repo, Poller: resets.poller, Logins: repo, Program: resets.program, Resets: store,
		Granted: granted.Load, Grants: resets.grants.Load, Adapter: codex.AdapterName, Log: e2eLog{}, Interval: time.Minute,
	})
	perm := codexresets.PermissionDeclaration(resets.Start, resets.Stop).Permissions[0]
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
		Exercise: func() { repo.shown = false; sweeper.RunOnce(context.Background()) },
		Observe:  func() bool { return repo.shown },
	})
}
