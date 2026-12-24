package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents/antigravity"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/inbound/agents/copilot"
	"irrlicht/core/adapters/inbound/agents/geminicli"
	"irrlicht/core/adapters/inbound/agents/hermes"
	"irrlicht/core/adapters/inbound/agents/kirocli"
	"irrlicht/core/adapters/inbound/agents/opencode"
	"irrlicht/core/adapters/inbound/agents/pi"
	"irrlicht/core/adapters/inbound/agents/vibe"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
)

// TestConsentAndHookRoutesAnswerLoopbackOnly pins which routes sit behind
// localhostOnly: the routes that change consent, and every hook receiver. It
// drives the real registration functions with a forged RemoteAddr, because a
// connection made by a test on 127.0.0.1 always has a loopback peer.
//
// The loopback half is what keeps the refusal meaningful: the same request
// from a loopback peer reaches the handler, so a 403 is the guard's and not
// the handler's own.
func TestConsentAndHookRoutesAnswerLoopbackOnly(t *testing.T) {
	permService := services.NewPermissionService(services.PermissionServiceDeps{
		Store: filesystem.NewPermissionStore(t.TempDir()),
		Log:   e2eLog{},
	})
	mux := http.NewServeMux()
	registerPermissionRoutes(mux, permService, e2eLog{})
	registerHookRoutes(mux, nil, nil, permService, e2eLog{})

	for _, path := range []string{
		"/api/v1/permissions/answer",
		"/api/v1/permissions/reload",
		claudecode.HookEndpointPath,
		claudecode.StatuslineEndpointPath,
		codex.HookEndpointPath,
		copilot.HookEndpointPath,
		geminicli.HookEndpointPath,
		vibe.HookEndpointPath,
		kirocli.HookEndpointPath,
		pi.HookEndpointPath,
		opencode.HookEndpointPath,
		hermes.HookEndpointPath,
		antigravity.HookEndpointPath,
	} {
		t.Run(strings.TrimPrefix(path, "/api/v1/"), func(t *testing.T) {
			if code := postFrom(mux, path, "192.0.2.10:54321"); code != http.StatusForbidden {
				t.Errorf("POST %s from another machine: status %d, want %d", path, code, http.StatusForbidden)
			}
			if code := postFrom(mux, path, "127.0.0.1:54321"); code >= 400 {
				t.Errorf("POST %s from loopback: status %d, want the handler to accept it", path, code)
			}
		})
	}

	// The snapshot stays readable from the network: a LAN dashboard shows it.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/permissions", nil)
	req.RemoteAddr = "192.0.2.10:54321"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("GET /api/v1/permissions from another machine: status %d, want 200", rec.Code)
	}
}

// TestFocusRouteAnswersLoopbackOnly pins the same guard on the focus route. A
// loopback peer reaches the handler, which answers 404 for an unknown session.
func TestFocusRouteAnswersLoopbackOnly(t *testing.T) {
	mux := http.NewServeMux()
	registerSessionRoutes(mux, registerSessionRoutesDeps{
		CachedRepo: filesystem.NewWithDir(t.TempDir()),
		SockPath:   filepath.Join(t.TempDir(), "irrlichd.sock"),
		Logger:     e2eLog{},
	})
	const path = "/api/v1/sessions/unknown/focus"
	if code := postFrom(mux, path, "192.0.2.10:54321"); code != http.StatusForbidden {
		t.Errorf("POST %s from another machine: status %d, want %d", path, code, http.StatusForbidden)
	}
	if code := postFrom(mux, path, "127.0.0.1:54321"); code != http.StatusNotFound {
		t.Errorf("POST %s from loopback: status %d, want %d from the handler", path, code, http.StatusNotFound)
	}
}

// postFrom sends an empty JSON object to path as the given peer and returns
// the status.
func postFrom(h http.Handler, path, remoteAddr string) int {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}
