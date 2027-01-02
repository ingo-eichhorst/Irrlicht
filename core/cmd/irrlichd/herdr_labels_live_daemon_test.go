package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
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

// TestRefFilterNarrowsTheNumbersOfBothRoutes: an accepted filter that changes
// nothing would answer with everybody's cost as if it were one owner's.
func TestRefFilterNarrowsTheNumbersOfBothRoutes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cost")
	now := time.Now().Unix()
	row := func(ago int64, usd float64, run string) map[string]any {
		r := map[string]any{"ts": now - ago, "project": "demo", "session": "s", "cost": usd, "provider": "anthropic"}
		if run != "" {
			r["refs"] = map[string]string{"owner_run": run}
		}
		return r
	}
	seedCostRows(t, dir, "demo", []map[string]any{row(5000, 1, ""), row(4000, 3, "one"), row(3000, 7, "two")})
	tracker := filesystem.NewCostTrackerWithDir(dir)
	// No account here has a price, so the plan basis says the same.
	tracker.SetPlanPrices(func() outbound.PlanPricer {
		return func(string, int64) (float64, bool) { return 0, false }
	})
	repo := filesystem.NewWithDir(t.TempDir())
	if err := repo.Save(&session.SessionState{SessionID: "s", ProjectName: "demo", State: session.StateReady, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	sessions := handleGetSessions(&costAttachCache{}, repo, services.NewOrchestratorMonitor(nil, services.NewPushService(), nil), tracker, nil, nil, nil)
	for filter, want := range map[string]float64{"": 6, "ref=owner_run:one": 2, "ref=owner_run:two": 4, "ref=owner_run:three": 0} {
		_, history := doHistory(t, tracker, "chart=cost&range=day&"+filter)
		if got := history.Total; got != want {
			t.Errorf("history with %q: %v USD, want %v", filter, got, want)
		}
		rec := httptest.NewRecorder()
		sessions(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions?"+filter, nil))
		var resp sessionsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Groups) != 1 {
			t.Fatalf("sessions with %q: %d groups, want the one project whatever the filter", filter, len(resp.Groups))
		}
		if got := resp.Groups[0].Costs["day"]; got != want {
			t.Errorf("sessions with %q: the project cost %v USD, want %v", filter, got, want)
		}
		if got := resp.Groups[0].PlanCosts["day"]; got != want {
			t.Errorf("sessions with %q: the project cost %v USD on the plan basis, want %v", filter, got, want)
		}
		if got := resp.ProviderCosts["anthropic"]["day"]; got != want {
			t.Errorf("sessions with %q: the provider cost %v USD, want %v", filter, got, want)
		}
	}
}

func TestRefFilterIsRefusedWhereItCannotApply(t *testing.T) {
	// by_machine: the rows a relay has are without labels.
	history := historyByMachine(filesystem.NewCostTrackerWithDir(t.TempDir()), relay.Identity{}, handleGetHistory(nil, nil, nil, nil, nil))
	for target, want := range map[string]int{
		"/api/v1/history?chart=cost&ref=owner_agent:builder":      http.StatusOK,
		"/api/v1/history?chart=providers&ref=owner_agent:builder": http.StatusOK,
		"/api/v1/history?chart=cost&ref=owner_agent":              http.StatusBadRequest,
		"/api/v1/history?chart=agents&ref=owner_agent:builder":    http.StatusBadRequest,
		"/api/v1/history?chart=yield&ref=owner_agent:builder":     http.StatusBadRequest,
		"/api/v1/history?chart=plans&ref=owner_agent:builder":     http.StatusBadRequest,
		"/api/v1/history?by_machine=1":                            http.StatusOK,
		"/api/v1/history?by_machine=1&ref=owner_agent:builder":    http.StatusBadRequest,
	} {
		rec := httptest.NewRecorder()
		history(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", target, rec.Code, want)
		}
	}
}
