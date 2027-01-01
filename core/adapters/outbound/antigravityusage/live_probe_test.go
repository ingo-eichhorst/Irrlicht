//go:build live_probe

package antigravityusage

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"irrlicht/core/ports/outbound"
)

// TestLiveProbe runs the real `agy usage --json` once, through Program as the
// daemon does, and writes what Redact keeps of the answer to the file named by
// AGY_USAGE_PROBE_OUT. Nothing else of the answer is written or printed. It needs
// a signed-in agy, so it is behind a build tag:
//
//	AGY_USAGE_PROBE_OUT=/tmp/usage.json go test -tags live_probe \
//	  ./core/adapters/outbound/antigravityusage/ -run TestLiveProbe -count=1 -v
func TestLiveProbe(t *testing.T) {
	out := os.Getenv("AGY_USAGE_PROBE_OUT")
	if out == "" {
		t.Fatal("AGY_USAGE_PROBE_OUT names no file")
	}
	resp, err := Program{Find: InstalledAgy}.Fetch(context.Background(), outbound.AccountQuotaRequest{DestinationKey: DestinationKey})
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
