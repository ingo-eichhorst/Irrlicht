package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
)

const (
	codexSessionID     = "01999999-0000-7000-8000-000000002378"
	liveCodexSessionID = "01999999-0000-7000-8000-000000002379"
)

// codexLimitLine is a made-up Codex limit record with one 7-day window.
func codexLimitLine(at time.Time, used int) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"primary":{"used_percent":%d,"window_minutes":10080,"resets_at":%d},"secondary":null,"plan_type":"team"}}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), used, at.Add(3*24*time.Hour).Unix())
}

// writeCodexSession writes lines as the file of session id under codexHome.
func writeCodexSession(t *testing.T, codexHome, id, lines string) {
	t.Helper()
	dir := filepath.Join(codexHome, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-01-02T00-00-00-"+id+".jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
}

// storedQuota is every row of the quota log in stateDir as
// "<provider> <account> <used>% <filled in>", joined by commas.
func storedQuota(t *testing.T, stateDir string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(stateDir, filesystem.QuotaDirName, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var row struct {
				Provider   string                    `json:"provider"`
				AccountRef string                    `json:"account_ref"`
				Windows    []session.RateLimitWindow `json:"windows"`
				FilledIn   bool                      `json:"filled_in"`
			}
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			got = append(got, fmt.Sprintf("%s %q %v%% %v", row.Provider, row.AccountRef, row.Windows[0].UsedPercent, row.FilledIn))
		}
	}
	return strings.Join(got, ", ")
}

// plansOf is the daemon's answer for chart=plans: every subscription as
// "<provider> <account> <used>%", and whether the log has a beginning.
func plansOf(t *testing.T, addr string) string {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/api/v1/history?chart=plans&range=month")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got historyPlansResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("chart=plans answered %d: %v", resp.StatusCode, err)
	}
	var out []string
	for _, s := range got.Subscriptions {
		for _, w := range s.Windows {
			text := fmt.Sprintf("%s %q %v%%", s.Provider, s.AccountRef, w.UsedPercent)
			if s.FilledInUntil > 0 {
				text += " filled in"
			}
			out = append(out, text)
		}
	}
	return strings.Join(append(out, fmt.Sprintf("since=%v", got.RecordingSince > 0)), ", ")
}

// TestDaemonStoresQuotaReadings boots a real irrlichd (#2378). With the Codex
// transcripts granted it stores the limits an older session file holds, once, and
// those of a new session; without the grant it stores nothing of them.
func TestDaemonStoresQuotaReadings(t *testing.T) {
	bin := buildIrrlichd(t)
	homes := func(t *testing.T, granted bool) (homeDir, stateDir string) {
		t.Helper()
		homeDir, stateDir = t.TempDir(), shortTempDir(t)
		at := time.Now().Add(-48 * time.Hour)
		writeCodexSession(t, filepath.Join(homeDir, ".codex"), codexSessionID, codexLimitLine(at, 31)+codexLimitLine(at.Add(time.Minute), 32))
		set := permission.Set{}
		if granted {
			set.Put(codex.AdapterName, codex.PermissionKeyTranscripts, permission.StateGranted)
		} else {
			// Another agent's grant, which also makes the daemon's loops start.
			set.Put(claudecode.AdapterName, claudecode.PermissionKeyTranscripts, permission.StateGranted)
			set.Put(codex.AdapterName, codex.PermissionKeyTranscripts, permission.StateDenied)
		}
		if err := filesystem.NewPermissionStore(stateDir).Save(set); err != nil {
			t.Fatal(err)
		}
		return homeDir, stateDir
	}

	t.Run("granted", func(t *testing.T) {
		t.Parallel()
		homeDir, stateDir := homes(t, true)
		stored := func(when, want string) {
			t.Helper()
			if !pollUntil(t, 15*time.Second, 25*time.Millisecond, func() bool { return storedQuota(t, stateDir) == want }) {
				t.Errorf("%s the log holds [%s], want [%s]", when, storedQuota(t, stateDir), want)
			}
		}
		const past = `openai "" 31% true, openai "" 32% true`
		const all = past + `, openai "" 33% false`

		d := bootSmokeDaemonIn(t, bin, homeDir, stateDir)
		stored("after the first start", past)
		writeCodexSession(t, filepath.Join(homeDir, ".codex"), liveCodexSessionID, codexLimitLine(time.Now(), 33))
		stored("with a new session", all)
		if got, want := plansOf(t, d.addr), `openai "" 32% filled in, openai "" 33% filled in, since=true`; got != want {
			t.Errorf("chart=plans shows [%s], want [%s]", got, want)
		}
		d.shutdown(t)

		d = bootSmokeDaemonIn(t, bin, homeDir, stateDir)
		// Both files are sessions of the daemon too. Once it lists them it has
		// read their limits again, and must not have stored them again.
		for _, id := range []string{codexSessionID, liveCodexSessionID} {
			if !pollUntil(t, 15*time.Second, 25*time.Millisecond, func() bool { return liveSessionRow(t, d.addr, id) != nil }) {
				t.Errorf("after a restart the daemon does not list Codex session %s", id)
			}
		}
		d.shutdown(t)
		if got := storedQuota(t, stateDir); got != all {
			t.Errorf("after a restart the log holds [%s], want [%s]", got, all)
		}
	})

	t.Run("denied", func(t *testing.T) {
		t.Parallel()
		homeDir, stateDir := homes(t, false)
		d := bootSmokeDaemonIn(t, bin, homeDir, stateDir)
		// The state file shows that the log is open. The fill-in asks for its
		// permission right at the start, so a daemon that did not would be done
		// well within the two seconds.
		if _, err := os.Stat(filepath.Join(stateDir, filesystem.QuotaDirName, "state.json")); err != nil {
			t.Fatalf("the quota log is not open: %v", err)
		}
		if pollUntil(t, 2*time.Second, 50*time.Millisecond, func() bool { return storedQuota(t, stateDir) != "" }) {
			t.Errorf("without the permission the log holds [%s], want nothing", storedQuota(t, stateDir))
		}
		d.shutdown(t)
	})
}

func requireOneError(t *testing.T, logger *capturingLogger, prefix string) {
	t.Helper()
	if len(logger.errors) != 1 || !strings.HasPrefix(logger.errors[0], prefix) || len(logger.infos) != 0 {
		t.Errorf("logged the errors %q and %q, want one error that starts with %q", logger.errors, logger.infos, prefix)
	}
}

func openTestQuotaLog(t *testing.T) (log *filesystem.QuotaLog, stateDir string) {
	t.Helper()
	stateDir = t.TempDir()
	log, err := filesystem.OpenQuotaLog(filepath.Join(stateDir, filesystem.QuotaDirName), costRetentionDays, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return log, stateDir
}

// The past is filled in as soon as the permission is given, also hours after
// the start.
func TestFillInCodexPast_WaitsForTheGrant(t *testing.T) {
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	writeCodexSession(t, codexHome, codexSessionID, codexLimitLine(time.Now().Add(-time.Hour), 31))
	log, stateDir := openTestQuotaLog(t)
	var asked atomic.Int64
	logger := &capturingLogger{}
	fillInCodexPast(t.Context(), log, func() bool { return asked.Add(1) > 3 }, logger, time.Millisecond)
	if got, want := storedQuota(t, stateDir), `openai "" 31% true`; got != want {
		t.Errorf("the log holds [%s], want [%s]", got, want)
	}
	if want := []string{"stored 1 quota readings from earlier Codex sessions"}; !slices.Equal(logger.infos, want) || len(logger.errors) != 0 {
		t.Errorf("logged %q and the errors %q, want %q and none", logger.infos, logger.errors, want)
	}
}

// A session file that cannot be read ends the attempt with one error, and the
// next start tries again.
func TestFillInCodexPast_AFailureIsReportedOnce(t *testing.T) {
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	writeCodexSession(t, codexHome, codexSessionID, codexLimitLine(time.Now().Add(-time.Hour), 31))
	blocked := filepath.Join(codexHome, "sessions", "2026", "01", "02", "z.jsonl")
	if err := os.WriteFile(blocked, nil, 0); err != nil {
		t.Fatal(err)
	}
	log, stateDir := openTestQuotaLog(t)
	logger := &capturingLogger{}
	granted := func() bool { return true }
	fillInCodexPast(t.Context(), log, granted, logger, time.Millisecond)
	requireOneError(t, logger, "reading the quota of earlier Codex sessions: ")
	if got := storedQuota(t, stateDir); got != "" || log.CodexPastDone() {
		t.Errorf("after the failure the log holds [%s], done = %v; want nothing and not done", got, log.CodexPastDone())
	}
	if err := os.Chmod(blocked, 0o600); err != nil {
		t.Fatal(err)
	}
	fillInCodexPast(t.Context(), log, granted, logger, time.Millisecond)
	if got, want := storedQuota(t, stateDir), `openai "" 31% true`; got != want {
		t.Errorf("after the next start the log holds [%s], want [%s]", got, want)
	}
}

func TestFillInCodexPast_StopsWithTheDaemon(t *testing.T) {
	log, _ := openTestQuotaLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		fillInCodexPast(ctx, log, func() bool { return false }, e2eLog{}, time.Hour)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for the permission 5s after the stop")
	}
}

// A log without a place must not stop the daemon, or go unnoticed.
func TestInitQuotaLog_ReportsAFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IRRLICHT_HOME", home)
	if err := os.WriteFile(filepath.Join(home, filesystem.QuotaDirName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	logger := &capturingLogger{}
	log := initQuotaLog(logger)
	if log != nil {
		t.Errorf("log = %v, want none", log)
	}
	requireOneError(t, logger, "quota log: ")
	polls, sessions := &fakeQuotaSource{}, &fakeQuotaSource{}
	connectQuotaLog(log, logger, polls, sessions)
	if polls.record != nil || sessions.record != nil {
		t.Error("there is a recorder without a log")
	}
}

type fakeQuotaSource struct{ record services.QuotaRecorder }

func (s *fakeQuotaSource) SetQuotaRecorder(r services.QuotaRecorder) { s.record = r }

// Both sources are needed: a session does not see an unchanged poll, and the
// polls do not see Claude Code and Codex. main.go hands over both, or does not
// compile.
func TestConnectQuotaLog_StoresFromBothSources(t *testing.T) {
	log, stateDir := openTestQuotaLog(t)
	logger := &capturingLogger{}
	polls, sessions := &fakeQuotaSource{}, &fakeQuotaSource{}
	connectQuotaLog(log, logger, polls, sessions)
	for i, s := range []*fakeQuotaSource{polls, sessions} {
		if s.record == nil {
			t.Fatalf("source %d got no recorder", i)
		}
		s.record(&session.RateLimitSnapshot{
			SampledAt: time.Now().Unix() + 1, Provider: "p", AttributionQuality: session.AttributionQualityConfirmed,
			Windows: []session.RateLimitWindow{{UsedPercent: float64(10 + i), WindowMinutes: 300}},
		})
	}
	if got, want := storedQuota(t, stateDir), `p "" 10% false, p "" 11% false`; got != want {
		t.Errorf("the log holds [%s], want [%s]", got, want)
	}

	// A reading that cannot be stored is reported.
	if err := os.RemoveAll(filepath.Join(stateDir, filesystem.QuotaDirName)); err != nil {
		t.Fatal(err)
	}
	polls.record(&session.RateLimitSnapshot{
		SampledAt: time.Now().Unix() + 1, Provider: "p", AttributionQuality: session.AttributionQualityConfirmed,
		Windows: []session.RateLimitWindow{{UsedPercent: 50, WindowMinutes: 300}},
	})
	requireOneError(t, logger, "open quota log: ")
}
