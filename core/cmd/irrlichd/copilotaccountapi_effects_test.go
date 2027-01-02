package main

import (
	"context"
	"encoding/json"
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
	"irrlicht/core/adapters/inbound/agents/copilot"
	"irrlicht/core/adapters/outbound/copilotaccountapi"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
	"irrlicht/core/internal/contracttesting"
	"irrlicht/core/ports/outbound"
)

// Issue #2011's daemon wiring, end to end: the production transport,
// destination, parser, permission row, sweep and sessions endpoint, over a
// stand-in for api.github.com and a script in gh's place. No test here can run
// the real gh (a scan in copilotaccountapi's ghlogin_test.go) or reach GitHub
// (installHostStandIn, installLoopbackOnlyDials). That runDaemon builds the
// parts with the real gh and starts their sweep is TestDaemonStartupSmoke's.

const copilotTestToken = "gho_stand-in-login-0123456789"

// ghStandIn is a script in gh's place that prints copilotTestToken and keeps a
// line for every run.
type ghStandIn struct {
	t    *testing.T
	path string
}

func newGHStandIn(t *testing.T) ghStandIn {
	t.Helper()
	g := ghStandIn{t: t, path: filepath.Join(t.TempDir(), "gh")}
	script := "#!/bin/sh\necho \"$@\" >> '" + g.path + ".runs'\necho '" + copilotTestToken + "'\n"
	if err := os.WriteFile(g.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return g
}

// login is the production login reader over the script. Its timeout is a
// ceiling for a busy host, not a measured time.
func (g ghStandIn) login() copilotaccountapi.GHLogin {
	return copilotaccountapi.GHLogin{Find: func() (string, error) { return g.path, nil }, Timeout: 60 * time.Second}
}

func (g ghStandIn) runs() []string {
	g.t.Helper()
	b, err := os.ReadFile(g.path + ".runs")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		g.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// copilotFreeAnswer is the recorded Copilot Free answer with 50 of its 200
// credits used and a reset that is still to come, because the daemon's parts
// run on the real clock.
func copilotFreeAnswer(t *testing.T) (body string, reset time.Time) {
	t.Helper()
	b, err := os.ReadFile("../../../replaydata/providers/github-copilot/fixtures/user-copilot-free.redacted.json")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	reset = time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	body = strings.ReplaceAll(string(b), "2027-01-01", reset.Format(time.DateOnly))
	body = strings.Replace(body, `"quota_remaining": 200`, `"quota_remaining": 150`, 1)
	if body == string(b) || !strings.Contains(body, `"quota_remaining": 150`) {
		t.Fatal("the fixture changed: its reset or its remaining figure was not found")
	}
	return body, reset
}

// copilotDaemon is the daemon's own wiring of the Copilot plan, over Copilot
// sessions whose metrics come from real transcripts through the daemon's own
// metrics collector.
type copilotDaemon struct {
	t       *testing.T
	api     copilotAccountAPI
	repo    *filesystem.SessionRepository
	perms   *services.PermissionService
	sweeper *services.CopilotAccountSweeper
	metrics outbound.MetricsCollector
	log     *keepingLog
	state   string // everything the daemon writes is below it
	http    *httptest.Server
}

// keepingLog keeps every line, so a test can look for the login in them.
type keepingLog struct {
	e2eLog
	lines []string
}

func (l *keepingLog) LogInfo(_, _, msg string)  { l.lines = append(l.lines, msg) }
func (l *keepingLog) LogError(_, _, msg string) { l.lines = append(l.lines, msg) }

func newCopilotDaemon(t *testing.T, mode string, login outbound.CredentialResolver) *copilotDaemon {
	t.Helper()
	d := &copilotDaemon{t: t, state: t.TempDir(), log: &keepingLog{}}
	t.Setenv("HOME", d.state)
	t.Setenv("IRRLICHT_HOME", "")
	d.api = newCopilotAccountAPI(d.log, services.NewAccountPoller(), login)
	d.repo = filesystem.NewWithDir(filepath.Join(d.state, "instances"))
	d.metrics = agentwiring.BuildMetricsCollector(agents.All())
	push := services.NewPushService()
	detector := services.NewSessionDetector(nil, services.SessionDetectorDeps{
		PW: fsuProcessWatcher{}, Repo: d.repo, Log: d.log, Git: fsuGit{}, Metrics: d.metrics, Broadcaster: push, Version: "test",
	})
	d.perms = services.NewPermissionService(services.PermissionServiceDeps{
		Agents: []agent.Agent{copilotaccountapi.PermissionDeclaration(d.api.Start, d.api.Stop)},
		Store:  filesystem.NewPermissionStore(filepath.Join(d.state, "permissions")), Push: push, Log: d.log, Mode: mode,
	})
	d.perms.Start(context.Background())
	d.sweeper = d.api.sweeper(detector, d.repo, d.perms, d.log)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions", handleGetSessions(&costAttachCache{}, d.repo, services.NewOrchestratorMonitor(nil, push, nil), nil, nil, nil, nil))
	d.http = httptest.NewServer(mux)
	t.Cleanup(d.http.Close)
	return d
}

// transcript copies a committed recording of the Copilot CLI to where a
// session's transcript is, and saves the session it gives.
func (d *copilotDaemon) transcript(id, scenario string) string {
	d.t.Helper()
	recordings, err := filepath.Glob("../../../replaydata/agents/copilot/scenarios/" + scenario + "/recordings/*/transcript.jsonl")
	if err != nil || len(recordings) == 0 {
		d.t.Fatalf("no recording of %s: %v", scenario, err)
	}
	src, err := os.ReadFile(recordings[0])
	if err != nil {
		d.t.Fatal(err)
	}
	path := filepath.Join(d.t.TempDir(), id, "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(path, src, 0o600); err != nil {
		d.t.Fatal(err)
	}
	d.transcriptPass(id, path)
	return path
}

// transcriptPass brings the session's metrics up to date with its transcript.
func (d *copilotDaemon) transcriptPass(id, path string) {
	d.t.Helper()
	m, err := d.metrics.ComputeMetrics(path, copilot.AdapterName)
	if err != nil || m == nil {
		d.t.Fatalf("ComputeMetrics = %v, %v", m, err)
	}
	now := time.Now().Unix()
	st := &session.SessionState{SessionID: id, Adapter: copilot.AdapterName, State: session.StateReady,
		TranscriptPath: path, ProjectName: "p", FirstSeen: now, UpdatedAt: now}
	if old, err := d.repo.Load(id); err == nil && old != nil {
		st = old
	}
	st.Metrics = session.MergeMetrics(m, st.Metrics)
	if err := d.repo.Save(st); err != nil {
		d.t.Fatal(err)
	}
}

func (d *copilotDaemon) answer(grant bool) {
	d.t.Helper()
	if err := d.perms.Answer([]services.PermissionAnswer{{Agent: copilotaccountapi.Name, Permission: agent.AccountAPIPermissionKey, Grant: grant}}); err != nil {
		d.t.Fatal(err)
	}
}

// metricsObject is a session's metrics as the API serves them.
type metricsObject struct {
	BillingArrangement string                     `json:"billing_arrangement"`
	RateLimit          *session.RateLimitSnapshot `json:"rate_limit"`
}

// tick runs one sweep and returns what the API then serves, by session.
func (d *copilotDaemon) tick() map[string]metricsObject {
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
	served := map[string]metricsObject{}
	for _, g := range payload.Groups {
		for _, a := range g.Agents {
			served[a.SessionID] = a.Metrics
		}
	}
	return served
}

// requireNoLoginKept: the consent text says the login is never stored, logged
// or shown.
func (d *copilotDaemon) requireNoLoginKept() {
	d.t.Helper()
	files := 0
	err := filepath.WalkDir(d.state, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(b), "stand-in-login") {
			d.t.Errorf("%s holds the login", path)
		}
		return err
	})
	if err != nil || files == 0 {
		d.t.Fatalf("looked at %d files below the daemon's state directory: %v", files, err)
	}
	if strings.Contains(strings.Join(d.log.lines, "\n"), "stand-in-login") {
		d.t.Error("the log holds the login")
	}
}

// The two sessions of TestCopilotPlan_EndToEnd: one that Copilot charged, and one
// on a model of the user's own.
const (
	copilotChargedSession = "charged-session"
	copilotOwnKeySession  = "own-key-session"
)

// copilotPlanWatch is a daemon with both sessions, and what it sends to and
// starts.
type copilotPlanWatch struct {
	d      *copilotDaemon
	github *hostStandIn
	gh     ghStandIn
}

// expect runs one sweep and returns what the API then serves. By then gh must
// have run, and api.github.com been asked, runs times in all; shown is whether
// the charged session shows the plan. The other session never does.
func (w copilotPlanWatch) expect(when string, runs int, shown bool) map[string]metricsObject {
	t := w.d.t
	t.Helper()
	served := w.d.tick()
	if _, ok := served[copilotOwnKeySession]; !ok || len(served) != 2 {
		t.Fatalf("%s: the API serves %d sessions, want both", when, len(served))
	}
	if (served[copilotChargedSession].RateLimit != nil) != shown {
		t.Errorf("%s: the charged session's reading = %+v, want one: %v", when, served[copilotChargedSession].RateLimit, shown)
	}
	if rl := served[copilotOwnKeySession].RateLimit; rl != nil {
		t.Errorf("%s: a session on the user's own model shows the Copilot plan: %+v", when, rl)
	}
	if got := w.gh.runs(); len(got) != runs || slices.ContainsFunc(got, func(r string) bool { return r != "auth token --hostname github.com" }) {
		t.Errorf("%s: gh ran as %q, want `auth token --hostname github.com` %d times", when, got, runs)
	}
	requests, refused := w.github.seen()
	want := "GET api.github.com/copilot_internal/user Bearer " + copilotTestToken
	if len(requests) != runs || slices.ContainsFunc(requests, func(r string) bool { return r != want }) || len(refused) != 0 {
		t.Errorf("%s: requests %q and refused dials %q, want %q %d times and nothing else", when, requests, refused, want, runs)
	}
	return served
}

// TestCopilotPlan_EndToEnd follows two real Copilot CLI sessions, one that
// Copilot charged and one on a model of the user's own, through a grant, a
// switch to the user's own model, a revoke and a second grant.
func TestCopilotPlan_EndToEnd(t *testing.T) {
	answer, reset := copilotFreeAnswer(t)
	github := installHostStandIn(t, "api.github.com", map[string]string{"/copilot_internal/user": answer})
	gh := newGHStandIn(t)
	d := newCopilotDaemon(t, config.PermissionModeAsk, gh.login())
	const charged, ownKey = copilotChargedSession, copilotOwnKeySession
	chargedTranscript := d.transcript(charged, "1-1_session-start")
	d.transcript(ownKey, "2-9_token-quota-exhausted")
	expect := copilotPlanWatch{d: d, github: github, gh: gh}.expect

	expect("before any answer", 0, false)
	d.answer(true)
	served := expect("granted", 1, true)
	if served[charged].BillingArrangement != session.BillingArrangementPlanAllowance || served[ownKey].BillingArrangement != "" {
		t.Errorf("billing_arrangement = %q and %q, want plan-allowance and none", served[charged].BillingArrangement, served[ownKey].BillingArrangement)
	}
	if rl := served[charged].RateLimit; rl != nil {
		want := session.RateLimitWindow{UsedPercent: 25, WindowMinutes: int(reset.Sub(reset.AddDate(0, -1, 0)).Minutes()),
			ResetsAt: reset.Unix(), Measure: "ai_credits", LimitKind: "allowance"}
		if rl.Product != "Copilot Free" || rl.Provider != "github-copilot" || rl.AttributionEvidence != "user-asserted" ||
			len(rl.Windows) != 1 || rl.Windows[0] != want {
			t.Errorf("the reading = %+v, want Copilot Free with %+v", rl, want)
		}
	}
	expect("a second tick", 1, true)
	d.requireNoLoginKept()

	f, err := os.OpenFile(chargedTranscript, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	const switched = `{"type":"session.model_change","timestamp":"2026-08-03T10:20:00Z","data":{"newModel":"a-model-of-my-own"}}` + "\n"
	if _, err := f.WriteString(switched); err != nil || f.Close() != nil {
		t.Fatalf("appending to the transcript: %v", err)
	}
	unchanged, err := d.repo.Load(charged)
	if err != nil {
		t.Fatal(err)
	}
	d.transcriptPass(charged, chargedTranscript)
	if st, err := d.repo.Load(charged); err != nil || st.Metrics.RateLimit != nil {
		t.Errorf("the pass that read the switch left the Copilot plan on the session: %+v, %v", st.Metrics.RateLimit, err)
	}
	expect("after a switch to another model", 1, false)

	if err := d.repo.Save(unchanged); err != nil { // the state before the switch
		t.Fatal(err)
	}
	expect("back on the charged model", 1, true)
	d.answer(false)
	expect("revoked", 1, false)
	d.answer(true)
	expect("granted again", 2, true)
}

// TestCopilotPlan_GrantAllGrantsNothing: a grant-all daemon (the recording rig,
// ir:test-mac) must neither run gh for the user's login nor assert their
// account link. The dial guard would name any request.
func TestCopilotPlan_GrantAllGrantsNothing(t *testing.T) {
	guard := installLoopbackOnlyDials(t)
	gh := newGHStandIn(t)
	d := newCopilotDaemon(t, config.PermissionModeGrantAll, gh.login())
	d.transcript("charged-session", "1-1_session-start")
	served := d.tick()
	if got := served["charged-session"]; got.BillingArrangement == "" || got.RateLimit != nil {
		t.Errorf("metrics = %+v, want the billing evidence and no reading", got)
	}
	if refused, _ := guard.snapshot(); len(gh.runs()) != 0 || len(refused) != 0 {
		t.Errorf("a grant-all daemon ran gh %d times and dialled %q", len(gh.runs()), refused)
	}
}

// TestCopilotPlan_ProductionPartsNeverLeaveLoopback: with the dial guard and no
// stand-in, the one request the production transport makes is refused at the
// dialer, aimed at api.github.com. It is what shows that these tests would
// notice a request to GitHub.
func TestCopilotPlan_ProductionPartsNeverLeaveLoopback(t *testing.T) {
	guard := installLoopbackOnlyDials(t)
	d := newCopilotDaemon(t, config.PermissionModeAsk, newGHStandIn(t).login())
	d.transcript("charged-session", "1-1_session-start")
	d.answer(true)
	if got := d.tick()["charged-session"].RateLimit; got != nil {
		t.Errorf("a failed request gave a reading: %+v", got)
	}
	if refused, _ := guard.snapshot(); len(refused) != 1 || refused[0] != "api.github.com:443" {
		t.Errorf("refused dials = %q, want one to api.github.com:443", refused)
	}
	d.requireNoLoginKept()
}

// TestCopilotPlan_RevokeEndsARunningGH: a revoke does not wait for a gh that
// asks the Keychain, and ends it.
func TestCopilotPlan_RevokeEndsARunningGH(t *testing.T) {
	guard := installLoopbackOnlyDials(t)
	path := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho started > '"+path+".started'\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := newCopilotDaemon(t, config.PermissionModeAsk, copilotaccountapi.GHLogin{
		Find: func() (string, error) { return path, nil }, Timeout: 50 * time.Second})
	d.transcript("charged-session", "1-1_session-start")
	d.answer(true)
	ended := make(chan struct{})
	go func() { d.sweeper.RunOnce(context.Background()); close(ended) }()
	if !pollUntil(t, 30*time.Second, 10*time.Millisecond, func() bool { _, err := os.Stat(path + ".started"); return err == nil }) {
		t.Fatal("gh was not started within 30s")
	}
	d.answer(false)
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the sweep still waited for gh 30s after the revoke")
	}
	if refused, _ := guard.snapshot(); len(refused) != 0 {
		t.Errorf("a request followed the revoke: %q", refused)
	}
}

// TestCopilotPlan_EveryGrantLogsItsOwnFailure: the logged line asks the user to
// grant again, so a grant that then fails the same way must say so again.
func TestCopilotPlan_EveryGrantLogsItsOwnFailure(t *testing.T) {
	guard := installLoopbackOnlyDials(t)
	gh := newGHStandIn(t)
	if err := os.WriteFile(gh.path, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := newCopilotDaemon(t, config.PermissionModeAsk, gh.login())
	d.transcript("charged-session", "1-1_session-start")
	failures := func() (n int) {
		for _, line := range d.log.lines {
			if strings.Contains(line, "no current Copilot plan reading") {
				n++
			}
		}
		return n
	}
	for grant := 1; grant <= 3; grant++ {
		d.answer(false)
		d.answer(true)
		d.tick()
		d.tick()
		if got := failures(); got != grant {
			t.Errorf("after grant %d and two ticks: %d failures logged, want %d: %q", grant, got, grant, d.log.lines)
		}
	}
	if refused, _ := guard.snapshot(); len(refused) != 0 {
		t.Errorf("a request without a login: %q", refused)
	}
}

func TestCopilotAccountAPI_NoSweepWithoutATransport(t *testing.T) {
	if (copilotAccountAPI{}).sweeper(nil, nil, nil, e2eLog{}) != nil {
		t.Error("a sweeper without a transport")
	}
}

// chargedRepo holds one session that Copilot charged, and takes the sweep's
// writes.
type chargedRepo struct{ snap *session.RateLimitSnapshot }

func (r *chargedRepo) ListAll() ([]*session.SessionState, error) {
	return []*session.SessionState{{SessionID: "c1", Adapter: copilot.AdapterName, Metrics: &session.SessionMetrics{
		BillingArrangement: session.BillingArrangementPlanAllowance, RateLimit: r.snap}}}, nil
}

func (r *chargedRepo) SetProviderRateLimit(_, _ string, snap *session.RateLimitSnapshot) bool {
	r.snap = snap
	return true
}

// TestCopilotAccountPermission_GateContract drives the real effects behind the
// consent row through the shared contract. The observed effect is a charged
// session that shows the plan.
func TestCopilotAccountPermission_GateContract(t *testing.T) {
	body, _ := copilotFreeAnswer(t)
	api := newCopilotAccountAPI(e2eLog{}, services.NewAccountPoller(), newGHStandIn(t).login())
	repo := &chargedRepo{}
	var granted atomic.Bool
	sweeper := services.NewCopilotAccountSweeper(services.CopilotAccountSweeperDeps{
		Sessions: repo, Writer: repo, Poller: api.poller, Resolver: api.login, Transport: &fixedBodyTransport{body: body},
		Granted: granted.Load, Grants: api.grants.Load, Adapter: copilot.AdapterName, Log: e2eLog{}, Interval: time.Minute,
	})
	perm := copilotaccountapi.PermissionDeclaration(api.Start, api.Stop).Permissions[0]
	contracttesting.AssertPermissionGated(t, contracttesting.PermissionGate{
		Key: perm.Key,
		// The declaration has one permission, so the key held open is a
		// foreign one (contracttesting.OnlyKey's doc).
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
