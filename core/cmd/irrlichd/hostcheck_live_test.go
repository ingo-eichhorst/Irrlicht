package main

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// TestDaemonServesKnownHostsOnly boots the real daemon and checks the Host
// header rule on the wire, so it covers the wiring in main.go and not only the
// policy. The routes are one from each registration function, plus the static
// files.
func TestDaemonServesKnownHostsOnly(t *testing.T) {
	bin := buildIrrlichd(t)
	d := bootSmokeDaemonIn(t, bin, t.TempDir(), shortTempDir(t),
		"IRRLICHT_ALLOWED_HOSTS=dash.example, my-mac.local:7837")

	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/state"},
		{http.MethodGet, "/api/v1/version"},
		{http.MethodGet, "/api/v1/sessions"},
		{http.MethodGet, "/api/v1/sessions/stream"},
		{http.MethodGet, "/api/v1/permissions"},
		{http.MethodPost, "/api/v1/permissions/answer"},
		{http.MethodPut, "/api/v1/relay/publish"},
		{http.MethodPost, "/api/v1/hooks/claudecode"},
		{http.MethodGet, "/debug/bundle"},
	} {
		code, body := requestWithHost(t, http.DefaultClient, route.method, "http://"+d.addr+route.path, "other.example")
		if code != http.StatusForbidden || !strings.Contains(body, "IRRLICHT_ALLOWED_HOSTS") {
			t.Errorf("%s %s with an unknown Host: status %d body %q, want 403 naming IRRLICHT_ALLOWED_HOSTS",
				route.method, route.path, code, body)
		}
	}

	for _, host := range []string{d.addr, "localhost", "localhost:9999", "[::1]:7837", "dash.example", "my-mac.local:7837"} {
		if code, body := requestWithHost(t, http.DefaultClient, http.MethodGet, "http://"+d.addr+"/api/v1/version", host); code != http.StatusOK {
			t.Errorf("GET /api/v1/version with Host %q: status %d body %q, want 200", host, code, body)
		}
	}

	// The Unix socket has no host name, so callers put anything there.
	unixClient := unixSocketClient(filepath.Join(d.stateDir, "irrlichd.sock"))
	if code, body := requestWithHost(t, unixClient, http.MethodGet, "http://unix/api/v1/version", "other.example"); code != http.StatusOK {
		t.Errorf("GET /api/v1/version over the Unix socket: status %d body %q, want 200", code, body)
	}
	unixClient.CloseIdleConnections()
	d.shutdown(t)
}

// requestWithHost sends an empty request to url with the given Host header.
func requestWithHost(t *testing.T, client *http.Client, method, url, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = host
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s with Host %q: %v", method, url, host, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512))
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(body)
}
