package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// endedSessionHandler serves /api/v1/sessions with one session that ended in
// w1:p1. It returns the repository of the running ones and a func that counts
// the ended sessions in one answer.
func endedSessionHandler(t *testing.T) (outbound.SessionRepository, func(query string) int) {
	t.Helper()
	store := filesystem.NewFinishedSessionStoreWithPath(filepath.Join(t.TempDir(), "f.json"))
	if err := store.Retain(session.FinishedSession{SessionID: "gone", HerdrPaneID: "w1:p1", FinishedAt: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	repo := filesystem.NewWithDir(t.TempDir())
	h := handleGetSessions(&costAttachCache{}, repo, services.NewOrchestratorMonitor(nil, services.NewPushService(), nil), nil, nil, nil, &finishedUsage{sessions: store})
	return repo, func(query string) int {
		t.Helper()
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions"+query, nil))
		var body struct {
			FinishedSessions []session.FinishedSession `json:"finished_sessions"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return len(body.FinishedSessions)
	}
}

// The ended sessions are served on request and nowhere else, so the payload
// every dashboard reads is unchanged.
func TestHandleGetSessions_FinishedSessionsOnlyOnRequest(t *testing.T) {
	_, served := endedSessionHandler(t)
	for query, want := range map[string]int{
		"": 0, "?include=finished_subagents": 0, "?include=finished_sessions": 1,
		"?include=finished_subagents&include=finished_sessions": 1,
	} {
		if got := served(query); got != want {
			t.Errorf("%q served %d finished sessions, want %d", query, got, want)
		}
	}
}

// Once an answer has shown another session in the pane, no later one shows the
// ended session.
func TestHandleGetSessions_AnEndedSessionBehindARunningOneStaysGone(t *testing.T) {
	repo, served := endedSessionHandler(t)
	const query = "?include=finished_sessions"
	if err := repo.Save(&session.SessionState{SessionID: "next", State: session.StateWorking, Adapter: "pi",
		UpdatedAt: time.Now().Unix(), Launcher: &session.Launcher{HerdrPaneID: "w1:p1"}}); err != nil {
		t.Fatal(err)
	}
	if got := served(query); got != 0 {
		t.Errorf("beside the running session %d ended ones were served, want 0", got)
	}
	if err := repo.Delete("next"); err != nil {
		t.Fatal(err)
	}
	if got := served(query); got != 0 {
		t.Errorf("once the running session was gone %d ended ones were served, want 0", got)
	}
}
