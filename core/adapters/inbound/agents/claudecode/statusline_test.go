package claudecode

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/internal/contracttesting"
)

type fakeRateLimitIngester struct {
	calls []rateLimitCall
}

type rateLimitCall struct {
	path string
	snap *session.RateLimitSnapshot
}

func (f *fakeRateLimitIngester) ReceiveClaudeStatusline(_ string, path string, snap *session.RateLimitSnapshot) bool {
	f.calls = append(f.calls, rateLimitCall{path: path, snap: snap})
	return true
}

func (f *fakeRateLimitIngester) reset() {
	f.calls = nil
}

type silentLogger struct{}

func (silentLogger) LogInfo(string, string, string)                       {}
func (silentLogger) LogError(string, string, string)                      {}
func (silentLogger) LogProcessingTime(string, string, int64, int, string) {}
func (silentLogger) Close() error                                         { return nil }

func TestStatuslineHandler_IngestsRateLimits(t *testing.T) {
	target := &fakeRateLimitIngester{}
	h := NewStatuslineHandler(target, nil, silentLogger{})
	transcript := inTreeTranscript(t, "abc")

	body := `{
		"session_id": "abc",
		"transcript_path": "` + transcript + `",
		"rate_limits": {
			"five_hour": {"used_percentage": 47, "resets_at": 1778761800},
			"seven_day": {"used_percentage": 14.0, "resets_at": 1779188400}
		}
	}`
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/hooks/claudecode/statusline", bytes.NewBufferString(body))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rr.Code, rr.Body.String())
	}
	if len(target.calls) != 1 {
		t.Fatalf("expected one statusline call, got %d", len(target.calls))
	}
	call := target.calls[0]
	if call.path != transcript {
		t.Errorf("wrong path: got %s, want the confined transcript %s", call.path, transcript)
	}
	if len(call.snap.Windows) != 2 {
		t.Fatalf("expected 2 windows, got %d", len(call.snap.Windows))
	}
	if call.snap.Windows[0].WindowMinutes != 300 || call.snap.Windows[0].UsedPercent != 47 {
		t.Errorf("five_hour mapping wrong: %+v", call.snap.Windows[0])
	}
	if call.snap.Windows[1].WindowMinutes != 10080 {
		t.Errorf("seven_day mapping wrong: %+v", call.snap.Windows[1])
	}
}

// TestStatuslineHandler_StampsProviderIdentity is #1994's red-first proof
// for the identity stamp: reaching this handler with a real rate_limits
// block is session-specific evidence that this session's quota is
// Anthropic's own consumer subscription (a Bedrock/Vertex or API-key
// session never sends this block at all — see statuslineToSnapshot's doc
// comment). The snapshot must carry that evidence ITSELF — a provider, an
// observation source, and a confirmed attribution quality — rather than
// leaving ProviderForSession to infer it from the "claude-code" adapter
// name, which cannot distinguish an Anthropic-direct session from a
// Bedrock/Vertex one.
func TestStatuslineHandler_StampsProviderIdentity(t *testing.T) {
	target := &fakeRateLimitIngester{}
	h := NewStatuslineHandler(target, nil, silentLogger{})
	transcript := inTreeTranscript(t, "abc")

	body := `{
		"session_id": "abc",
		"transcript_path": "` + transcript + `",
		"rate_limits": {
			"five_hour": {"used_percentage": 47, "resets_at": 1778761800}
		}
	}`
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/hooks/claudecode/statusline", bytes.NewBufferString(body))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rr.Code, rr.Body.String())
	}
	if len(target.calls) != 1 {
		t.Fatalf("expected one statusline call, got %d", len(target.calls))
	}
	snap := target.calls[0].snap
	if snap.Provider != session.ProviderAnthropic {
		t.Errorf("Provider: got %q, want %q", snap.Provider, session.ProviderAnthropic)
	}
	if snap.ObservationSource == "" {
		t.Error("ObservationSource: got empty, want a named source (e.g. \"hook\")")
	}
	if snap.AttributionEvidence == "" {
		t.Error("AttributionEvidence: got empty, want a named evidence descriptor")
	}
	if snap.AttributionQuality != session.AttributionQualityConfirmed {
		t.Errorf("AttributionQuality: got %q, want %q", snap.AttributionQuality, session.AttributionQualityConfirmed)
	}
}

// A tick without the block is passed on as one without a quota (#2369).
func TestStatuslineHandler_NoRateLimitsBlockIsOk(t *testing.T) {
	target := &fakeRateLimitIngester{}
	h := NewStatuslineHandler(target, nil, silentLogger{})

	transcript := inTreeTranscript(t, "abc")
	body := `{"session_id":"abc","transcript_path":"` + transcript + `"}`
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/x", bytes.NewBufferString(body))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for API-key path (no rate_limits), got %d", rr.Code)
	}
	if len(target.calls) != 1 || target.calls[0].path != transcript || target.calls[0].snap != nil {
		t.Fatalf("statusline calls for an absent block = %+v, want one with a nil snapshot", target.calls)
	}
}

func TestStatuslineHandler_RejectsMissingTranscriptPath(t *testing.T) {
	h := NewStatuslineHandler(&fakeRateLimitIngester{}, nil, silentLogger{})
	body := `{"session_id":"abc"}`
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/x", bytes.NewBufferString(body))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rr.Code)
	}
}

func TestStatuslineHandler_RejectsNonPost(t *testing.T) {
	h := NewStatuslineHandler(&fakeRateLimitIngester{}, nil, silentLogger{})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/x", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rr.Code)
	}
}

func TestStatuslineHandler_SampledAtUsesClock(t *testing.T) {
	pinned := time.Unix(1700000000, 0).UTC()
	prev := statuslineNow
	statuslineNow = func() time.Time { return pinned }
	t.Cleanup(func() { statuslineNow = prev })

	target := &fakeRateLimitIngester{}
	h := NewStatuslineHandler(target, nil, silentLogger{})
	body := `{"transcript_path":"` + inTreeTranscript(t, "x") + `","rate_limits":{"five_hour":{"used_percentage":1,"resets_at":2}}}`
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/x", bytes.NewBufferString(body))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatal(rr.Body.String())
	}
	if target.calls[0].snap.SampledAt != pinned.Unix() {
		t.Errorf("SampledAt = %d, want %d", target.calls[0].snap.SampledAt, pinned.Unix())
	}
}

func TestChainStatuslineCommand_BareInstall(t *testing.T) {
	got := chainStatuslineCommand("")
	if got != installedStatuslineCommand() {
		t.Errorf("expected canonical command on empty input, got %q", got)
	}
}

func TestChainStatuslineCommand_IdempotentOnCanonical(t *testing.T) {
	got := chainStatuslineCommand(installedStatuslineCommand())
	if got != installedStatuslineCommand() {
		t.Errorf("expected idempotency, got %q", got)
	}
}

func TestChainStatuslineCommand_WrapsThirdPartyCommand(t *testing.T) {
	user := "/usr/local/bin/my-statusline --foo"
	got := chainStatuslineCommand(user)
	if !strings.Contains(got, user) {
		t.Errorf("expected wrap to preserve user command, got %q", got)
	}
	if !strings.Contains(got, statuslineSentinel) {
		t.Errorf("expected wrap to include our sentinel, got %q", got)
	}
	if !strings.HasPrefix(got, `bash -c 'tee >(`) {
		t.Errorf("expected wrap to start with `bash -c 'tee >(`, got %q", got)
	}
}

func TestChainStatuslineCommand_RewritesStaleManagedForm(t *testing.T) {
	stale := "curl --silent " + statuslineSentinel + " /old"
	got := chainStatuslineCommand(stale)
	if got != installedStatuslineCommand() {
		t.Errorf("expected stale managed command to be rewritten to canonical, got %q", got)
	}
}

func TestUnchainStatuslineCommand_RoundTripsUserCommand(t *testing.T) {
	user := "/usr/local/bin/my-statusline --foo"
	wrapped := chainStatuslineCommand(user)
	if got := unchainStatuslineCommand(wrapped); got != user {
		t.Errorf("round-trip mismatch: got %q want %q", got, user)
	}
}

func TestUnchainStatuslineCommand_StandaloneReturnsEmpty(t *testing.T) {
	if got := unchainStatuslineCommand(installedStatuslineCommand()); got != "" {
		t.Errorf("expected empty for standalone install, got %q", got)
	}
}

func TestChainStatuslineCommand_WrapUsesBashEnvelope(t *testing.T) {
	user := "/usr/local/bin/my-statusline"
	got := chainStatuslineCommand(user)
	if !strings.HasPrefix(got, `bash -c 'tee >(`) {
		t.Errorf("expected bash -c envelope, got %q", got)
	}
	// v3: curl sits in the process sub; user command is last (ends with user+quote).
	if !strings.HasSuffix(got, user+`'`) {
		t.Errorf("expected user command at end of pipeline, got %q", got)
	}
	if !strings.Contains(got, statuslineSentinel) {
		t.Errorf("expected sentinel in process sub, got %q", got)
	}
}

// TestChainStatuslineCommand_MigratesV1WrapToV2 covers the existing-install
// path: users who picked up the first (broken) statusline wrap end up with a
// `tee >(…) | curl …` command in settings.json that fails under POSIX sh.
// On the next daemon start, we must unwrap their command and re-chain it in
// the bash-envelope form — not overwrite it with the standalone install,
// which would drop their original statusline script.
// TestChainStatuslineCommand_RoundTripsSingleQuotedCommand pins the
// escape contract. The wrap embeds the user command inside
// `bash -c '…'`, so any single quote in the user command has to be
// escaped (the POSIX close-escape-reopen idiom: quote, backslash-quote,
// quote) for the wrapped form to parse, AND
// reversed when we unchain it back. Easy to break either side.
func TestChainStatuslineCommand_RoundTripsSingleQuotedCommand(t *testing.T) {
	originals := []string{
		`echo 'hello'`,
		`bash -c 'set -e; echo ok'`,
		`/usr/local/bin/x --flag 'a b' --other "ok"`,
		`echo "no single quotes here"`,
		`printf '%s\n' '<hi>'`,
	}
	for _, original := range originals {
		t.Run(original, func(t *testing.T) {
			wrapped := chainStatuslineCommand(original)
			if !strings.HasPrefix(wrapped, `bash -c 'tee >(`) {
				t.Fatalf("expected v2 wrap, got %q", wrapped)
			}
			unwrapped := unchainStatuslineCommand(wrapped)
			if unwrapped != original {
				t.Errorf("round-trip mismatch:\n  in:  %q\n  out: %q\n  via: %q",
					original, unwrapped, wrapped)
			}
		})
	}
}

// TestUnchainStatuslineCommand_ToleratesExtraWhitespace covers the
// regex-based boundary detection in the unchain path. A hand-edited
// wrap with extra spaces around the pipe should still round-trip
// through unchain → chain.
func TestUnchainStatuslineCommand_ToleratesExtraWhitespace(t *testing.T) {
	hand := `bash -c 'tee >(/usr/local/bin/x)   |  curl -fsS --max-time 1 -X POST --data-binary @- ` +
		`http://localhost:7837/api/v1/hooks/claudecode/statusline >/dev/null 2>&1 || true'`
	if got := unchainStatuslineCommand(hand); got != `/usr/local/bin/x` {
		t.Errorf("expected user command despite extra whitespace, got %q", got)
	}
}

func TestChainStatuslineCommand_MigratesOldWrapsToV3(t *testing.T) {
	userCmd := "bash ~/.claude/interplay-statusline.sh"
	// v1 (no bash envelope)
	v1 := "tee >(" + userCmd + ") | curl -fsS --max-time 1 -X POST --data-binary @- " +
		"http://localhost:7837/api/v1/hooks/claudecode/statusline >/dev/null 2>&1 || true"
	// v2 (user command in process sub)
	v2 := `bash -c 'tee >(` + userCmd + `) | curl -fsS --max-time 1 -X POST --data-binary @- ` +
		`http://localhost:7837/api/v1/hooks/claudecode/statusline >/dev/null 2>&1 || true'`
	for _, old := range []string{v1, v2} {
		got := chainStatuslineCommand(old)
		if !strings.HasPrefix(got, bashEnvelopeOpen+teeSubOpen+installedStatuslineCommand()+wrapPipe) {
			t.Errorf("expected v3 form after migration, got %q", got)
		}
		if !strings.Contains(got, userCmd) {
			t.Errorf("expected user command to survive migration, got %q", got)
		}
	}
}

// TestStatuslineHandler_ConsentGateDropsWhenNotGranted is this receiver's only
// hand-written consent test, and since #1488 its silence assertion is the only
// part of it that still discriminates: DecodeConfined refuses the same request
// on the declared key, so deleting the gate in serveStatuslineRequest leaves
// the drop assertion and three of the four contract arms green (measured).
// This receiver declares ONE permission, so unlike the hook receivers it keeps
// no second gate whose deletion would redden — the silence is what is left.
func TestStatuslineHandler_ConsentGateDropsWhenNotGranted(t *testing.T) {
	target := &fakeRateLimitIngester{}
	log := &contracttesting.RecordingLogger{}
	h := NewStatuslineHandler(target, fakeGate(false), log)

	body := `{
		"session_id": "abc",
		"transcript_path": "` + inTreeTranscript(t, "abc") + `",
		"rate_limits": {
			"five_hour": {"used_percentage": 47, "resets_at": 1778761800}
		}
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hooks/claudecode/statusline", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if len(target.calls) != 0 {
		t.Fatalf("ingested %d snapshots while permission not granted", len(target.calls))
	}
	if len(log.Errors()) != 0 {
		t.Errorf("a statusline-denied tick logged %d error(s): %v — the statusline hook fires on "+
			"every prompt render, so refusing it anywhere but this receiver's own gate floods the "+
			"log of a user who declined the feature", len(log.Errors()), log.Errors())
	}
}

// TestStatuslineHandler_PermissionGateContract generalizes
// ConsentGateDropsWhenNotGranted into the shared issue #797 contract: an
// inbound statusline POST must be dropped while PermissionKeyStatusline is
// pending or denied, ingested once granted, and dropped again once
// revoked.
func TestStatuslineHandler_PermissionGateContract(t *testing.T) {
	body := `{
		"session_id": "abc",
		"transcript_path": "` + inTreeTranscript(t, "abc") + `",
		"rate_limits": {
			"five_hour": {"used_percentage": 47, "resets_at": 1778761800}
		}
	}`

	contracttesting.AssertHookReceiverPermissionGated(t, contracttesting.HookReceiverGate{
		// This endpoint is a hook receiver too, so the two permissions it must
		// NOT be gated on are the ones a copy-paste from hooks.go would reach
		// for. It owes no transcripts consent of its own: the transcript path
		// it forwards is used as a map key by metrics.IngestRateLimit, never
		// opened (issue #1466 is about the READ, and there is none here).
		//
		// Foreign is non-empty here and empty at every other hook receiver, and
		// the asymmetry is the whole reason the field exists: this is the one
		// receiver declaring a SINGLE permission, so its derived set leaves
		// nothing to hold open and the #1475 isolation arm would have no state
		// to run in.
		Foreign: []string{PermissionKeyHooks, PermissionKeyTranscripts},
		Build: func(t *testing.T, gate *contracttesting.ConsentGate) contracttesting.GatedHookReceiver {
			target := &fakeRateLimitIngester{}
			h := NewStatuslineHandler(target, gate, silentLogger{})
			return contracttesting.GatedHookReceiver{
				Handler: h,
				Exercise: func() {
					target.reset()
					req := httptest.NewRequest(http.MethodPost, "/api/v1/hooks/claudecode/statusline", strings.NewReader(body))
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Fatalf("status = %d, want 200", rec.Code)
					}
				},
				Observe: func() bool { return len(target.calls) > 0 },
			}
		},
	})
}

// TestStatuslineHandler_DeclaresItsPermission is the LOCK on the single key the
// wiring above used to name through Key (#1450). It is the load-bearing half of
// this receiver's asymmetry: statusline, and NOT hooks or transcripts.
func TestStatuslineHandler_DeclaresItsPermission(t *testing.T) {
	contracttesting.AssertDeclaredPermissions(t,
		NewStatuslineHandler(&fakeRateLimitIngester{}, nil, silentLogger{}),
		PermissionKeyStatusline)
}
