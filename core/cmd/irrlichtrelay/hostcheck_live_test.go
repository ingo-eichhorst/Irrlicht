package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// bootRelay builds the relay, starts `serve` on a free loopback port with the
// extra flags and waits until it answers. The state directory is a temporary
// one. The process is stopped when the test ends.
func bootRelay(t *testing.T, flags ...string) (addr string, logged *logCapture) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "irrlichtrelay")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build irrlichtrelay: %v\n%s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	addr = l.Addr().String()
	l.Close()

	logged = &logCapture{}
	cmd := exec.Command(bin, append([]string{"serve", "--addr", addr, "--data-dir", t.TempDir()}, flags...)...)
	cmd.Stderr = logged
	if err := cmd.Start(); err != nil {
		t.Fatalf("start irrlichtrelay: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
	})

	const limit = 15 * time.Second
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		resp, err := http.Get("http://" + addr + "/api/v1/version")
		if err == nil {
			resp.Body.Close()
			return addr, logged
		}
		if waited := time.Since(start); waited > limit {
			t.Fatalf("relay did not answer on %s after %s: %v\nlog:\n%s", addr, waited, err, logged)
		}
	}
}

// getWithHost sends GET path to addr with the given Host header.
func getWithHost(t *testing.T, addr, path, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s with Host %q: %v", path, host, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512))
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(body)
}

// TestRelayServesKnownHostsOnly boots the real relay with --auth left at its
// default and checks the Host header rule on the wire, so it covers the wiring
// in runServe and not only the policy.
func TestRelayServesKnownHostsOnly(t *testing.T) {
	addr, logged := bootRelay(t,
		"--origin-allowlist", "listed.example, listed-with-port.example:7839, https://not-a-host.example",
		"--public-url", "https://public.example")

	for _, path := range []string{"/", "/api/v1/version", "/api/v1/sessions", "/api/v1/agents", "/api/v1/sessions/stream"} {
		code, body := getWithHost(t, addr, path, "other.example")
		if code != http.StatusForbidden || !strings.Contains(body, "--origin-allowlist") {
			t.Errorf("GET %s with an unknown Host: status %d body %q, want 403 naming --origin-allowlist", path, code, body)
		}
	}
	if out := logged.String(); !strings.Contains(out, `unknown host name "other.example"`) || !strings.Contains(out, "start with --origin-allowlist") {
		t.Errorf("the log does not name the refused host and the flag:\n%s", out)
	}
	if out := logged.String(); !strings.Contains(out, `ignoring "https://not-a-host.example"`) {
		t.Errorf("the log does not report the entry that is not a host name:\n%s", out)
	}

	streamURL := "ws://" + addr + "/api/v1/sessions/stream"
	for _, host := range []string{
		addr, "localhost", "localhost:9999", "[::1]:7839",
		"listed.example", "listed.example:7839", "listed-with-port.example", "public.example",
	} {
		if code, body := getWithHost(t, addr, "/api/v1/sessions", host); code != http.StatusOK {
			t.Errorf("GET /api/v1/sessions with Host %q: status %d body %q, want 200", host, code, body)
		}
		conn, _, err := websocket.DefaultDialer.Dial(streamURL, http.Header{"Host": {host}})
		if err != nil {
			t.Errorf("WebSocket with Host %q and no Origin: %v", host, err)
			continue
		}
		conn.Close()
	}
}

// TestRelayServesItsAddrHost: the name in --addr needs no further flag. The
// live test above cannot show it, because its --addr is a loopback address.
func TestRelayServesItsAddrHost(t *testing.T) {
	cfg := parseServeFlags([]string{"--addr", "relay-box.local:7839"})
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	handler := knownHostsOnly(newHub(cfg.lim), cfg, "", ok)
	for host, want := range map[string]int{
		"relay-box.local:7839": http.StatusNoContent,
		"other.example:7839":   http.StatusForbidden,
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
		r.Host = host
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %q: status %d, want %d", host, w.Code, want)
		}
	}
}

// TestRelayWithTokensServesAnyHost: with --auth on, the token decides, so a
// relay reached under its public name needs no further flag.
func TestRelayWithTokensServesAnyHost(t *testing.T) {
	tokens := filepath.Join(t.TempDir(), tokensFilename)
	_, token := mustIssueToken(t, tokens, "test", "")
	addr, _ := bootRelay(t, "--auth", "tokens-file:"+tokens)

	for path, want := range map[string]int{
		"/api/v1/version":                 http.StatusOK,
		"/api/v1/sessions":                http.StatusUnauthorized,
		"/api/v1/agents":                  http.StatusUnauthorized,
		"/api/v1/sessions?token=" + token: http.StatusOK,
	} {
		if code, body := getWithHost(t, addr, path, "relay.example"); code != want {
			t.Errorf("GET %s with a public Host: status %d body %q, want %d", strings.Split(path, "?")[0], code, body, want)
		}
	}
}
