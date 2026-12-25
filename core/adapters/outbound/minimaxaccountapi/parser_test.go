package minimaxaccountapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

const fixtureDir = "../../../../replaydata/providers/minimax/fixtures/"

// documentedNow is the documented example's own clock: its end_time less its
// remains_time.
var documentedNow = time.UnixMilli(1796731215319 - 1553506)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(fixtureDir + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// change is the documented example with fields of its one pool replaced; a nil
// value removes the field.
func change(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(fixture(t, "remains-percent.documented.json"), &body); err != nil {
		t.Fatal(err)
	}
	pool := body["model_remains"].([]any)[0].(map[string]any)
	for k, v := range fields {
		if _, known := pool[k]; !known {
			t.Fatalf("the documented example has no field %q", k)
		}
		if v == nil {
			delete(pool, k)
			continue
		}
		pool[k] = v
	}
	out, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// shown renders the windows of a snapshot: "300:8 10080:19".
func shown(s session.RateLimitSnapshot) string {
	var out []string
	for _, w := range s.Windows {
		out = append(out, fmt.Sprintf("%d:%v", w.WindowMinutes, w.UsedPercent))
	}
	return strings.Join(out, " ")
}

// Target of W1 (used read as remaining) in
// tools/lib/minimax-coding-plan-mutations_test.sh.
func TestBuildSnapshot_DocumentedExample(t *testing.T) {
	s, err := BuildSnapshot(fixture(t, "remains-percent.documented.json"), documentedNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(s); got != "300:8 10080:19" {
		t.Errorf("windows (minutes:used) = %s, want 300:8 10080:19", got)
	}
	if len(s.Windows) != 2 || s.Windows[0].ResetsAt != 1796731215 || s.Windows[1].ResetsAt != 1797274352 {
		t.Errorf("windows = %+v, want the resets of end_time and weekly_end_time in seconds", s.Windows)
	}
	for _, w := range s.Windows {
		if w.LimitKind != session.LimitKindAllowance || w.Measure != "" {
			t.Errorf("window = %+v, want an allowance with no unit: the response names none", w)
		}
	}
	if s.Provider != "minimax" || s.Product != Product || s.ObservationSource != "account_api" ||
		s.AttributionEvidence != "minimax_account_api" || s.AttributionQuality != session.AttributionQualityConfirmed {
		t.Errorf("identity = %+v", s)
	}
	if s.PlanType != "" || s.ConfirmedAccountRef != "" || s.QuotaID != "" || s.Credits != nil || s.ReachedType != "" {
		t.Errorf("snapshot = %+v, want no tier, account, credits or reached limit: the response names none", s)
	}
	if want := documentedNow.Unix(); s.SampledAt != want || s.LastSuccessAt != want || s.LastAttemptAt != want {
		t.Errorf("times = %d/%d/%d, want %d", s.SampledAt, s.LastSuccessAt, s.LastAttemptAt, want)
	}
}

// Each row changes one interval of the documented example and leaves the
// other. Target of W2 to W5.
func TestBuildSnapshot_WindowsItDoesNotPublish(t *testing.T) {
	now := documentedNow.UnixMilli()
	for name, tc := range map[string]struct {
		fields map[string]any
		want   string
	}{
		"5h has no limit":             {map[string]any{"current_interval_status": 3}, "10080:19"},
		"5h has no limit and says 0%": {map[string]any{"current_interval_status": 3, "current_interval_used_percent": "0%"}, "10080:19"},
		"1w has no limit":             {map[string]any{"current_weekly_status": 3}, "300:8"},
		"no limit, no percentages":    {map[string]any{"current_interval_status": 3, "current_interval_used_percent": "", "current_interval_total_percent": ""}, "10080:19"},
		"unknown status":              {map[string]any{"current_interval_status": 4}, "10080:19"},
		"no status":                   {map[string]any{"current_interval_status": nil}, "10080:19"},
		"total 150%":                  {map[string]any{"current_weekly_total_percent": "150%"}, "300:8"},
		"total 0%":                    {map[string]any{"current_weekly_total_percent": "0%"}, "300:8"},
		"total missing":               {map[string]any{"current_interval_total_percent": nil}, "10080:19"},
		"used missing":                {map[string]any{"current_interval_used_percent": nil}, "10080:19"},
		"used over a larger total":    {map[string]any{"current_weekly_used_percent": "120%", "current_weekly_total_percent": "150%"}, "300:8"},
		"reset missing":               {map[string]any{"end_time": nil}, "10080:19"},
		"reset zero":                  {map[string]any{"end_time": 0}, "10080:19"},
		"reset now":                   {map[string]any{"end_time": now}, "10080:19"},
		"reset past":                  {map[string]any{"weekly_end_time": now - 1}, "300:8"},
	} {
		s, err := BuildSnapshot(change(t, tc.fields), documentedNow)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := shown(s); got != tc.want {
			t.Errorf("%s: windows (minutes:used) = %s, want %s", name, got, tc.want)
		}
	}
}

// An observed 0 % is a reading, unlike a window without a limit.
func TestBuildSnapshot_ZeroUsedIsAReading(t *testing.T) {
	s, err := BuildSnapshot(change(t, map[string]any{"current_interval_used_percent": "0%", "current_weekly_used_percent": "33.5%"}), documentedNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(s); got != "300:0 10080:33.5" {
		t.Errorf("windows (minutes:used) = %s, want 300:0 10080:33.5", got)
	}
}

func TestBuildSnapshot_ExhaustedIsNamed(t *testing.T) {
	s, err := BuildSnapshot(fixture(t, "remains-percent-weekly-only.shape.json"), documentedNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(s); got != "10080:100" || s.ReachedType != QuotaWeekly {
		t.Errorf("windows = %s, reached = %q, want 10080:100 and %q", got, s.ReachedType, QuotaWeekly)
	}
	s, err = BuildSnapshot(change(t, map[string]any{"current_interval_status": 2, "current_weekly_status": 2}), documentedNow)
	if err != nil {
		t.Fatal(err)
	}
	// The figures stay what was reported; only the status says exhausted.
	if got := shown(s); got != "300:8 10080:19" || s.ReachedType != "5h, 1w" {
		t.Errorf("windows = %s, reached = %q, want 300:8 10080:19 and \"5h, 1w\"", got, s.ReachedType)
	}
}

func TestBuildSnapshot_RefusesTheBody(t *testing.T) {
	pool := func(t *testing.T, names ...string) []byte {
		var pools []string
		for _, n := range names {
			pools = append(pools, `{"model_name":"`+n+`","current_interval_used_percent":"8%","current_interval_total_percent":"100%","current_interval_status":1,"end_time":1796731215319}`)
		}
		return []byte(`{"model_remains":[` + strings.Join(pools, ",") + `],"base_resp":{"status_code":0}}`)
	}
	for name, tc := range map[string]struct {
		body []byte
		want error
	}{
		"no pool":               {pool(t), ErrNoQuotaWindows},
		"another pool only":     {pool(t, "video"), ErrNoQuotaWindows},
		"two general pools":     {pool(t, "general", "general"), ErrAmbiguousPool},
		"no window left":        {change(t, map[string]any{"current_interval_status": 3, "current_weekly_status": 3}), ErrNoQuotaWindows},
		"a number for a string": {change(t, map[string]any{"current_interval_used_percent": 8}), ErrUnreadable},
	} {
		s, err := BuildSnapshot(tc.body, documentedNow)
		if !errors.Is(err, tc.want) || len(s.Windows) != 0 {
			t.Errorf("%s: %v with %d windows, want %v and none", name, err, len(s.Windows), tc.want)
		}
	}
	if s, err := BuildSnapshot(pool(t, "video", "general"), documentedNow); err != nil || shown(s) != "300:8" {
		t.Errorf("another pool beside general: %s, %v, want 300:8", shown(s), err)
	}
}

// Target of W6. A malformed percentage refuses the whole body, and the refusal, which the
// sweep writes to the daemon log, does not repeat it.
func TestBuildSnapshot_MalformedPercentageRefusesTheBody(t *testing.T) {
	for _, bad := range []string{"", "8", "%", " 8%", "8 %", "-8%", "+8%", "8%%", "8,5%", "8.%", "1e1%", "0x8%", "NaN%", "Inf%", "8% RESPONSE-CONTENT", "1000000000%"} {
		for _, field := range []string{"current_interval_used_percent", "current_weekly_total_percent"} {
			s, err := BuildSnapshot(change(t, map[string]any{field: bad}), documentedNow)
			if err == nil {
				t.Errorf("%s = %q was accepted: %s", field, bad, shown(s))
				continue
			}
			if !strings.Contains(err.Error(), "malformed percentage") || strings.Contains(err.Error(), "RESPONSE") {
				t.Errorf("%s = %q: %v, want a malformed percentage, not repeated", field, bad, err)
			}
		}
	}
	// A field missing beside it does not make the malformed one trusted.
	for name, fields := range map[string]map[string]any{
		"used malformed, total missing":   {"current_interval_used_percent": "garbage", "current_interval_total_percent": nil},
		"total malformed, used missing":   {"current_interval_used_percent": nil, "current_interval_total_percent": "garbage"},
		"used malformed, status missing":  {"current_interval_used_percent": "garbage", "current_interval_status": nil},
		"total malformed, unknown status": {"current_interval_total_percent": "garbage", "current_interval_status": 4},
	} {
		if s, err := BuildSnapshot(change(t, fields), documentedNow); err == nil {
			t.Errorf("%s: accepted as %s, want the body refused", name, shown(s))
		}
	}
	if _, err := BuildSnapshot(change(t, map[string]any{"current_interval_used_percent": "101%"}), documentedNow); err == nil {
		t.Error("101% used of 100% was accepted")
	}
}

// MiniMax refuses with HTTP 200.
func TestCheckBody(t *testing.T) {
	for body, want := range map[string]string{
		`{"base_resp":{"status_code":0,"status_msg":"success"}}`:             "",
		`{"base_resp":{"status_code":1016,"status_msg":"RESPONSE-CONTENT"}}`: "auth_rejected: base_resp.status_code 1016",
		`{"base_resp":{"status_code":1003}}`:                                 "auth_rejected: base_resp.status_code 1003",
		`{"base_resp":{"status_code":1002,"status_msg":"rate limit"}}`:       "provider_error: base_resp.status_code 1002",
		`{"base_resp":{"status_code":-1}}`:                                   "provider_error: base_resp.status_code -1",
		`{"base_resp":{}}`:                                                   "provider_error: the body reports no status",
		`{"base_resp":{"status_code":"0"}}`:                                  "provider_error: the body reports no status",
		`{"base_resp":null}`:                                                 "provider_error: the body reports no status",
		`{"model_remains":[]}`:                                               "provider_error: the body reports no status",
		`<html>RESPONSE-CONTENT</html>`:                                      "provider_error: the body reports no status",
		``:                                                                   "provider_error: the body reports no status",
	} {
		err := CheckBody([]byte(body))
		if want == "" {
			if err != nil {
				t.Errorf("%s: %v, want success", body, err)
			}
			continue
		}
		var qerr *outbound.QuotaError
		if !errors.As(err, &qerr) {
			t.Errorf("%s: %v, want a QuotaError", body, err)
			continue
		}
		if got := string(qerr.Reason) + ": " + qerr.Detail; got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
	if CheckBody(fixture(t, "remains-percent-refused.shape.json")) == nil {
		t.Error("the refusal both hosts sent to a request without a key reads as success")
	}
	// A body that says it failed is never a reading, whoever parses it.
	refused := []byte(strings.Replace(string(fixture(t, "remains-percent.documented.json")), `"status_code": 0`, `"status_code": 1016`, 1))
	if s, err := BuildSnapshot(refused, documentedNow); err == nil {
		t.Errorf("a refused body became the reading %s", shown(s))
	}
}

// The redaction keeps what the parser reads and nothing else, and a string
// that is not the documented one does not pass through a field it does read.
func TestRedactQuotaResponse(t *testing.T) {
	for _, name := range []string{"remains-percent-weekly-only.shape.json", "remains-percent-refused.shape.json"} {
		raw := fixture(t, name)
		out, err := RedactQuotaResponse(raw)
		if err != nil || string(out)+"\n" != string(raw) {
			t.Errorf("%s: redacting it again gave %s, %v", name, out, err)
		}
	}
	raw := `{"user_email":"a@b.c","model_remains":[
		{"model_name":"general","current_interval_used_percent":"8%","current_interval_status":1,"end_time":5,"group_id":"g-1"},
		{"model_name":"acct-1","current_weekly_used_percent":"sk-cp-1","current_weekly_total_percent":"100%"}],
		"base_resp":{"status_code":0,"status_msg":"hello a@b.c"}}`
	out, err := RedactQuotaResponse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"a@b.c", "g-1", "group_id", "acct-1", "sk-cp-1", "status_msg", "hello"} {
		if strings.Contains(string(out), forbidden) {
			t.Errorf("redacted output carries %q: %s", forbidden, out)
		}
	}
	for _, kept := range []string{`"general"`, `"8%"`, `"100%"`, `"model_name": "undocumented"`, `"current_weekly_used_percent": "undocumented"`} {
		if !strings.Contains(string(out), kept) {
			t.Errorf("redacted output lost %s: %s", kept, out)
		}
	}
	if out, err := RedactQuotaResponse([]byte(`not json, a@b.c`)); err == nil || out != nil || strings.Contains(err.Error(), "a@b.c") {
		t.Errorf("a body that is not JSON gave %q, %v, want nothing to write", out, err)
	}
}
