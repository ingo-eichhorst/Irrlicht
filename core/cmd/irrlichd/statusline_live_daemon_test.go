package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/domain/session"
)

// #2382. Grant only the statusline feed. A session restored from disk must
// accept quota updates even when the daemon has not opened its transcript.
func TestStatuslineUpdatesIdleSession(t *testing.T) {
	bin := buildIrrlichd(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".claude", "projects", "p")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	stateDir := shortTempDir(t)
	seedGrantedConsent(t, stateDir, claudecode.PermissionKeyStatusline)
	const id = "e5f1a2b3-2382-4c5d-8e9f-a0b1c2d3e4f5"
	path := writeTranscript(t, dir, id, "{}\n")
	now := time.Now().Unix()
	seedPersistedSession(t, stateDir, &session.SessionState{
		SessionID: id, Adapter: claudecode.AdapterName, State: session.StateReady, PID: liveProcessPIDForRestart(t),
		TranscriptPath: path, CWD: dir, ProjectName: "p", FirstSeen: now - 120, UpdatedAt: now - 60,
		Metrics: &session.SessionMetrics{RateLimit: &session.RateLimitSnapshot{
			Provider: session.ProviderAnthropic, AttributionQuality: session.AttributionQualityConfirmed,
			ObservationSource: "hook", AttributionEvidence: "claude_code_statusline", SampledAt: now - 60,
			Windows: []session.RateLimitWindow{
				{WindowMinutes: 300, UsedPercent: 15, ResetsAt: now + 3600},
				{WindowMinutes: 10080, UsedPercent: 65, ResetsAt: now + 72000},
			},
		}},
	})
	d := bootSmokeDaemonIn(t, bin, home, stateDir)
	defer d.shutdown(t)
	check := func(five, seven float64, failed bool) {
		t.Helper()
		started := time.Now()
		var got *session.RateLimitSnapshot
		if !pollUntil(t, 5*time.Second, 30*time.Millisecond, func() bool {
			row := liveSessionRow(t, d.addr, id)
			raw, err := json.Marshal(row["metrics"])
			if err != nil {
				t.Fatal(err)
			}
			var metrics session.SessionMetrics
			if err := json.Unmarshal(raw, &metrics); err != nil {
				t.Fatal(err)
			}
			got = metrics.RateLimit
			return row["state"] == session.StateReady && got != nil && len(got.Windows) == 2 &&
				got.Windows[0].UsedPercent == five && got.Windows[1].UsedPercent == seven &&
				(got.RetrievalFailure != "") == failed
		}) {
			t.Fatalf("after %v want ready session with quota %v/%v, failed=%v, got %+v", time.Since(started), five, seven, failed, got)
		}
	}
	post := func(limits string) {
		t.Helper()
		body := fmt.Sprintf(`{"transcript_path":%q,"rate_limits":%s}`, path, limits)
		client := http.Client{Timeout: 3 * time.Second}
		resp, err := client.Post("http://"+d.addr+claudecode.StatuslineEndpointPath, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatal(resp.Status)
		}
	}
	limits := fmt.Sprintf(`{"five_hour":{"used_percentage":100,"resets_at":%d},"seven_day":{"used_percentage":80,"resets_at":%d}}`, now+3600, now+72000)
	check(15, 65, false)
	post(limits)
	check(100, 80, false)
	post("null")
	check(100, 80, true)
	post(limits)
	check(100, 80, false)
}
