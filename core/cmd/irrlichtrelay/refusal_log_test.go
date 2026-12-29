package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/relay"
)

const refusedTestToken = "not-a-real-token-1234567890"

// newRefusalServer serves the relay's real mux with tokens on.
func newRefusalServer(t *testing.T) *httptest.Server {
	t.Helper()
	t.Setenv(envUIDir, t.TempDir())
	store, err := newAuthStore(filepath.Join(t.TempDir(), tokensFilename))
	if err != nil {
		t.Fatal(err)
	}
	h := newHubWithAuth(store, nil, defaultLimits())
	srv := httptest.NewServer(buildMux(h, relayServices{store: store}))
	t.Cleanup(srv.Close)
	return srv
}

// assertRefusalLine checks the one refused-token line in out, or that there is
// none when want is empty, and that the presented token is nowhere in the log.
func assertRefusalLine(t *testing.T, out, want string) {
	t.Helper()
	lines := 1
	if want == "" {
		lines = 0
	}
	if n := strings.Count(out, "auth: refused "); n != lines {
		t.Errorf("%d refused-token lines, want %d:\n%s", n, lines, out)
	}
	if !strings.Contains(out, want) {
		t.Errorf("log does not contain %q:\n%s", want, out)
	}
	if strings.Contains(out, refusedTestToken) {
		t.Errorf("the log carries the presented token:\n%s", out)
	}
}

func TestRefusedTokenIsLoggedWithoutTheToken(t *testing.T) {
	httpCases := []struct {
		name, query string
		header      http.Header
		want        string
	}{
		{"HTTP, no token", "", nil, refusedSessions + "no token"},
		{"HTTP, unknown token in the query", "?token=" + refusedTestToken, nil, refusedSessions + "unknown or revoked token"},
		{"HTTP, unknown token in the header", "", http.Header{"Authorization": {"Bearer " + refusedTestToken}}, refusedSessions + "unknown or revoked token"},
	}
	for _, c := range httpCases {
		t.Run(c.name, func(t *testing.T) {
			srv := newRefusalServer(t)
			out := captureLog(t)
			req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/sessions"+c.query, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header = c.header
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401", resp.StatusCode)
			}
			assertRefusalLine(t, out.String(), c.want)
		})
	}

	wsCases := []struct{ name, token, want string }{
		{"WebSocket, no token", "", "refused WebSocket hello from 127.0.0.1: no token"},
		{"WebSocket, unknown token", refusedTestToken, "refused WebSocket hello from 127.0.0.1: unknown or revoked token"},
	}
	for _, c := range wsCases {
		t.Run(c.name, func(t *testing.T) {
			srv := newRefusalServer(t)
			out := captureLog(t)
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/sessions/stream"
			expectClose(t, connectClient(t, wsURL, c.token), relay.CloseRevoked)
			assertRefusalLine(t, out.String(), c.want)
		})
	}

	// Nothing else the caller chooses reaches the line either: it names the
	// route's pattern and the peer's address, both the server's own
	// (gosecurity:S5145).
	for _, c := range forgedRequests {
		t.Run("HTTP, forged "+c.name, func(t *testing.T) {
			srv := newRefusalServer(t)
			out := captureLog(t)
			answer := sendRaw(t, srv, c.request)
			if want := fmt.Sprintf("HTTP/1.1 %d ", c.status); !strings.HasPrefix(answer, want) {
				t.Fatalf("want an answer that starts with %q, got:\n%s", want, answer)
			}
			if strings.Contains(out.String(), "FORGED") {
				t.Errorf("the log carries the caller's words:\n%s", out)
			}
			assertRefusalLine(t, out.String(), c.want)
		})
	}
}

const forged = "auth: refused FORGED"

// refusedSessions starts the line for a refused request for the session list.
const refusedSessions = "refused GET /api/v1/sessions from 127.0.0.1: "

// forgedRequests each try to write a line of their own into the log, through
// one thing a caller chooses. want is the refused-token line, empty where no
// token was refused.
var forgedRequests = []struct {
	name, request string
	status        int
	want          string
}{
	{"path", "GET /api/v1/sessions%0d%0a" + url.PathEscape(forged) + " HTTP/1.1\r\nHost: relay\r\n", 503, ""}, // the dashboard's route, and there is no dashboard here
	{"dots", "GET /api/v1/x%0a" + url.PathEscape(forged) + "/../sessions HTTP/1.1\r\nHost: relay\r\n", 307, ""},
	{"query", "GET /api/v1/sessions?x=%0d%0a" + url.PathEscape(forged) + " HTTP/1.1\r\nHost: relay\r\n", 401, refusedSessions},
	{"token", "GET /api/v1/sessions?token=%0d%0a" + url.PathEscape(forged) + " HTTP/1.1\r\nHost: relay\r\n", 401, refusedSessions},
	{"bearer", "GET /api/v1/sessions HTTP/1.1\r\nHost: relay\r\nAuthorization: Bearer " + forged + "\r\n", 401, refusedSessions},
	{"proxy", "GET /api/v1/sessions HTTP/1.1\r\nHost: relay\r\nX-Forwarded-For: " + forged + "\r\nForwarded: for=\"" + forged + "\"\r\n", 401, refusedSessions},
	{"host", "GET http://FORGED/api/v1/sessions HTTP/1.1\r\nHost: FORGED\r\n", 401, refusedSessions},
}

// sendRaw sends a request written by hand, so that it goes out exactly as it
// stands there, and returns the whole answer.
func sendRaw(t *testing.T, srv *httptest.Server, request string) string {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, request+"Connection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	answer, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	return string(answer)
}

// TestRefusalLogIsThrottledAndCounts: one line per interval, and the next line
// says how many refusals it stands for.
func TestRefusalLogIsThrottledAndCounts(t *testing.T) {
	out := captureLog(t)
	var l refusalLog
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for range 5 {
		l.refused("192.0.2.10", "GET /x", true, now)
	}
	if n := strings.Count(out.String(), "\n"); n != 1 {
		t.Fatalf("%d lines for 5 refusals at one instant, want 1:\n%s", n, out)
	}
	l.refused("192.0.2.10", "GET /x", true, now.Add(refusalLogInterval))
	l.refused("192.0.2.10", "GET /x", true, now.Add(2*refusalLogInterval))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("%d lines, want 3:\n%s", len(lines), out)
	}
	if !strings.Contains(lines[1], "(4 more refused since the last such line)") {
		t.Errorf("second line does not count the 4 refusals before it: %s", lines[1])
	}
	if strings.Contains(lines[2], "more refused") {
		t.Errorf("third line counts refusals again: %s", lines[2])
	}
}
