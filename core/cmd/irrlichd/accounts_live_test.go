package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	ls := filepath.Join(t.TempDir(), "irrlicht-ls")
	if out, err := exec.Command("go", "build", "-o", ls, "../irrlicht-ls").CombinedOutput(); err != nil {
		t.Fatalf("go build irrlicht-ls: %v\n%s", err, out)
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
