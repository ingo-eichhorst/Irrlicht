package main

import (
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRelayRefusesNetworkBindWithoutTokens starts the real relay on every
// interface with --auth left at its default. It has to stop by itself and say
// why, instead of serving every session to whoever can reach the address.
func TestRelayRefusesNetworkBindWithoutTokens(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "irrlichtrelay")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build irrlichtrelay: %v\n%s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	_, port, err := net.SplitHostPort(l.Addr().String())
	l.Close()
	if err != nil {
		t.Fatalf("split %s: %v", l.Addr(), err)
	}

	logged := &logCapture{}
	cmd := exec.Command(bin, "serve", "--addr", "0.0.0.0:"+port, "--data-dir", t.TempDir())
	cmd.Stderr = logged
	if err := cmd.Start(); err != nil {
		t.Fatalf("start irrlichtrelay: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	const limit = 15 * time.Second
	select {
	case err := <-done:
		if err == nil {
			t.Errorf("the relay exited with status 0, want a failure\nlog:\n%s", logged)
		}
	case <-time.After(limit):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("the relay was still running %s after it was told to listen on every interface without tokens\nlog:\n%s", limit, logged)
	}
	for _, want := range []string{"0.0.0.0:" + port, "--auth tokens-file", "--allow-unauthenticated"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the refusal does not name %q:\n%s", want, logged)
		}
	}
	if strings.Contains(logged.String(), "listening on") {
		t.Errorf("the relay opened its port before it refused:\n%s", logged)
	}
}

// TestRefuseExposureWithoutAuth covers the cases the live test does not start:
// opening an unauthenticated port on every interface to prove that it is
// possible is what this check exists to avoid.
func TestRefuseExposureWithoutAuth(t *testing.T) {
	tokens := &authStore{}
	for _, tc := range []struct {
		name    string
		addr    string
		store   *authStore
		allowed bool
		refused bool
	}{
		{"every interface", "0.0.0.0:7839", nil, false, true},
		{"every interface, IPv6", "[::]:7839", nil, false, true},
		{"no host means every interface", ":7839", nil, false, true},
		{"a LAN address", "192.168.1.20:7839", nil, false, true},
		{"a host name", "relay-box.local:7839", nil, false, true},
		{"loopback", "127.0.0.1:7839", nil, false, false},
		{"loopback, IPv6", "[::1]:7839", nil, false, false},
		{"loopback by name", "localhost:7839", nil, false, false},
		{"tokens", "0.0.0.0:7839", tokens, false, false},
		{"asked for", "0.0.0.0:7839", nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := refuseExposureWithoutAuth(tc.addr, tc.store, tc.allowed)
			if (err != nil) != tc.refused {
				t.Errorf("refuseExposureWithoutAuth(%q, tokens=%v, allowed=%v) = %v, want refused=%v",
					tc.addr, tc.store != nil, tc.allowed, err, tc.refused)
			}
		})
	}
}
