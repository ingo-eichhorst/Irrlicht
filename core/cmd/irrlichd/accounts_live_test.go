package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/accounts"
	"irrlicht/core/adapters/inbound/agents/codex"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
)

// accountsAnswer is GET /api/v1/accounts of a running daemon.
func accountsAnswer(t *testing.T, addr string) (status int, body string) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get("http://" + addr + "/api/v1/accounts")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

// TestDaemonAnswersAccounts boots a real irrlichd (#2374). It tells no one
// anything about the accounts until the user allows it, and then answers, also
// after a restart and with no agent running.
func TestDaemonAnswersAccounts(t *testing.T) {
	bin := buildIrrlichd(t)
	homeDir, stateDir := t.TempDir(), shortTempDir(t)
	store := filesystem.NewPermissionStore(stateDir)
	grants := permission.Set{}
	grants.Put(codex.AdapterName, codex.PermissionKeyTranscripts, permission.StateGranted)
	if err := store.Save(grants); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	writeCodexSession(t, filepath.Join(homeDir, ".codex"), codexSessionID, codexLimitLine(at, 31))

	d := bootSmokeDaemonIn(t, bin, homeDir, stateDir)
	usageFile := filepath.Join(stateDir, "account-usage.json")
	if !pollUntil(t, 15*time.Second, 25*time.Millisecond, func() bool { _, err := os.Stat(usageFile); return err == nil }) {
		t.Fatal("the daemon stored no account window")
	}
	if code, body := accountsAnswer(t, d.addr); code != http.StatusForbidden || strings.TrimSpace(body) != accounts.NotGranted {
		t.Errorf("without the permission: %d %q, want 403 and %q", code, body, accounts.NotGranted)
	}
	d.shutdown(t)

	grants.Put(accounts.Name, accounts.PermissionKey, permission.StateGranted)
	// The stored windows are all it has: no agent's files and no session.
	grants.Put(codex.AdapterName, codex.PermissionKeyTranscripts, permission.StateDenied)
	if err := store.Save(grants); err != nil {
		t.Fatal(err)
	}
	d = bootSmokeDaemonIn(t, bin, homeDir, stateDir)
	ls := buildIrrlichtLS(t)
	// macOS checks a new program when it first starts, which took 5 s on a busy
	// machine. That is not the time it takes to answer.
	if out, err := exec.Command(ls, "-h").CombinedOutput(); err != nil {
		t.Fatalf("irrlicht-ls -h: %v: %s", err, out)
	}
	cmd := exec.Command(ls, "--herdr-accounts")
	cmd.Env = append(sanitizedChildEnv(homeDir, stateDir), "IRRLICHT_BIND_ADDR="+d.addr)
	began := time.Now()
	out, err := cmd.Output()
	if took := time.Since(began); err != nil || took > 5*time.Second {
		t.Fatalf("irrlicht-ls --herdr-accounts: %v after %v: %s", err, took, out)
	}
	var doc session.AccountsDocument
	if err := json.Unmarshal(out, &doc); err != nil || len(doc.Accounts) != 1 || len(doc.Accounts[0].Windows) != 1 {
		t.Fatalf("%v: document = %s, want one account with one window", err, out)
	}
	a, w := doc.Accounts[0], doc.Accounts[0].Windows[0]
	if a.Provider != session.ProviderOpenAI || a.AccountRef != nil || a.Unavailable["account_ref"] == "" || a.PlanType == nil || *a.PlanType != "team" {
		t.Errorf("account = %+v, want an openai team plan without a confirmed account, and the reason", a)
	}
	if w.WindowMinutes != 10080 || w.UsedPercent == nil || *w.UsedPercent != 31 || w.SampledAt != at.UTC().Format(time.RFC3339) || w.Sessions != nil {
		t.Errorf("window = %+v, want 31%% of 7 days, read at %s, without sessions", w, at.UTC().Format(time.RFC3339))
	}
	d.shutdown(t)
}

// Only this machine may ask, whatever the permission says.
func TestAccountsRouteAnswersLoopbackOnly(t *testing.T) {
	store := filesystem.NewPermissionStore(t.TempDir())
	grants := permission.Set{}
	grants.Put(accounts.Name, accounts.PermissionKey, permission.StateGranted)
	if err := store.Save(grants); err != nil {
		t.Fatal(err)
	}
	perms := services.NewPermissionService(services.PermissionServiceDeps{Agents: declaredConsentCatalog(), Store: store, Push: services.NewPushService(), Log: e2eLog{}})
	mux := http.NewServeMux()
	registerAccountsRoute(mux, perms, services.NewAccountUsageTracker(filesystem.NewAccountUsageStore(t.TempDir()), e2eLog{}, nil))
	for from, want := range map[string]int{"192.0.2.10:54321": http.StatusForbidden, "127.0.0.1:54321": http.StatusOK} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
		r.RemoteAddr = from
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Errorf("from %s: %d, want %d: %s", from, rec.Code, want, rec.Body)
		}
	}
}

// codexTurnLine is a made-up Codex usage record: in input tokens so far, with the
// limit at used percent.
func codexTurnLine(at, resets time.Time, in int, used float64) string {
	info := "null"
	if in > 0 {
		info = fmt.Sprintf(`{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":0,"total_tokens":%d},"last_token_usage":{"input_tokens":1,"total_tokens":1}}`, in, in)
	}
	return fmt.Sprintf(`{"timestamp":%q,"type":"turn_context","payload":{"model":"gpt-test"}}`+"\n"+
		`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":%s,"rate_limits":{"primary":{"used_percent":%v,"window_minutes":10080,"resets_at":%d},"secondary":null,"plan_type":"team"}}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), at.UTC().Format(time.RFC3339Nano), info, used, resets.Unix())
}

// TestDaemonSharesAWindowAmongItsSessions drives the whole path in a real
// irrlichd (#2374): two Codex sessions of one login each add cost, the limit
// rises by 4 points, and the accounts document gives them 3 and 1.
func TestDaemonSharesAWindowAmongItsSessions(t *testing.T) {
	bin := buildIrrlichd(t)
	homeDir, stateDir := t.TempDir(), shortTempDir(t)
	codexHome := filepath.Join(homeDir, ".codex")
	grants := permission.Set{}
	grants.Put(codex.AdapterName, codex.PermissionKeyTranscripts, permission.StateGranted)
	grants.Put(accounts.Name, accounts.PermissionKey, permission.StateGranted)
	if err := filesystem.NewPermissionStore(stateDir).Save(grants); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}
	prices := filepath.Join(stateDir, "prices.json")
	for path, text := range map[string]string{
		filepath.Join(codexHome, "auth.json"): `{"auth_mode":"chatgpt","tokens":{"account_id":"acct-live"}}`,
		// Dated now, so that the daemon does not fetch another one over it.
		prices: fmt.Sprintf(`{"fetched_at":%q,"config":{"version":"remote-v3","last_updated":"2026-11-20",
			"models":{"gpt-test":{"context_window":200000,"pricing":{"input_per_mtok":1,"output_per_mtok":1}}}}}`, time.Now().UTC().Format(time.RFC3339)),
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := bootSmokeDaemonIn(t, bin, homeDir, stateDir, "IRRLICHT_MODEL_CAPACITY_CACHE="+prices)
	resets := time.Now().Add(3 * 24 * time.Hour)
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		if !pollUntil(t, 15*time.Second, 50*time.Millisecond, ok) {
			_, body := accountsAnswer(t, d.addr)
			t.Fatalf("waited 15s for %s; accounts = %s", what, body)
		}
	}
	cost := func(id string) float64 {
		row := liveSessionRow(t, d.addr, id)
		metrics, _ := row["metrics"].(map[string]any)
		usd, _ := metrics["estimated_cost_usd"].(float64)
		return usd
	}

	// The login counts for sessions that began after the daemon first saw it.
	writeCodexSession(t, codexHome, codexSessionID, codexTurnLine(time.Now(), resets, 0, 10))
	waitFor("the first session", func() bool { return liveSessionRow(t, d.addr, codexSessionID) != nil })
	time.Sleep(1100 * time.Millisecond) // the login's time is kept in whole seconds
	const first, second = liveCodexSessionID, "01999999-0000-7000-8000-000000002380"
	began := time.Now()
	writeCodexSession(t, codexHome, first, codexTurnLine(began, resets, 0, 10))
	writeCodexSession(t, codexHome, second, codexTurnLine(began, resets, 0, 10))
	ref := session.PlanAccount{Provider: session.ProviderOpenAI, Ref: "acct-live"}.PublicRef()
	waitFor("both sessions on the confirmed account", func() bool {
		_, body := accountsAnswer(t, d.addr)
		return strings.Contains(body, ref) && liveSessionRow(t, d.addr, first) != nil && liveSessionRow(t, d.addr, second) != nil
	})

	writeCodexSession(t, codexHome, first, codexTurnLine(began, resets, 0, 10)+codexTurnLine(time.Now(), resets, 3_000_000, 10))
	waitFor("the first session's cost", func() bool { return cost(first) == 3 })
	writeCodexSession(t, codexHome, second, codexTurnLine(began, resets, 0, 10)+codexTurnLine(time.Now(), resets, 1_000_000, 14))
	waitFor("the second session's cost", func() bool { return cost(second) == 1 })

	_, body := accountsAnswer(t, d.addr)
	var doc session.AccountsDocument
	if err := json.Unmarshal([]byte(body), &doc); err != nil || len(doc.Accounts) != 1 {
		t.Fatalf("%v: accounts = %s, want one: the first session's reading is covered", err, body)
	}
	w := doc.Accounts[0].Windows[0]
	want := []session.WindowSession{{SessionID: first, Points: 3}, {SessionID: second, Points: 1}}
	if w.UsedPercent == nil || *w.UsedPercent != 14 || w.UnattributedPoints == nil || *w.UnattributedPoints != 10 || !slices.Equal(w.Sessions, want) {
		t.Errorf("window = %s, want 14%% with %+v and 10 unattributed", body, want)
	}
	if strings.Contains(body, "acct-live") {
		t.Errorf("the document names the account id: %s", body)
	}
	d.shutdown(t)
}
