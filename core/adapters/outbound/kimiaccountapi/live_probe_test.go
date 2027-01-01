//go:build live_probe

// live_probe_test.go is the one request that would settle what is open about Kimi
// (replaydata/providers/kimi/manifest.json). It has NEVER been run, because nobody who
// worked on it had a Kimi Code plan. Treat it as the recorded command, not as evidence.
//
// It never builds in the ordinary suite. To run it, by hand, once:
//
//	KIMI_KEY_FILE=/path/to/key KIMI_HOST=api.kimi.ai go test -tags live_probe \
//	  ./core/adapters/outbound/kimiaccountapi/ -run TestLiveProbe -v
//
// The file holds the key and nothing else. KIMI_HOST is the host in the
// ANTHROPIC_BASE_URL that the key is used with, api.kimi.ai or api.kimi.com; with any
// other value nothing is sent. The key goes to that one host through
// accountquota.HTTPTransport.
//
// The result goes to KIMI_LIVE_PROBE_OUT, or to live_probe_result.json beside this
// file (gitignored). Of the answer it holds what RedactUsages keeps, and the names of
// its top-level fields, so that an answer in a third shape leaves a trace.
package kimiaccountapi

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
	path := os.Getenv("KIMI_KEY_FILE")
	if path == "" {
		t.Skip("KIMI_KEY_FILE is not set: no request made")
	}
	host := os.Getenv("KIMI_HOST")
	destination := DestinationKeyFor(host)
	if destination == "" {
		t.Fatalf("KIMI_HOST is %q, want %s or %s: no request made", host, HostGlobal, Host)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the key file: %v", err)
	}
	transport, err := accountquota.NewHTTPTransport(Destinations())
	if err != nil {
		t.Fatalf("NewHTTPTransport: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	record := struct {
		Date           string          `json:"date"`
		Request        string          `json:"request"`
		StatusCode     int             `json:"status_code,omitempty"`
		FetchError     string          `json:"fetch_error,omitempty"`
		TopLevelFields []string        `json:"top_level_fields,omitempty"`
		RedactedAnswer json.RawMessage `json:"redacted_answer,omitempty"`
		ParseError     string          `json:"parse_error,omitempty"`
	}{Date: time.Now().UTC().Format(time.RFC3339), Request: "GET https://" + host + usagesPath}
	resp, err := transport.Fetch(ctx, outbound.AccountQuotaRequest{
		DestinationKey: destination,
		Credential:     outbound.NewCredential(strings.TrimSpace(string(data))),
		Auth:           Auth(),
		SessionID:      "live-probe-2367",
	})
	if err != nil {
		record.FetchError = err.Error()
	} else {
		record.StatusCode = resp.StatusCode
		var top map[string]json.RawMessage
		if json.Unmarshal(resp.Body, &top) == nil {
			record.TopLevelFields = slices.Sorted(maps.Keys(top))
		}
		if redacted, err := RedactUsages(resp.Body); err == nil {
			record.RedactedAnswer = redacted
		}
		if _, err := BuildSnapshot(resp.Body, time.Now()); err != nil {
			record.ParseError = err.Error()
		}
	}
	out := os.Getenv("KIMI_LIVE_PROBE_OUT")
	if out == "" {
		out = "live_probe_result.json"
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
