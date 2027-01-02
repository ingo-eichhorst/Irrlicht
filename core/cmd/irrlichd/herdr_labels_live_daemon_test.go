package main

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/filesystem"
)

// TestDaemonTakesLabelsFromTheHerdrPane is #2373's first part on a built
// irrlichd: a label on the pane is on the session, in the sessions route, the
// WebSocket and irrlicht-ls, follows every change, and goes with the permission.
func TestDaemonTakesLabelsFromTheHerdrPane(t *testing.T) {
	t.Parallel()
	r := newHerdrRig(t, processlifecycle.PermissionKeyPaneLabels)
	r.server.SetTokens(herdrRigPane, map[string]string{"owner_agent": "builder", "owner_run": "one", "irr_state": "working", "other": "x"})
	r.server.SetTokens("w1:p2", map[string]string{"owner_agent": "someone-else"})
	r.boot()

	first := map[string]string{"owner_agent": "builder", "owner_run": "one"}
	r.waitForRefs("after the start", first)
	if got := r.refsInList(); !maps.Equal(got, first) {
		t.Errorf("irrlicht-ls lists the labels %v, want %v", got, first)
	}
	second := map[string]string{"owner_agent": "builder", "owner_run": "two"}
	r.refsOnStream(func() { r.server.SetTokens(herdrRigPane, map[string]string{"owner_run": "two"}) }, second)
	r.server.SetTokens(herdrRigPane, map[string]string{"owner_run": ""})
	r.waitForRefs("after one label was taken off the pane", map[string]string{"owner_agent": "builder"})

	r.server.Refuse("internal_error")
	before := r.server.Calls("pane.list")
	if !pollUntil(t, 15*time.Second, 50*time.Millisecond, func() bool { return r.server.Calls("pane.list") >= before+2 }) {
		t.Fatal("the daemon stopped asking for the panes")
	}
	r.waitForRefs("while herdr refuses", map[string]string{"owner_agent": "builder"})
	r.server.Refuse("")

	r.answer(processlifecycle.PermissionKeyPaneLabels, false)
	r.waitForRefs("after the permission was withdrawn", map[string]string{})
	r.daemon.shutdown(t)
}

// TestDaemonReadsNoLabelsUnlessGranted boots the same daemon without an answer
// to the permission, and with a list of prefixes it cannot use. The sweep asks
// herdr at its first tick, so two seconds are enough to see it.
func TestDaemonReadsNoLabelsUnlessGranted(t *testing.T) {
	for _, tc := range []struct {
		name     string
		granted  []string
		settings string
	}{
		{"unanswered", nil, ""},
		{"only the other permission", []string{processlifecycle.PermissionKeyPaneState}, ""},
		{"empty list", []string{processlifecycle.PermissionKeyPaneLabels}, `{"prefixes":[]}`},
		{"unusable list", []string{processlifecycle.PermissionKeyPaneLabels}, `{"prefixes":["irr_"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHerdrRig(t, tc.granted...)
			if tc.settings != "" {
				if err := os.WriteFile(filepath.Join(r.stateDir, filesystem.RefSettingsFile), []byte(tc.settings), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r.server.SetTokens(herdrRigPane, map[string]string{"owner_agent": "builder", "irr_state": "x"})
			r.boot()
			if pollUntil(t, 2*time.Second, 50*time.Millisecond, func() bool { return r.server.Calls("pane.list") > 0 }) {
				t.Error("the daemon asked herdr for the panes")
			}
			if got := r.refs(); len(got) != 0 {
				t.Errorf("the session has the labels %v, want none", got)
			}
			r.daemon.shutdown(t)
		})
	}
}

func TestRefFilterIsRefusedWhereItCannotApply(t *testing.T) {
	history := handleGetHistory(nil, nil, nil, nil, nil)
	for target, want := range map[string]int{
		"/api/v1/history?chart=cost&ref=owner_agent:builder":      http.StatusOK,
		"/api/v1/history?chart=providers&ref=owner_agent:builder": http.StatusOK,
		"/api/v1/history?chart=cost&ref=owner_agent":              http.StatusBadRequest,
		"/api/v1/history?chart=agents&ref=owner_agent:builder":    http.StatusBadRequest,
		"/api/v1/history?chart=yield&ref=owner_agent:builder":     http.StatusBadRequest,
	} {
		rec := httptest.NewRecorder()
		history(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", target, rec.Code, want)
		}
	}
}
