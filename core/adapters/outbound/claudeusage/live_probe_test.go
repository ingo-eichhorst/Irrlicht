//go:build live_probe

package claudeusage

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"irrlicht/core/ports/outbound"
)

// TestLiveProbe asks the real claude once, through Program as the daemon does, and
// writes what Keep keeps of the answer to the file named by CLAUDE_USAGE_PROBE_OUT:
// the name, the share and the reset of each limit for a single model. Nothing else of
// the answer is written or printed. It needs a claude that is signed in with a
// subscription, so it is behind a build tag. CLAUDE_CONFIG_DIR names the login to use,
// if it is not the default one:
//
//	CLAUDE_USAGE_PROBE_OUT=/tmp/usage.json go test -tags live_probe \
//	  ./core/adapters/outbound/claudeusage/ -run TestLiveProbe -count=1 -v
func TestLiveProbe(t *testing.T) {
	out := os.Getenv("CLAUDE_USAGE_PROBE_OUT")
	if out == "" {
		t.Fatal("CLAUDE_USAGE_PROBE_OUT names no file")
	}
	claude := Program{Find: InstalledClaude, ConfigDir: os.Getenv(configDirVariable), WorkDir: t.TempDir()}
	resp, err := claude.Fetch(context.Background(), outbound.AccountQuotaRequest{DestinationKey: DestinationKey})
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
