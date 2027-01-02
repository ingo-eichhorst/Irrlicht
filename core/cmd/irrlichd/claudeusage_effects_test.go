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
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/outbound/claudeusage"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
	"irrlicht/core/internal/contracttesting"
	"irrlicht/core/ports/outbound"
)

// Issue #2410's daemon wiring, end to end: the production runner, answer, permission
// rows, account reader, sweep and sessions endpoint, over a script in claude's place. No
// test here can run the real claude (a scan in claudeusage's program_test.go). That
// runDaemon builds the parts with the real one and starts their sweep is
// TestDaemonStartupSmoke's.

// claudeSecret stands for everything in claude's output that Irrlicht must not keep.
const claudeSecret = "someone@example.com"

// claudeScript is a script in claude's place that speaks its control protocol and
// keeps a line for every run: the configuration folder it was given.
type claudeScript struct {
	t    *testing.T
	path string
}

func newClaudeScript(t *testing.T, body string) claudeScript {
	t.Helper()
	c := claudeScript{t: t, path: filepath.Join(t.TempDir(), "claude")}
	script := "#!/bin/sh\necho \"folder [$CLAUDE_CONFIG_DIR]\" >> '" + c.path + ".runs'\nIFS= read -r line\n" +
		"id=${line#*'\"request_id\":\"'}\nid=${id%%'\"'*}\n" + body + "\n"
	if err := os.WriteFile(c.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return c
}

// answeringClaude answers the question it was asked, with percent used of Fable.
func answeringClaude(t *testing.T, reset time.Time, percent int) claudeScript {
	t.Helper()
	return newClaudeScript(t, fmt.Sprintf(`echo '{"type":"system","text":"%[1]s"}'
printf '{"type":"control_response","response":{"subtype":"success","request_id":"%%s","response":%%s}}\n' "$id" '`+
		`{"account":"%[1]s","rate_limits_available":true,"rate_limits":{"limits":[`+
		`{"kind":"weekly_all","percent":20,"resets_at":"%[2]s","scope":null},`+
		`{"kind":"weekly_scoped","percent":%[3]d,"resets_at":"%[2]s","scope":{"model":{"display_name":"Fable"}}}]}}'
cat > /dev/null
echo '%[1]s' >&2`, claudeSecret, reset.UTC().Format(time.RFC3339), percent))
}

// program is the production runner over the script, in a folder below the daemon's
// home. Its timeout is a ceiling for a busy host, not a measured time.
func (c claudeScript) program(home string) claudeusage.Program {
	return claudeusage.Program{Find: func() (string, error) { return c.path, nil },
		WorkDir: filepath.Join(home, claudeRunFolder), Timeout: 60 * time.Second}
}

func (c claudeScript) runs() []string {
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

// claudeDaemon is the daemon's own wiring of Claude's weekly limits per model.
type claudeDaemon struct {
	t       *testing.T
	repo    *filesystem.SessionRepository
	perms   *services.PermissionService
	sweeper *services.ClaudeModelLimitsSweeper
	log     *keepingLog
	home    string // everything the daemon writes is below it
	http    *httptest.Server
}

// newClaudeDaemon is a daemon whose user's claude keeps its login in folder below the
// home, "" for the default one, for account.
func newClaudeDaemon(t *testing.T, mode, folder, account string, claude claudeScript) *claudeDaemon {
	t.Helper()
	d := &claudeDaemon{t: t, home: t.TempDir(), log: &keepingLog{}}
	t.Setenv("HOME", d.home)
	t.Setenv("IRRLICHT_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if folder != "" {
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(d.home, folder))
	}
	d.signIn(folder, account)
	usage := newClaudeUsage(services.NewAccountPoller(), claude.program(d.home))
	d.repo = filesystem.NewWithDir(filepath.Join(d.home, "instances"))
	push := services.NewPushService()
	detector := services.NewSessionDetector(nil, services.SessionDetectorDeps{
		PW: fsuProcessWatcher{}, Repo: d.repo, Log: d.log, Git: fsuGit{},
		Metrics: agentwiring.BuildMetricsCollector(agents.All()), Broadcaster: push, Version: "test",
	})
	d.perms = services.NewPermissionService(services.PermissionServiceDeps{
		Agents: []agent.Agent{claudeusage.PermissionDeclaration(usage.Start, usage.Stop), claudecode.AccountPermissionDeclaration(), statusLineFeed()},
		Store:  filesystem.NewPermissionStore(filepath.Join(d.home, "permissions")), Push: push, Log: d.log, Mode: mode,
	})
	d.perms.Start(context.Background())
	d.sweeper = usage.sweeper(detector, d.repo, claudeAccountReader(d.perms), d.perms, d.log)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions", handleGetSessions(&costAttachCache{}, d.repo, services.NewOrchestratorMonitor(nil, push, nil), nil, nil, nil, nil))
	d.http = httptest.NewServer(mux)
	t.Cleanup(d.http.Close)
	return d
}

// statusLineFeed is the Claude Code adapter with its status line permission alone, which
// here changes no settings file.
func statusLineFeed() agent.Agent {
	a := claudecode.Agent()
	a.Permissions = slices.DeleteFunc(slices.Clone(a.Permissions), func(p agent.Permission) bool { return p.Key != claudecode.PermissionKeyStatusline })
	a.Permissions[0].Apply, a.Permissions[0].Remove = nil, nil
	return a
}

// signIn writes what claude notes about its login: for account, in folder.
func (d *claudeDaemon) signIn(folder, account string) {
	d.t.Helper()
	path := filepath.Join(d.home, folder, ".claude.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"oauthAccount":{"accountUuid":"`+account+`","organizationType":"claude_max"}}`), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// session saves a session on model that the status line gave a reading of account's
// plan, with its transcript in folder's projects.
func (d *claudeDaemon) session(id, folder, model, account string) {
	d.t.Helper()
	if folder == "" {
		folder = ".claude"
	}
	now := time.Now().Unix()
	d.save(&session.SessionState{SessionID: id, Adapter: claudecode.AdapterName, State: session.StateReady,
		TranscriptPath: filepath.Join(d.home, folder, "projects", "p", id+".jsonl"), ProjectName: "p", PID: os.Getpid(),
		FirstSeen: now, UpdatedAt: now, Metrics: &session.SessionMetrics{ModelName: model, RateLimit: &session.RateLimitSnapshot{
			Provider: session.ProviderAnthropic, AttributionQuality: session.AttributionQualityConfirmed, ConfirmedAccountRef: account,
			SampledAt: now, Windows: []session.RateLimitWindow{{UsedPercent: 20, WindowMinutes: 10080, ResetsAt: now + 3600}}}}})
}

func (d *claudeDaemon) save(st *session.SessionState) {
	d.t.Helper()
	if err := d.repo.Save(st); err != nil {
		d.t.Fatal(err)
	}
}

// turn is a turn of session id: its transcript grew.
func (d *claudeDaemon) turn(id string) {
	d.t.Helper()
	st, err := d.repo.Load(id)
	if err != nil || st == nil {
		d.t.Fatalf("load %s: %v, %v", id, st, err)
	}
	st.EventCount++
	d.save(st)
}

func (d *claudeDaemon) answer(name, key string, grant bool) {
	d.t.Helper()
	if err := d.perms.Answer([]services.PermissionAnswer{{Agent: name, Permission: key, Grant: grant}}); err != nil {
		d.t.Fatal(err)
	}
}

// grantAll gives the three permissions that a limit needs.
func (d *claudeDaemon) grantAll() {
	d.answer(claudeusage.Name, agent.AccountAPIPermissionKey, true)
	d.answer(claudecode.AccountName, claudecode.PermissionKeyAccount, true)
	d.answer(claudecode.AdapterName, claudecode.PermissionKeyStatusline, true)
}

// tick runs one sweep and returns the limits the API then serves, by session.
func (d *claudeDaemon) tick() map[string][]session.ModelLimit {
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
				SessionID string `json:"session_id"`
				Metrics   struct {
					ModelLimits []session.ModelLimit      `json:"model_limits"`
					RateLimit   session.RateLimitSnapshot `json:"rate_limit"`
				} `json:"metrics"`
			} `json:"agents"`
		} `json:"groups"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		d.t.Fatal(err)
	}
	served := map[string][]session.ModelLimit{}
	for _, g := range payload.Groups {
		for _, a := range g.Agents {
			served[a.SessionID] = a.Metrics.ModelLimits
			if w := a.Metrics.RateLimit.Windows; len(w) != 1 || w[0].UsedPercent != 20 {
				d.t.Errorf("the plan's own windows of %s became %+v", a.SessionID, w)
			}
		}
	}
	return served
}

// TestClaudeModelLimits_EndToEnd follows two sessions of one account, on a model with a
// limit of its own and on one without, through a grant, a revoke and a second grant.
func TestClaudeModelLimits_EndToEnd(t *testing.T) {
	reset := time.Now().Add(5 * 24 * time.Hour).Truncate(time.Second)
	claude := answeringClaude(t, reset, 42)
	d := newClaudeDaemon(t, config.PermissionModeAsk, "", "acct-1", claude)
	d.session("fable", "", "claude-fable-5-2", "acct-1")
	d.session("opus", "", "claude-opus-5-6", "acct-1")
	d.tick()
	for _, step := range []struct {
		when  string
		do    func()
		runs  int
		shown bool
	}{
		{"before any answer", func() {}, 0, false},
		{"granted without the account", func() { d.answer(claudeusage.Name, agent.AccountAPIPermissionKey, true) }, 0, false},
		{"the account granted too", func() { d.answer(claudecode.AccountName, claudecode.PermissionKeyAccount, true) }, 0, false},
		{"and the status line", func() { d.answer(claudecode.AdapterName, claudecode.PermissionKeyStatusline, true) }, 1, true},
		{"another turn", func() {}, 1, true},
		{"revoked", func() { d.answer(claudeusage.Name, agent.AccountAPIPermissionKey, false) }, 1, false},
		{"granted again within 5 minutes", func() { d.answer(claudeusage.Name, agent.AccountAPIPermissionKey, true) }, 1, false},
	} {
		step.do()
		d.turn("opus")
		served := d.tick()
		got, listed := served["fable"]
		if !listed || len(served) != 2 {
			t.Fatalf("%s: the API serves %d sessions, want both", step.when, len(served))
		}
		if step.shown && (len(got) != 1 || got[0].Name != "Fable" || got[0].UsedPercent != 42 || got[0].ResetsAt != reset.Unix() || got[0].WindowMinutes != 10080) {
			t.Errorf("%s: the limits are %+v, want Fable's", step.when, got)
		}
		if !step.shown && got != nil {
			t.Errorf("%s: a limit is shown: %+v", step.when, got)
		}
		if served["opus"] != nil {
			t.Errorf("%s: a session on another model shows %+v", step.when, served["opus"])
		}
		if runs := claude.runs(); len(runs) != step.runs || slices.ContainsFunc(runs, func(r string) bool { return r != "folder []" }) {
			t.Errorf("%s: claude ran as %q, want %d runs with the default folder", step.when, runs, step.runs)
		}
	}
	d.requireNothingElseKept()
}

// requireNothingElseKept: the consent text says that everything but the names, shares
// and resets is dropped. The folder claude ran in is still empty.
func (d *claudeDaemon) requireNothingElseKept() {
	d.t.Helper()
	files := 0
	err := filepath.WalkDir(d.home, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(b), claudeSecret) {
			d.t.Errorf("%s holds what claude printed beside the limits", path)
		}
		return err
	})
	if err != nil || files == 0 {
		d.t.Fatalf("looked at %d files below the daemon's home: %v", files, err)
	}
	if strings.Contains(strings.Join(d.log.lines, "\n"), claudeSecret) {
		d.t.Error("the log holds what claude printed beside the limits")
	}
	if left, err := os.ReadDir(filepath.Join(d.home, claudeRunFolder)); err != nil || len(left) != 0 {
		d.t.Errorf("the folder claude ran in holds %v, %v", left, err)
	}
}

// TestClaudeModelLimits_AFolderOfItsOwn: claude gets the login of the folder the daemon
// watches, named as CLAUDE_CONFIG_DIR, and the figure is that account's.
func TestClaudeModelLimits_AFolderOfItsOwn(t *testing.T) {
	for folder, percent := range map[string]int{"work-claude": 11, "private-claude": 77} {
		claude := answeringClaude(t, time.Now().Add(24*time.Hour), percent)
		d := newClaudeDaemon(t, config.PermissionModeAsk, folder, "acct-"+folder, claude)
		d.session("s", folder, "claude-fable-5-2", "acct-"+folder)
		d.grantAll()
		d.tick()
		d.turn("s")
		if got := d.tick()["s"]; len(got) != 1 || got[0].UsedPercent != float64(percent) {
			t.Errorf("%s: limits = %+v, want its own %d%%", folder, got, percent)
		}
		if runs := claude.runs(); !slices.Equal(runs, []string{"folder [" + filepath.Join(d.home, folder) + "]"}) {
			t.Errorf("%s: claude ran as %q", folder, runs)
		}
	}
}

// TestClaudeModelLimits_GrantAllGrantsNothing: a grant-all daemon (the recording rig,
// ir:test-mac) must not run claude with the user's login.
func TestClaudeModelLimits_GrantAllGrantsNothing(t *testing.T) {
	claude := answeringClaude(t, time.Now().Add(time.Hour), 42)
	d := newClaudeDaemon(t, config.PermissionModeGrantAll, "", "acct-1", claude)
	d.session("s", "", "claude-fable-5-2", "acct-1")
	d.tick()
	d.turn("s")
	if got, listed := d.tick()["s"]; !listed || got != nil || len(claude.runs()) != 0 {
		t.Errorf("a grant-all daemon ran claude %d times and shows %+v (listed: %v)", len(claude.runs()), got, listed)
	}
}

// TestClaudeModelLimits_RevokeEndsARunningClaude: a revoke does not wait for a claude
// that hangs, and ends it.
func TestClaudeModelLimits_RevokeEndsARunningClaude(t *testing.T) {
	claude := newClaudeScript(t, "exec sleep 60")
	d := newClaudeDaemon(t, config.PermissionModeAsk, "", "acct-1", claude)
	d.session("s", "", "claude-fable-5-2", "acct-1")
	d.grantAll()
	d.tick()
	d.turn("s")
	ended := make(chan struct{})
	go func() { d.sweeper.RunOnce(context.Background()); close(ended) }()
	if !pollUntil(t, 30*time.Second, 10*time.Millisecond, func() bool { _, err := os.Stat(claude.path + ".runs"); return err == nil }) {
		t.Fatal("claude was not started within 30s")
	}
	d.answer(claudeusage.Name, agent.AccountAPIPermissionKey, false)
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the sweep still waited for claude 30s after the revoke")
	}
}

// TestClaudeModelLimits_AFailureIsOneLine, whatever the reason, and shows nothing.
func TestClaudeModelLimits_AFailureIsOneLine(t *testing.T) {
	for want, body := range map[string]string{
		"not signed in with a subscription": `printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"rate_limits_available":false,"rate_limits":null}}}\n' "$id"`,
		"this version does not know it":     `printf '{"type":"control_response","response":{"subtype":"error","request_id":"%s","error":"` + claudeSecret + `"}}\n' "$id"`,
		"without an answer":                 "exit 1",
	} {
		d := newClaudeDaemon(t, config.PermissionModeAsk, "", "acct-1", newClaudeScript(t, body))
		d.session("s", "", "claude-fable-5-2", "acct-1")
		d.grantAll()
		d.tick()
		d.log.lines = nil
		for range 3 {
			d.turn("s")
			if got := d.tick()["s"]; got != nil {
				t.Errorf("%s: limits = %+v", want, got)
			}
		}
		if len(d.log.lines) != 1 || !strings.Contains(d.log.lines[0], want) || strings.Contains(d.log.lines[0], claudeSecret) {
			t.Errorf("log = %q, want one line that says %q", d.log.lines, want)
		}
	}
}

// usedSession holds one session that has a turn before every listing, and takes the
// sweep's writes.
type usedSession struct {
	events int
	limits []session.ModelLimit
}

func (r *usedSession) ListAll() ([]*session.SessionState, error) {
	r.events++
	return []*session.SessionState{{SessionID: "s", Adapter: claudecode.AdapterName, EventCount: r.events, Metrics: &session.SessionMetrics{
		ModelName: "claude-fable-5-2", ModelLimits: r.limits, RateLimit: &session.RateLimitSnapshot{Provider: session.ProviderAnthropic,
			AttributionQuality: session.AttributionQualityConfirmed, ConfirmedAccountRef: "acct-1"}}}}, nil
}

func (r *usedSession) SetModelLimits(_ string, limits []session.ModelLimit) bool {
	r.limits = limits
	return true
}

// oneLogin says that every folder is signed in to acct-1.
type oneLogin struct{}

func (oneLogin) ReadHomeAccount(*session.SessionState) (outbound.HomeAccountObservation, bool) {
	return outbound.HomeAccountObservation{Home: "/h/.claude.json", Ref: "acct-1"}, true
}
func (oneLogin) TranscriptStart(*session.SessionState) int64 { return 0 }
func (oneLogin) Provider() string                            { return session.ProviderAnthropic }

// TestClaudeUsagePermission_GateContract drives the real effects behind the consent row
// through the shared contract. The observed effect is a session that shows a limit.
func TestClaudeUsagePermission_GateContract(t *testing.T) {
	usage := newClaudeUsage(services.NewAccountPoller(), claudeusage.Program{})
	claude := &fixedBodyTransport{body: `{"limits":[{"name":"Fable","percent":1,"resets_at":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}]}`}
	repo := &usedSession{}
	var granted atomic.Bool
	sweeper := services.NewClaudeModelLimitsSweeper(services.ClaudeModelLimitsSweeperDeps{
		Sessions: repo, Writer: repo, Poller: usage.poller, Logins: oneLogin{},
		Program: func(string) outbound.AccountQuotaTransport { return claude },
		Granted: granted.Load, Grants: usage.grants.Load, Adapter: claudecode.AdapterName, Log: e2eLog{}, Interval: time.Minute,
	})
	sweeper.RunOnce(context.Background()) // the first tick finds nothing in use
	perm := claudeusage.PermissionDeclaration(usage.Start, usage.Stop).Permissions[0]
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
		Observe:  func() bool { return repo.limits != nil },
	})
}
