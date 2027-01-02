//go:build live_probe

package codexresets

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"irrlicht/core/ports/outbound"
)

// TestLiveProbe runs the real `codex app-server` once, through Program as the daemon
// does, and writes what is kept of the answer to the file named by
// CODEX_RESETS_PROBE_OUT. Nothing else of the answer is written or printed, and
// nothing it sends can use a reset. It needs a codex that is signed in with ChatGPT,
// so it is behind a build tag:
//
//	CODEX_RESETS_PROBE_OUT=/tmp/resets.json go test -tags live_probe \
//	  ./core/adapters/outbound/codexresets/ -run TestLiveProbe -count=1 -v
//
// CODEX_HOME names another home than ~/.codex, as it does for codex.
func TestLiveProbe(t *testing.T) {
	out := os.Getenv("CODEX_RESETS_PROBE_OUT")
	if out == "" {
		t.Fatal("CODEX_RESETS_PROBE_OUT names no file")
	}
	home := os.Getenv(homeVariable)
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		home = filepath.Join(user, ".codex")
	}
	// The two fields codex.AccountReader reads, and no other.
	var login struct {
		AuthMode string `json:"auth_mode"`
		Tokens   struct {
			AccountID string `json:"account_id"`
		} `json:"tokens"`
	}
	raw, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil || json.Unmarshal(raw, &login) != nil || login.AuthMode != "chatgpt" {
		t.Fatal("this home has no readable ChatGPT login")
	}
	resp, err := Program{Find: InstalledCodex, Home: home, Account: login.Tokens.AccountID}.
		Fetch(context.Background(), outbound.AccountQuotaRequest{DestinationKey: DestinationKey})
	if err != nil {
		t.Fatal(err)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, resp.Body, "", "  "); err != nil {
		t.Fatal(err)
	}
	indented.WriteByte('\n')
	if err := os.WriteFile(out, indented.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s", out)
}
