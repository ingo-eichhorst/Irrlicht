//go:build live_probe

// openrouteraccountapi_live_probe_test.go is issue #2009 §6's two OpenRouter
// probes: one GET of /key and one of /credits with the same key. It has
// NEVER been run. The run that wrote it had no OpenRouter key, so treat it as
// the recorded command, not as evidence.
//
// It never builds in the ordinary suite. To run it, by hand, once:
//
//	OPENROUTER_API_KEY=... go test -tags live_probe \
//	  ./core/adapters/outbound/openrouteraccountapi/... -run TestLiveProbe -v
//
// The key comes from this test process's own environment only; nothing here
// reads a file or a keychain. It goes through accountquota.HTTPTransport and
// writes, to OPENROUTER_LIVE_PROBE_OUT or
// openrouteraccountapi_live_probe_result.json (gitignored), a record whose
// only body content is the two Redact functions' output. The record names
// the keys of each response, never the values the redaction dropped.
package openrouteraccountapi

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/accountquota"
	outbound "irrlicht/core/ports/outbound"
)

type liveProbeResult struct {
	Request      string          `json:"request"`
	StatusCode   int             `json:"status_code,omitempty"`
	FetchError   string          `json:"fetch_error,omitempty"`
	DataKeys     []string        `json:"data_keys,omitempty"`
	RedactedBody json.RawMessage `json:"redacted_body,omitempty"`
}

func TestLiveProbe(t *testing.T) {
	key := os.Getenv("OPENROUTER_API_KEY")
	if key == "" {
		t.Skip("OPENROUTER_API_KEY is not set — no request made")
	}
	transport, err := accountquota.NewHTTPTransport(Destinations())
	if err != nil {
		t.Fatalf("NewHTTPTransport: %v", err)
	}
	record := struct {
		Date    string            `json:"date"`
		Results []liveProbeResult `json:"results"`
	}{Date: time.Now().UTC().Format(time.RFC3339)}
	redact := map[string]func([]byte) ([]byte, error){
		KeyDestinationKey:     RedactKeyResponse,
		CreditsDestinationKey: RedactCreditsResponse,
	}
	for _, d := range Destinations() {
		record.Results = append(record.Results, probe(t, transport, d, key, redact[d.Key]))
	}
	out := os.Getenv("OPENROUTER_LIVE_PROBE_OUT")
	if out == "" {
		out = "openrouteraccountapi_live_probe_result.json"
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(out, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", out, err)
	}
	t.Logf("probe result written to %s", out)
}

func probe(t *testing.T, transport outbound.AccountQuotaTransport, d outbound.FixedDestination, key string, redact func([]byte) ([]byte, error)) liveProbeResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	result := liveProbeResult{Request: d.Method + " " + d.URL}
	resp, err := transport.Fetch(ctx, outbound.AccountQuotaRequest{
		DestinationKey: d.Key,
		Credential:     outbound.NewCredential(key),
		Auth:           Auth(),
		SessionID:      "live-probe-2009",
	})
	if err != nil {
		result.FetchError = err.Error()
		return result
	}
	result.StatusCode = resp.StatusCode
	var raw struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if json.Unmarshal(resp.Body, &raw) == nil {
		result.DataKeys = slices.Sorted(maps.Keys(raw.Data))
	}
	redacted, err := redact(resp.Body)
	if err != nil {
		t.Errorf("%s: %v", result.Request, err)
		return result
	}
	result.RedactedBody = redacted
	return result
}
