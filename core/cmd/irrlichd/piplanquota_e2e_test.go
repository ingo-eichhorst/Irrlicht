package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/agentwiring"
	"irrlicht/core/adapters/inbound/agents/pi"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/kimiaccountapi"
	"irrlicht/core/adapters/outbound/zaiaccountapi"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
)

// Issue #2396 from end to end: a transcript as Pi writes it, read by the
// daemon's own detector and metrics collector, Pi's stored login beside it, the
// production consent rows, sweeps and transport, and the real
// GET /api/v1/sessions handler. Only the provider is a stand-in.

const (
	piSessionID   = "019e5ce4-a85e-7279-911f-786ada3bc77e"
	piZaiKey      = "not-a-real-zai-key-in-pi-0123456789"
	piKimiKey     = "not-a-real-kimi-key-in-pi-0123456789"
	zaiQuotaPath  = "/api/monitor/usage/quota/limit"
	piZaiModel    = "glm-5.2"
	piKimiModel   = "kimi-for-coding"
	piOpenAIModel = "gpt-5.5"
)

// piLine is one transcript line.
type piLine map[string]any

// piHeader, piModelChange and piAnswer are the lines of Pi that name a session,
// its provider, and the provider of one answer
// (replaydata/agents/pi/regressions/model-switch).
func piHeader(cwd string) piLine {
	return piLine{"type": "session", "version": 3, "id": piSessionID, "timestamp": piNow(), "cwd": cwd}
}

func piModelChange(provider, model string) piLine {
	return piLine{"type": "model_change", "id": "a", "timestamp": piNow(), "provider": provider, "modelId": model}
}

func piAnswer(provider, model string) piLine {
	return piLine{"type": "message", "id": "b", "timestamp": piNow(), "message": map[string]any{
		"role": "assistant", "api": "openai-completions", "provider": provider, "model": model, "stopReason": "stop",
		"content": []any{map[string]any{"type": "text", "text": "Done."}},
		"usage":   map[string]any{"input": 10, "output": 2},
	}}
}

func piNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// piWatcher hands the detector the events the test sends, as Pi's.
type piWatcher struct{ fsuWatcher }

func (w *piWatcher) Identity() agent.Identity { return agent.Identity{Name: pi.AdapterName} }

// recordedLog keeps every line that names a session.
type recordedLog struct {
	e2eLog
	mu    sync.Mutex
	lines []string
}

func (l *recordedLog) LogInfo(component, sessionID, msg string) {
	if sessionID != "" {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, component+": "+msg)
	}
}

func (l *recordedLog) holding(text string) (found []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, text) {
			found = append(found, line)
		}
	}
	return found
}

// piPlanDaemon is the daemon's wiring around one Pi session in a home of its own.
type piPlanDaemon struct {
	t          *testing.T
	agentDir   string // ~/.pi/agent
	transcript string
	watcher    *piWatcher
	repo       *filesystem.SessionRepository
	det        *services.SessionDetector
	perms      *services.PermissionService
	apis       []routedAccountAPI
	log        *recordedLog
	http       *httptest.Server
}

func newPiPlanDaemon(t *testing.T) *piPlanDaemon {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home) // the metrics ledgers go below it
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	d := &piPlanDaemon{t: t, agentDir: filepath.Join(home, ".pi", "agent"), log: &recordedLog{},
		repo: filesystem.NewWithDir(filepath.Join(home, "instances"))}
	d.transcript = filepath.Join(d.agentDir, "sessions", "--work--", "2027-01-02T10-00-00-000Z_"+piSessionID+".jsonl")
	for _, dir := range []string{filepath.Dir(d.transcript), filepath.Join(home, ".local", "share", "irrlicht", "sessions")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	d.start()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		handleGetSessions(&costAttachCache{}, d.repo, services.NewOrchestratorMonitor(nil, services.NewPushService(), nil), nil, nil, nil, nil)(w, r)
	})
	d.http = httptest.NewServer(mux)
	t.Cleanup(d.http.Close)
	return d
}

// start builds the parts that a restart of the daemon builds again: everything
// but the files.
func (d *piPlanDaemon) start() {
	d.t.Helper()
	all := agents.All()
	push := services.NewPushService()
	d.watcher = &piWatcher{fsuWatcher{ch: make(chan agent.Event, 16)}}
	d.det = services.NewSessionDetector([]inbound.Watcher{d.watcher}, services.SessionDetectorDeps{
		PW: fsuProcessWatcher{}, Repo: d.repo, Log: d.log, Git: fsuGit{},
		Metrics: agentwiring.BuildMetricsCollector(all), Broadcaster: push, Version: "test",
	})
	d.apis = routedAccountAPIs(d.log, services.NewAccountPoller())
	d.perms = services.NewPermissionService(services.PermissionServiceDeps{
		Agents: consentCatalog(nil, accountQuotaConsentEffects(museAccountAPI{}, d.apis, mistralVibeAPI{}, copilotAccountAPI{}, antigravityUsage{})),
		Store:  filesystem.NewPermissionStore(filepath.Dir(d.repo.InstancesDir())), Push: push, Log: d.log, Mode: config.PermissionModeAsk,
	})
	d.perms.Start(context.Background())
}

// writes appends lines to the transcript and waits until the detector has read
// the last of them, which model names.
func (d *piPlanDaemon) writes(model string, lines ...piLine) {
	d.t.Helper()
	f, err := os.OpenFile(d.transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		d.t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, line := range lines {
		if err := enc.Encode(line); err != nil {
			d.t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		d.t.Fatal(err)
	}
	d.reads(model)
}

func (d *piPlanDaemon) reads(model string) {
	d.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.det.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for _, kind := range []agent.EventType{agent.EventNewSession, agent.EventActivity} {
		d.watcher.ch <- agent.Event{Type: kind, SessionID: piSessionID, ProjectDir: "--work--", TranscriptPath: d.transcript, Terminal: true}
	}
	var got string
	if !pollUntil(d.t, 10*time.Second, 10*time.Millisecond, func() bool {
		if st, _ := d.repo.Load(piSessionID); st != nil && st.Metrics != nil {
			got = st.Metrics.ModelName
		}
		return got == model
	}) {
		d.t.Fatalf("the detector never read the transcript to its end: the model is %q, want %q", got, model)
	}
}

// stores writes Pi's login file.
func (d *piPlanDaemon) stores(file, body string) {
	d.t.Helper()
	if err := os.WriteFile(filepath.Join(d.agentDir, file), []byte(body), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// grants answers every consent row of the provider whose own row is permission.
func (d *piPlanDaemon) grants(permission string, grant bool) {
	d.t.Helper()
	var answers []services.PermissionAnswer
	for _, row := range consentCatalog(nil, accountQuotaConsentEffects(museAccountAPI{}, d.apis, mistralVibeAPI{}, copilotAccountAPI{}, antigravityUsage{})) {
		if strings.HasPrefix(row.Identity.Name, permission) {
			answers = append(answers, services.PermissionAnswer{Agent: row.Identity.Name, Permission: agent.AccountAPIPermissionKey, Grant: grant})
		}
	}
	if len(answers) == 0 {
		d.t.Fatalf("the consent catalog has no row of %s", permission)
	}
	if err := d.perms.Answer(answers); err != nil {
		d.t.Fatal(err)
	}
}

// sweepsUntil runs every routed provider's production sweep until ok.
func (d *piPlanDaemon) sweepsUntil(what string, ok func() bool) {
	d.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	defer func() { cancel(); running.Wait() }()
	for _, sweeper := range routedAccountSweepers(d.apis, d.det, d.repo, d.perms, d.log) {
		running.Add(1)
		go func() { defer running.Done(); sweeper.Run(ctx) }()
	}
	if !pollUntil(d.t, 5*time.Second, 10*time.Millisecond, ok) {
		d.t.Fatalf("%s: not seen within 5s; rate_limit = %v, log = %q", what, d.rateLimit(), d.log.holding(""))
	}
}

// rateLimit is the session's metrics.rate_limit as the API serves it, nil when
// absent.
func (d *piPlanDaemon) rateLimit() map[string]any {
	return (&routedAccountDaemon{t: d.t, http: d.http}).rateLimitOf(piSessionID)
}

// shown is the provider and the windows of the session's reading, "" without one.
func (d *piPlanDaemon) shown() string {
	rl := d.rateLimit()
	if rl == nil {
		return ""
	}
	windows, _ := rl["windows"].([]any)
	parts := []string{fmt.Sprint(rl["provider"])}
	for _, w := range windows {
		w := w.(map[string]any)
		parts = append(parts, fmt.Sprintf("%v min %v%%", w["window_minutes"], w["used_percent"]))
	}
	return strings.Join(parts, ", ")
}

func (d *piPlanDaemon) shows(want string) {
	d.t.Helper()
	d.sweepsUntil("the reading "+want, func() bool { return d.shown() == want })
}

// piPlan is one of the two plans: what Pi calls its provider and where the
// reading comes from.
type piPlan struct {
	permission, provider, model string
	key, login                  string
	host, path, body            string
	shown                       string
}

func piZaiPlan(t *testing.T) piPlan {
	t.Helper()
	body, err := os.ReadFile("../../../replaydata/providers/zai/fixtures/quota-limit-after-run.redacted.json")
	if err != nil {
		t.Fatal(err)
	}
	return piPlan{
		permission: zaiaccountapi.Name, provider: "zai", model: piZaiModel,
		key: piZaiKey, login: `{"zai":{"type":"api_key","key":"` + piZaiKey + `"}}`,
		host: zaiaccountapi.Host, path: zaiQuotaPath, body: string(body),
		shown: session.ProviderZai + ", 300 min 1%, 10080 min 1%",
	}
}

func piKimiPlan(t *testing.T) piPlan {
	t.Helper()
	now := time.Now().UTC()
	month := now.Add(480 * time.Hour)
	return piPlan{
		permission: kimiaccountapi.Name, provider: "kimi-coding", model: piKimiModel,
		key: piKimiKey, login: `{"kimi-coding":{"type":"api_key","key":"` + piKimiKey + `"}}`,
		host: kimiaccountapi.Host, path: kimiPath,
		body: kimiBodyFrom(t, "usages-ratios.typed.json", map[string]time.Time{
			"2026-09-11T18:00:00Z": now.Add(time.Hour), "2026-09-17T00:00:00Z": now.Add(120 * time.Hour), "2026-10-01T00:00:00Z": month}),
		shown: fmt.Sprintf("%s, 300 min 30%%, 10080 min 20%%, %d min 40%%", session.ProviderKimi, session.MonthMinutes(month)),
	}
}

// TestPiPlanQuota_AGrantedPiSessionShowsItsProvidersWindows is issue #2396's
// red-first test: a Pi session on the provider, its login in Pi's own auth.json,
// and the permission granted. On the commit before the fix (59dfd6c07) the
// session showed no reading, because a reading was bound by the observed route
// only and a Pi session has none.
func TestPiPlanQuota_AGrantedPiSessionShowsItsProvidersWindows(t *testing.T) {
	for name, plan := range map[string]piPlan{"zai": piZaiPlan(t), "kimi-coding": piKimiPlan(t)} {
		t.Run(name, func(t *testing.T) {
			standIn := installHostStandIn(t, plan.host, map[string]string{plan.path: plan.body})
			d := newPiPlanDaemon(t)
			d.stores("auth.json", plan.login)
			d.writes(plan.model, piHeader(filepath.Dir(d.transcript)), piModelChange(plan.provider, plan.model), piAnswer(plan.provider, plan.model))
			d.grants(plan.permission, true)
			d.shows(plan.shown)

			requests, refused := standIn.seen()
			if want := "GET " + plan.host + plan.path + " Bearer " + plan.key; len(requests) != 1 || requests[0] != want {
				t.Errorf("requests = %q, want one %q", requests, want)
			}
			if len(refused) != 0 {
				t.Errorf("dials to %v; the key belongs to %s", refused, plan.host)
			}
		})
	}
}
