//go:build live_probe

// minimaxaccountapi_live_probe_test.go is issue #2010 §6.2's account request
// for MiniMax: one GET of the plan quota of one region. It has NEVER been
// run. The run that wrote it had no MiniMax plan, so treat it as the recorded
// command, not as evidence.
//
// It never builds in the ordinary suite. To run it, by hand, once:
//
//	MINIMAX_KEY_FILE=/path/to/key go test -tags live_probe \
//	  ./core/adapters/outbound/minimaxaccountapi/... -run TestLiveProbe -v
//
// The file holds the plan key and nothing else. Set MINIMAX_REGION=china for a
// key made on platform.minimax.cn; unset means international, and any other
// value stops the probe before it sends anything. The key goes to that one region through
// accountquota.HTTPTransport, and only if it begins with PlanKeyPrefix. The
// record goes to MINIMAX_LIVE_PROBE_OUT, or
// minimaxaccountapi_live_probe_result.json (gitignored). Its only body content
// is RedactQuotaResponse's output, plus the names of the fields that were
// there, never the values the redaction dropped.
package minimaxaccountapi

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/accountquota"
	outbound "irrlicht/core/ports/outbound"
)

func TestLiveProbe(t *testing.T) {
	path := os.Getenv("MINIMAX_KEY_FILE")
	if path == "" {
		t.Skip("MINIMAX_KEY_FILE is not set — no request made")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the key file: %v", err)
	}
	key := strings.TrimSpace(string(data))
	if !strings.HasPrefix(key, PlanKeyPrefix) {
		t.Fatalf("the key does not begin with %s, so it is not a plan key — no request made", PlanKeyPrefix)
	}
	// A region this does not know is refused, not read as the international
	// one: the key would go to the other region.
	var host string
	switch region := os.Getenv("MINIMAX_REGION"); region {
	case "", "international":
		host = Host
	case "china":
		host = HostChina
	default:
		t.Fatalf("MINIMAX_REGION is %q, want china or international — no request made", region)
	}
	transport, err := accountquota.NewHTTPTransport(Destinations())
	if err != nil {
		t.Fatalf("NewHTTPTransport: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	record := struct {
		Date         string          `json:"date"`
		Request      string          `json:"request"`
		StatusCode   int             `json:"status_code,omitempty"`
		FetchError   string          `json:"fetch_error,omitempty"`
		BodyCheck    string          `json:"body_check,omitempty"`
		TopLevelKeys []string        `json:"top_level_keys,omitempty"`
		PoolKeys     []string        `json:"pool_keys,omitempty"`
		RedactedBody json.RawMessage `json:"redacted_body,omitempty"`
		ParseError   string          `json:"parse_error,omitempty"`
	}{Date: time.Now().UTC().Format(time.RFC3339), Request: "GET https://" + host + quotaPath}
	resp, err := transport.Fetch(ctx, outbound.AccountQuotaRequest{
		DestinationKey: DestinationKeyFor(host),
		Credential:     outbound.NewCredential(key),
		Auth:           Auth(),
		SessionID:      "live-probe-2010",
	})
	if err != nil {
		record.FetchError = err.Error()
	} else {
		record.StatusCode = resp.StatusCode
		if err := CheckBody(resp.Body); err != nil {
			record.BodyCheck = err.Error()
		}
		var top map[string]json.RawMessage
		if json.Unmarshal(resp.Body, &top) == nil {
			record.TopLevelKeys = slices.Sorted(maps.Keys(top))
		}
		var pools []map[string]json.RawMessage
		if json.Unmarshal(top["model_remains"], &pools) == nil && len(pools) > 0 {
			record.PoolKeys = slices.Sorted(maps.Keys(pools[0]))
		}
		if redacted, err := RedactQuotaResponse(resp.Body); err == nil {
			record.RedactedBody = redacted
		}
		if _, err := Parse(resp.Body, time.Now()); err != nil {
			record.ParseError = err.Error()
		}
	}
	out := os.Getenv("MINIMAX_LIVE_PROBE_OUT")
	if out == "" {
		out = "minimaxaccountapi_live_probe_result.json"
	}
	encoded, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		t.Fatalf("write %s: %v", out, err)
	}
	t.Logf("probe result written to %s", out)
}
