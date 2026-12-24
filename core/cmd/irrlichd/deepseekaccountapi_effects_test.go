package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/deepseekaccountapi"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/session"
)

const deepSeekTestKey = "sk-not-a-real-key-0123456789"

func TestDeepSeekAccountAPI_SweeperIsBuiltOnlyWithItsParts(t *testing.T) {
	api := deepSeekAccountAPIEffects(e2eLog{}, services.NewAccountPoller())
	if api.sweeper(nil, nil, nil, e2eLog{}) == nil {
		t.Fatal("sweeper() returned nil with the production parts; the daemon would start no sweep")
	}
	if newRoutedAccountAPI(deepSeekAccountProvider, services.NewAccountPoller(), nil, nil).sweeper(nil, nil, nil, e2eLog{}) != nil {
		t.Fatal("sweeper() built a sweep with nothing to poll through")
	}
	if routedAccountSweepInterval != time.Minute {
		t.Errorf("sweep interval = %s, but the consent text promises once a minute", routedAccountSweepInterval)
	}
}

// deepSeekRoutedSession writes a settings file that routes to DeepSeek and
// returns the session it routes. The session starts with leftover, a balance
// from an earlier daemon run, so a sweep that may do nothing else still has
// something observable to do: clear it.
func deepSeekRoutedSession(t *testing.T, leftover float64) *session.SessionState {
	t.Helper()
	dir := t.TempDir()
	settings := filepath.Join(dir, ".claude", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://api.deepseek.com/anthropic",`+
		`"ANTHROPIC_AUTH_TOKEN":"`+deepSeekTestKey+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	return &session.SessionState{
		SessionID: "ds1", Adapter: "claude-code", State: session.StateReady, CWD: dir, ProjectName: "p", FirstSeen: now, UpdatedAt: now,
		Route: &session.RouteObservation{Status: session.RouteObserved, Endpoint: "https://api.deepseek.com/anthropic",
			Source: "settings:local", SettingsFile: settings},
		Metrics: &session.SessionMetrics{RateLimit: &session.RateLimitSnapshot{
			Provider: session.ProviderDeepSeek, AttributionQuality: session.AttributionQualityConfirmed,
			QuotaScope: session.BalanceScopeAPIKey, QuotaID: "an-earlier-daemons-id",
			Credits: &session.CreditsSnapshot{HasCredits: true, Balance: leftover, BalanceObserved: true, Currency: "USD"},
		}},
	}
}

// deepSeekDaemon is the daemon's own DeepSeek wiring end to end: production
// transport and credential reader, a real ask-mode PermissionService holding
// the production consent row, a real detector over a real repository, and the
// real GET /api/v1/sessions handler.
type deepSeekDaemon struct {
	t     *testing.T
	api   routedAccountAPI
	repo  *filesystem.SessionRepository
	det   *services.SessionDetector
	perms *services.PermissionService
	http  *httptest.Server
}

func newDeepSeekDaemon(t *testing.T, st *session.SessionState) *deepSeekDaemon {
	t.Helper()
	d := &deepSeekDaemon{t: t, api: deepSeekAccountAPIEffects(e2eLog{}, services.NewAccountPoller()),
		repo: filesystem.NewWithDir(filepath.Join(t.TempDir(), "instances"))}
	if err := d.repo.Save(st); err != nil {
		t.Fatal(err)
	}
	push := services.NewPushService()
	d.det = services.NewSessionDetector(nil, services.SessionDetectorDeps{
		PW: fsuProcessWatcher{}, Repo: d.repo, Log: e2eLog{}, Git: fsuGit{}, Metrics: fsuMetrics{}, Broadcaster: push, Version: "test",
	})
	d.perms = services.NewPermissionService(services.PermissionServiceDeps{
		Agents: []agent.Agent{deepseekaccountapi.PermissionDeclaration(d.api.Start, d.api.Stop)},
		Store:  filesystem.NewPermissionStore(t.TempDir()), Push: push, Log: e2eLog{}, Mode: config.PermissionModeAsk,
	})
	d.perms.Start(context.Background())
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions", handleGetSessions(d.repo, services.NewOrchestratorMonitor(nil, push, nil), nil, nil, nil, nil))
	d.http = httptest.NewServer(mux)
	t.Cleanup(d.http.Close)
	return d
}

func (d *deepSeekDaemon) answer(grant bool) {
	d.t.Helper()
	if err := d.perms.Answer([]services.PermissionAnswer{{Agent: deepseekaccountapi.Name, Permission: agent.AccountAPIPermissionKey, Grant: grant}}); err != nil {
		d.t.Fatal(err)
	}
}

// rateLimit is the session's metrics.rate_limit object as the API serves it,
// nil when absent.
func (d *deepSeekDaemon) rateLimit() map[string]any {
	d.t.Helper()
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
					RateLimit map[string]any `json:"rate_limit"`
				} `json:"metrics"`
			} `json:"agents"`
		} `json:"groups"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		d.t.Fatal(err)
	}
	for _, g := range payload.Groups {
		for _, a := range g.Agents {
			if a.SessionID == "ds1" {
				return a.Metrics.RateLimit
			}
		}
	}
	d.t.Fatalf("the API does not serve the session; payload groups = %+v", payload.Groups)
	return nil
}

// sweepUntil starts the production sweeper, whose first sweep is immediate,
// and waits until the API shows what want accepts. It returns once the sweep
// goroutine has ended.
func (d *deepSeekDaemon) sweepUntil(what string, want func(map[string]any) bool) map[string]any {
	d.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	sw := d.api.sweeper(d.det, d.repo, d.perms, e2eLog{})
	go func() { sw.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	var got map[string]any
	if !pollUntil(d.t, 10*time.Second, 10*time.Millisecond, func() bool { got = d.rateLimit(); return want(got) }) {
		d.t.Fatalf("the session never showed %s within 10s; rate_limit = %v", what, got)
	}
	return got
}

func noReading(rl map[string]any) bool { return rl == nil }

// deepSeekStandIn is a loopback TLS server that answers in api.deepseek.com's
// place, reached because every dial of api.deepseek.com:443 is sent to it.
// Any other non-loopback address is refused.
type deepSeekStandIn struct {
	mu       sync.Mutex
	body     string
	requests []string // "METHOD path authorization"
	refused  []string
}

func installDeepSeekStandIn(t *testing.T, body string) *deepSeekStandIn {
	t.Helper()
	s := &deepSeekStandIn{body: body}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests = append(s.requests, r.Method+" "+r.Host+r.URL.Path+" "+r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	rt := http.DefaultTransport.(*http.Transport).Clone()
	rt.Proxy = nil
	// httptest's certificate is issued for example.com.
	rt.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12}
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	rt.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "api.deepseek.com:443" {
			return dialer.DialContext(ctx, network, srv.Listener.Addr().String())
		}
		if host, _, err := net.SplitHostPort(addr); err != nil || !net.ParseIP(host).IsLoopback() {
			s.mu.Lock()
			s.refused = append(s.refused, addr)
			s.mu.Unlock()
			return nil, errDialRefusedForTest
		}
		return dialer.DialContext(ctx, network, addr)
	}
	prev := http.DefaultTransport
	http.DefaultTransport = rt
	t.Cleanup(func() { http.DefaultTransport = prev })
	return s
}

func (s *deepSeekStandIn) seen() (requests, refused []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...), append([]string(nil), s.refused...)
}

var opaqueQuotaID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// TestDeepSeekAccountAPI_BalanceReachesTheSessionJSON follows one balance
// from the response body to GET /api/v1/sessions through the daemon's own
// wiring, and through the consent row's three states: pending sends nothing,
// granted shows the balance, revoked takes it away.
func TestDeepSeekAccountAPI_BalanceReachesTheSessionJSON(t *testing.T) {
	documented, err := os.ReadFile("../../../replaydata/providers/deepseek/fixtures/balance-response.documented.json")
	if err != nil {
		t.Fatal(err)
	}
	standIn := installDeepSeekStandIn(t, string(documented))
	d := newDeepSeekDaemon(t, deepSeekRoutedSession(t, 3))

	d.sweepUntil("no reading while the permission is pending", noReading)
	if requests, _ := standIn.seen(); len(requests) != 0 {
		t.Fatalf("pending: %v sent before anyone granted the permission", requests)
	}

	d.answer(true)
	rl := d.sweepUntil("the balance", func(rl map[string]any) bool { return rl != nil })
	credits, _ := rl["credits"].(map[string]any)
	for field, want := range map[string]any{
		"has_credits": true, "balance": 110.0, "balance_observed": true, "currency": "CNY",
		"total": 110.0, "granted": 10.0, "topped_up": 100.0,
	} {
		if credits[field] != want {
			t.Errorf("credits.%s = %v, want %v", field, credits[field], want)
		}
	}
	if _, unlimited := credits["unlimited"]; unlimited {
		t.Error("a prepaid balance reads as unlimited")
	}
	for field, want := range map[string]any{
		"provider": "deepseek", "observation_source": "account_api", "attribution_quality": "confirmed", "quota_scope": "api_key",
	} {
		if rl[field] != want {
			t.Errorf("%s = %v, want %v", field, rl[field], want)
		}
	}
	if windows, ok := rl["windows"].([]any); !ok || len(windows) != 0 {
		t.Errorf("windows = %v, want an empty list", rl["windows"])
	}
	if _, named := rl["confirmed_account_ref"]; named {
		t.Errorf("confirmed_account_ref = %v, but the response names no account", rl["confirmed_account_ref"])
	}
	if id, _ := rl["quota_id"].(string); !opaqueQuotaID.MatchString(id) {
		t.Errorf("quota_id = %q, want 16 hex digits of the salted fingerprint", id)
	}
	requests, refused := standIn.seen()
	if len(requests) != 1 || requests[0] != "GET api.deepseek.com/user/balance Bearer "+deepSeekTestKey {
		t.Errorf("requests = %q, want one GET of the documented balance endpoint with the settings file's key", requests)
	}
	if len(refused) != 0 {
		t.Errorf("dials to %v; the balance has one destination", refused)
	}
	requireNoKeyStored(t, d)

	d.answer(false)
	d.sweepUntil("no reading after the revoke", noReading)
	if after, _ := standIn.seen(); len(after) != len(requests) {
		t.Errorf("%d request(s) after the revoke", len(after)-len(requests))
	}
}

// requireNoKeyStored: the consent text says the key is never stored, so the
// session as written to disk must not hold any run of it.
func requireNoKeyStored(t *testing.T, d *deepSeekDaemon) {
	t.Helper()
	st, err := d.repo.Load("ds1")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+8 <= len(deepSeekTestKey); i++ {
		if strings.Contains(string(stored), deepSeekTestKey[i:i+8]) {
			t.Fatalf("the stored session holds part of the key: %q", deepSeekTestKey[i:i+8])
		}
	}
}

// An observed zero is a zero on the wire, not an absent balance. "balance"
// itself is omitted at zero (the field's own omitempty), so balance_observed
// is what says it.
func TestDeepSeekAccountAPI_ObservedZeroReachesTheSessionJSON(t *testing.T) {
	installDeepSeekStandIn(t, `{"is_available":false,"balance_infos":[{"currency":"CNY","total_balance":"0.00","granted_balance":"0.00","topped_up_balance":"0.00"}]}`)
	d := newDeepSeekDaemon(t, deepSeekRoutedSession(t, 3))
	d.answer(true)

	rl := d.sweepUntil("the zero balance", func(rl map[string]any) bool {
		credits, _ := rl["credits"].(map[string]any)
		return credits["currency"] == "CNY"
	})
	credits, _ := rl["credits"].(map[string]any)
	if credits["balance_observed"] != true || credits["has_credits"] != false {
		t.Fatalf("credits = %v, want an observed balance and has_credits false", credits)
	}
	for _, component := range []string{"total", "granted", "topped_up"} {
		if credits[component] != 0.0 {
			t.Errorf("credits.%s = %v, want 0", component, credits[component])
		}
	}
	if balance, present := credits["balance"]; present {
		t.Errorf("credits.balance = %v, want it omitted at zero", balance)
	}
}

// TestDeepSeekAccountAPI_ProductionPathNeverLeavesLoopback drives the
// production parts through one granted sweep with a loopback-only dial guard
// under the transport. The request the daemon would send must stop at the
// dialer, aimed at api.deepseek.com:443, and the failed first poll must
// publish nothing. That is the assertion, not an assumption, that this suite
// does not reach DeepSeek even when it runs the code that would.
func TestDeepSeekAccountAPI_ProductionPathNeverLeavesLoopback(t *testing.T) {
	guard := installLoopbackOnlyDials(t)
	d := newDeepSeekDaemon(t, deepSeekRoutedSession(t, 3))
	d.answer(true)

	// The leftover reading is cleared once the poll under the current key has
	// failed, which is what shows the sweep got past the refused dial.
	d.sweepUntil("its leftover balance cleared", noReading)

	refused, _ := guard.snapshot()
	if len(refused) != 1 || refused[0] != "api.deepseek.com:443" {
		t.Fatalf("refused dials = %v, want exactly one to api.deepseek.com:443", refused)
	}
}
