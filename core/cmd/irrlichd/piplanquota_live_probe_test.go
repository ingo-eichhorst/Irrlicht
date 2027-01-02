//go:build live_probe

// piplanquota_live_probe_test.go is the one request that would settle whether the
// login Pi stores for a plan gets an answer from that plan's quota address (issue
// #2396). It has NEVER been run with a real login, because nobody who worked on it
// had one. Treat it as the recorded command, not as evidence.
//
// It never builds in the ordinary suite. To run it, by hand, once:
//
//	PI_PROVIDER=zai go test -tags live_probe ./core/cmd/irrlichd/ -run TestLiveProbe_PiPlanQuota -v
//
// PI_PROVIDER is zai or kimi-coding. It reads the login from the directory where
// the daemon finds Pi, ~/.pi/agent or PI_CODING_AGENT_DIR, with the code the daemon
// uses, and sends it to the provider's one reviewed address. When Pi's configuration
// names another address, nothing is sent.
//
// The result goes to PI_LIVE_PROBE_OUT, or to piplanquota_live_probe_result.json
// beside this file (gitignored). Of the answer it holds only what the provider's
// redaction keeps. A login or a fingerprint is never in it.
package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/agentpaths"
	"irrlicht/core/adapters/inbound/agents/claudesettings"
	"irrlicht/core/adapters/inbound/agents/pi"
	"irrlicht/core/adapters/outbound/accountquota"
	"irrlicht/core/adapters/outbound/kimiaccountapi"
	"irrlicht/core/adapters/outbound/zaiaccountapi"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

func TestLiveProbe_PiPlanQuota(t *testing.T) {
	plans := map[string]struct {
		provider    routedAccountProvider
		destination string
		auth        outbound.AuthMethod
		redact      func([]byte) ([]byte, error)
		build       func([]byte, time.Time) (session.RateLimitSnapshot, error)
	}{
		"zai":         {zaiAccountProvider, zaiaccountapi.DestinationKey, zaiaccountapi.Auth(), zaiaccountapi.RedactQuotaResponse, zaiaccountapi.BuildSnapshot},
		"kimi-coding": {kimiAccountProvider, kimiaccountapi.DestinationKeyFor(kimiaccountapi.KeyProvider.Host), kimiaccountapi.Auth(), kimiaccountapi.RedactUsages, kimiaccountapi.BuildSnapshot},
	}
	name := os.Getenv("PI_PROVIDER")
	if name == "" {
		t.Skip("PI_PROVIDER is not set: no login read, no request made")
	}
	plan, ok := plans[name]
	if !ok {
		t.Fatalf("PI_PROVIDER is %q, want zai or kimi-coding: no login read, no request made", name)
	}
	sessions, err := agentpaths.AbsRoot(pi.Source().(agent.FilesUnderRoot).RootDirFor(runtime.GOOS))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := plan.provider.newReader(claudesettings.ReadEnv)
	if err != nil {
		t.Fatal(err)
	}
	// The reader finds Pi's directory from a transcript's path and does not open it.
	cred, err := reader.ReadLogin(plan.provider.logins[0].read, filepath.Join(sessions, "--probe--", "probe.jsonl"))
	if err != nil {
		t.Fatalf("no request made: %v", err)
	}
	transport, err := accountquota.NewHTTPTransport(plan.provider.destinations)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	record := struct {
		Date           string          `json:"date"`
		Provider       string          `json:"provider"`
		StatusCode     int             `json:"status_code,omitempty"`
		FetchError     string          `json:"fetch_error,omitempty"`
		RedactedAnswer json.RawMessage `json:"redacted_answer,omitempty"`
		RedactError    string          `json:"redact_error,omitempty"`
		ParseError     string          `json:"parse_error,omitempty"`
	}{Date: time.Now().UTC().Format(time.RFC3339), Provider: name}
	resp, err := transport.Fetch(ctx, outbound.AccountQuotaRequest{
		DestinationKey: plan.destination, Credential: cred.Key, Auth: plan.auth, SessionID: "live-probe-2396",
	})
	if err != nil {
		record.FetchError = err.Error()
	} else {
		record.StatusCode = resp.StatusCode
		if redacted, err := plan.redact(resp.Body); err != nil {
			record.RedactError = err.Error()
		} else {
			record.RedactedAnswer = redacted
		}
		if _, err := plan.build(resp.Body, time.Now()); err != nil {
			record.ParseError = err.Error()
		}
	}
	out := os.Getenv("PI_LIVE_PROBE_OUT")
	if out == "" {
		out = "piplanquota_live_probe_result.json"
	}
	encoded, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("probe result written to %s", out)
}
