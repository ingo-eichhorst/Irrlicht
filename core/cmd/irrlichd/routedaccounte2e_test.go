package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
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

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// The end-to-end harness the routed providers' effects tests share.

const routedTestSessionID = "routed1"

// zaiAccountAPIEffects and newZaiAccountAPI are Z.ai's parts by name, for the
// tests written before routedAccountProviders.
func zaiAccountAPIEffects(logger outbound.Logger, poller *services.AccountPoller) routedAccountAPI {
	return routedAccountAPIEffects(zaiAccountProvider, logger, poller)
}

func newZaiAccountAPI(poller *services.AccountPoller, transport outbound.AccountQuotaTransport, credentials *routedkey.Reader) routedAccountAPI {
	return newRoutedAccountAPI(zaiAccountProvider, poller, transport, credentials)
}

// routedTestSession writes a settings file that routes to endpoint with key,
// and returns the session it routes. The session starts with a balance from an
// earlier daemon run, so a sweep that may do nothing else still has something
// observable to do: clear it.
func routedTestSession(t *testing.T, provider, endpoint, key string) *session.SessionState {
	t.Helper()
	dir := t.TempDir()
	settings := filepath.Join(dir, ".claude", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"env":{"ANTHROPIC_BASE_URL":"`+endpoint+`",`+
		`"ANTHROPIC_AUTH_TOKEN":"`+key+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	return &session.SessionState{
		SessionID: routedTestSessionID, Adapter: "claude-code", State: session.StateReady, CWD: dir, ProjectName: "p", FirstSeen: now, UpdatedAt: now,
		Route: &session.RouteObservation{Status: session.RouteObserved, Endpoint: endpoint,
			Source: "settings:local", SettingsFile: settings},
		Metrics: &session.SessionMetrics{RateLimit: &session.RateLimitSnapshot{
			Provider: provider, AttributionQuality: session.AttributionQualityConfirmed,
			QuotaScope: session.BalanceScopeAPIKey, QuotaID: "an-earlier-daemons-id",
			Credits: &session.CreditsSnapshot{HasCredits: true, Balance: 3, BalanceObserved: true, Currency: "USD"},
		}},
	}
}

// routedAccountDaemon is the daemon's own wiring of one routed provider end to
// end, over the session of routedTestSession: production transport and
// credential reader, a real ask-mode PermissionService holding the production
// consent row, a real detector over a real repository, and the real
// GET /api/v1/sessions handler.
type routedAccountDaemon struct {
	t     *testing.T
	api   routedAccountAPI
	repo  *filesystem.SessionRepository
	det   *services.SessionDetector
	perms *services.PermissionService
	http  *httptest.Server
}

func newRoutedAccountDaemon(t *testing.T, provider routedAccountProvider, endpoint, key string) *routedAccountDaemon {
	t.Helper()
	d := &routedAccountDaemon{t: t, api: routedAccountAPIEffects(provider, e2eLog{}, services.NewAccountPoller()),
		repo: filesystem.NewWithDir(filepath.Join(t.TempDir(), "instances"))}
	if err := d.repo.Save(routedTestSession(t, provider.key.ID, endpoint, key)); err != nil {
		t.Fatal(err)
	}
	push := services.NewPushService()
	d.det = services.NewSessionDetector(nil, services.SessionDetectorDeps{
		PW: fsuProcessWatcher{}, Repo: d.repo, Log: e2eLog{}, Git: fsuGit{}, Metrics: fsuMetrics{}, Broadcaster: push, Version: "test",
	})
	d.perms = services.NewPermissionService(services.PermissionServiceDeps{
		Agents: []agent.Agent{provider.declaration(d.api.Start, d.api.Stop)},
		Store:  filesystem.NewPermissionStore(t.TempDir()), Push: push, Log: e2eLog{}, Mode: config.PermissionModeAsk,
	})
	d.perms.Start(context.Background())
	d.http = serveSessions(t, d.repo)
	return d
}

// serveSessions serves repo through the real GET /api/v1/sessions handler.
func serveSessions(t *testing.T, repo *filesystem.SessionRepository) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions", handleGetSessions(&costAttachCache{}, repo,
		services.NewOrchestratorMonitor(nil, services.NewPushService(), nil), nil, nil, nil, nil))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func (d *routedAccountDaemon) answer(grant bool) {
	d.t.Helper()
	if err := d.perms.Answer([]services.PermissionAnswer{{Agent: d.api.provider.permission, Permission: agent.AccountAPIPermissionKey, Grant: grant}}); err != nil {
		d.t.Fatal(err)
	}
}

func (d *routedAccountDaemon) rateLimit() map[string]any {
	d.t.Helper()
	return servedRateLimit(d.t, d.http, routedTestSessionID)
}

// servedRateLimit is the session's metrics.rate_limit object as the API at srv
// serves it, nil when absent.
func servedRateLimit(t *testing.T, srv *httptest.Server, sessionID string) map[string]any {
	t.Helper()
	resp, err := http.Get(srv.URL + "/api/v1/sessions")
	if err != nil {
		t.Fatal(err)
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
		t.Fatal(err)
	}
	for _, g := range payload.Groups {
		for _, a := range g.Agents {
			if a.SessionID == sessionID {
				return a.Metrics.RateLimit
			}
		}
	}
	t.Fatalf("the API does not serve the session; payload groups = %+v", payload.Groups)
	return nil
}

// sweepUntil starts the production sweeper, whose first sweep is immediate,
// and waits until the API shows what want accepts. It returns once the sweep
// goroutine has ended.
func (d *routedAccountDaemon) sweepUntil(what string, want func(map[string]any) bool) map[string]any {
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

// hostStandIn is a loopback TLS server that answers in one provider host's
// place, reached because every dial of that host's port 443 is sent to it. A
// path it has no body for is answered 403. Any other non-loopback address is
// refused.
type hostStandIn struct {
	mu       sync.Mutex
	bodies   map[string]string // path -> body
	status   int               // of an answer with a body; 0 is 200
	requests []string          // "METHOD host/path authorization"
	refused  []string
}

func installHostStandIn(t *testing.T, host string, bodies map[string]string) *hostStandIn {
	t.Helper()
	s := &hostStandIn{bodies: bodies}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests = append(s.requests, r.Method+" "+r.Host+r.URL.Path+" "+r.Header.Get("Authorization"))
		body, ok := s.bodies[r.URL.Path]
		switch {
		case !ok:
			w.WriteHeader(http.StatusForbidden)
		case s.status != 0:
			w.WriteHeader(s.status)
		}
		_, _ = w.Write([]byte(body))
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
		if addr == host+":443" {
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

// answerWith sets the status of every further answer that has a body.
func (s *hostStandIn) answerWith(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

func (s *hostStandIn) seen() (requests, refused []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...), append([]string(nil), s.refused...)
}

// planQuotaReading is one answer of a provider whose reading is quota windows, and
// what the API has to show for it.
type planQuotaReading struct {
	provider   routedAccountProvider
	product    string
	host, path string // the reviewed address
	route      string // the session's, naming host
	key, body  string
	windows    string // "300 min 8% until <reset>, …"
}

// reachesTheSessionJSON follows r from the response body to GET /api/v1/sessions
// through the daemon's own wiring, and through the consent row's three states:
// pending sends nothing, granted shows the quota, revoked takes it away. The stand-in
// answers for r.host only, so a request to another one is a refused dial.
func (r planQuotaReading) reachesTheSessionJSON(t *testing.T) {
	standIn := installHostStandIn(t, r.host, map[string]string{r.path: r.body})
	d := newRoutedAccountDaemon(t, r.provider, r.route, r.key)

	d.sweepUntil("no reading while the permission is pending", noReading)
	if requests, refused := standIn.seen(); len(requests)+len(refused) != 0 {
		t.Fatalf("pending: %v sent, %v dialled before anyone granted the permission", requests, refused)
	}

	d.answer(true)
	rl := d.sweepUntil("the quota", func(rl map[string]any) bool { return rl != nil })
	r.assertShown(t, rl)
	requests, refused := standIn.seen()
	if len(requests) != 1 || requests[0] != "GET "+r.host+r.path+" Bearer "+r.key {
		t.Errorf("requests = %q, want one GET of the reviewed address with the settings file's key", requests)
	}
	if len(refused) != 0 {
		t.Errorf("dials to %v; the key belongs to %s", refused, r.host)
	}
	d.requireNoKeyStored(r.key)

	d.answer(false)
	d.sweepUntil("no reading after the revoke", noReading)
	if after, _ := standIn.seen(); len(after) != len(requests) {
		t.Errorf("%d request(s) after the revoke", len(after)-len(requests))
	}
}

// assertShown checks that rl has r's windows and identity, and none of the fields
// that an answer without a tier, an account and an amount cannot fill.
func (r planQuotaReading) assertShown(t *testing.T, rl map[string]any) {
	t.Helper()
	reported, _ := rl["windows"].([]any)
	var got []string
	for _, w := range reported {
		w := w.(map[string]any)
		got = append(got, fmt.Sprintf("%v min %v%% until %.0f", w["window_minutes"], w["used_percent"], w["resets_at"]))
	}
	if s := strings.Join(got, ", "); s != r.windows {
		t.Errorf("windows = %s, want %s", s, r.windows)
	}
	assertReadingFields(t, rl, map[string]any{
		"provider": r.provider.key.ID, "product": r.product, "observation_source": "account_api", "attribution_quality": "confirmed",
	})
	for _, field := range []string{"plan_type", "confirmed_account_ref", "quota_id", "credits", "reached_type"} {
		if v, present := rl[field]; present {
			t.Errorf("%s = %v, but the response does not name one", field, v)
		}
	}
}

var opaqueQuotaID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// requireNoKeyStored: the consent text says the key is never stored, so the
// session as written to disk must not hold any run of it.
func (d *routedAccountDaemon) requireNoKeyStored(key string) {
	d.t.Helper()
	st, err := d.repo.Load(routedTestSessionID)
	if err != nil {
		d.t.Fatal(err)
	}
	stored, err := json.Marshal(st)
	if err != nil {
		d.t.Fatal(err)
	}
	for i := 0; i+8 <= len(key); i++ {
		if strings.Contains(string(stored), key[i:i+8]) {
			d.t.Fatalf("the stored session holds part of the key: %q", key[i:i+8])
		}
	}
}
