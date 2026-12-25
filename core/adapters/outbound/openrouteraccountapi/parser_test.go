package openrouteraccountapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

// documentedKey is the example response of OpenRouter's /key page, read
// 2026-12-25, with the fields this package has no use for left out except
// every one that names someone or something: those are the point here.
// replaydata's key-response.documented.json is this example after
// RedactKeyResponse.
const documentedKey = `{"data":{
  "label":"sk-or-v1-au7...890","limit":100,"limit_remaining":74.5,"limit_reset":"monthly",
  "usage":25.5,"byok_usage":17.38,"include_byok_in_limit":false,"is_management_key":false,
  "creator_user_id":"user_2dHFtVWx2n56w6HkM0000000000","organization_id":null,
  "workspace_id":"0df9e665-d932-5740-b2c7-b52af166bc11",
  "effective_budget":{"budget_id":null,"guardrail_id":"0df9e665-d932-5740-b2c7-b52af166bc11","include_byok":false,
    "limit_usd":50,"remaining_usd":17.5,"reset_interval":"weekly","resets_at":"2026-10-12T00:00:00.000Z",
    "scope":"member","spend_usd":32.5}}}`

// identifying is what documentedKey names, fields and values.
var identifying = []string{
	"label", "sk-or-v1", "creator_user_id", "user_2dHFtVWx2n56w6HkM", "organization_id",
	"workspace_id", "guardrail_id", "budget_id", "0df9e665",
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "replaydata", "providers", "openrouter", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func requireNothingIdentifying(t *testing.T, what, text string) {
	t.Helper()
	for _, leaked := range identifying {
		if strings.Contains(text, leaked) {
			t.Errorf("%s still carries %q:\n%s", what, leaked, text)
		}
	}
}

func TestParseKey_DocumentedExampleGivesBothBoundsAndNoArrangement(t *testing.T) {
	key, err := ParseKey([]byte(documentedKey))
	if err != nil {
		t.Fatal(err)
	}
	want := []Bound{{ProductKeyLimit, 74.5}, {ProductBudget, 17.5}}
	if !reflect.DeepEqual(key.Bounds, want) {
		t.Errorf("bounds = %+v, want %+v", key.Bounds, want)
	}
	// Its byok_usage is 17.38, so the documented key gets no balance.
	if arrangement, why := key.Arrangement(); arrangement != "" || !strings.Contains(why, "BYOK") {
		t.Errorf("arrangement = %q (%q), want none, for BYOK usage", arrangement, why)
	}
	requireNothingIdentifying(t, "the parsed key", fmt.Sprintf("%+v", key))
}

func TestArrangement_OnlyAnObservedZeroIsProviderCredits(t *testing.T) {
	for data, want := range map[string]string{
		`{"byok_usage":0}`:       session.BillingArrangementProviderCredits,
		`{"byok_usage":0.0001}`:  "BYOK",
		`{"byok_usage":-1}`:      "does not report byok_usage",
		`{"byok_usage":null}`:    "does not report byok_usage",
		`{"byok_usage":"0"}`:     "does not report byok_usage",
		`{"byok_usage":1e999}`:   "does not report byok_usage",
		`{"usage_byok":0}`:       "does not report byok_usage",
		`{"byok_usage_daily":0}`: "does not report byok_usage",
	} {
		key, err := ParseKey([]byte(`{"data":` + data + `}`))
		if err != nil {
			t.Errorf("%s: %v", data, err)
			continue
		}
		arrangement, why := key.Arrangement()
		if want == session.BillingArrangementProviderCredits {
			if arrangement != want || why != "" {
				t.Errorf("%s: arrangement = %q (%q), want %q", data, arrangement, why, want)
			}
			continue
		}
		if arrangement != "" || !strings.Contains(why, want) {
			t.Errorf("%s: arrangement = %q (%q), want none, saying %q", data, arrangement, why, want)
		}
	}
}

// An amount that is not there is not a bound of zero.
func TestParseKey_ABoundNeedsItsNumber(t *testing.T) {
	for data, want := range map[string][]Bound{
		`{}`:                                      nil,
		`{"limit":null}`:                          nil,
		`{"limit":100}`:                           nil,
		`{"limit":100,"limit_remaining":0}`:       {{ProductKeyLimit, 0}},
		`{"limit":100,"limit_remaining":-2.5}`:    {{ProductKeyLimit, -2.5}},
		`{"limit":null,"limit_remaining":5}`:      nil,
		`{"limit":100,"limit_remaining":"5"}`:     nil,
		`{"effective_budget":null}`:               nil,
		`{"effective_budget":[]}`:                 nil,
		`{"effective_budget":"member"}`:           nil,
		`{"effective_budget":{"scope":"member"}}`: nil,
		`{"effective_budget":{"scope":"member","remaining_usd":null}}`:      nil,
		`{"effective_budget":{"scope":"member","remaining_usd":0}}`:         {{ProductBudget, 0}},
		`{"effective_budget":{"scope":"key_limit","remaining_usd":3}}`:      {{ProductKeyLimit, 3}},
		`{"effective_budget":{"scope":"never documented"},"limit":1}`:       nil,
		`{"effective_budget":{"scope":7,"remaining_usd":3}}`:                {{ProductBudget, 3}},
		`{"effective_budget":{"remaining_usd":3}}`:                          {{ProductBudget, 3}},
		`{"budgets":[{"scope":"member","remaining_usd":3}]}`:                nil,
		`{"limit":9,"limit_remaining":8,"effective_budget":{"scope":"x"}}`:  {{ProductKeyLimit, 8}},
		`{"limit":9,"limit_remaining":8,"effective_budget":{"scope":null}}`: {{ProductKeyLimit, 8}},
	} {
		key, err := ParseKey([]byte(`{"data":` + data + `}`))
		if err != nil {
			t.Errorf("%s: %v", data, err)
			continue
		}
		if !reflect.DeepEqual(key.Bounds, want) {
			t.Errorf("%s: bounds = %+v, want %+v", data, key.Bounds, want)
		}
	}
}

func TestParseCredits_IsCreditsMinusUsageAndNeverClamped(t *testing.T) {
	for name, want := range map[string]float64{
		"credits-response.documented.json": 74.75,
		"credits-zero.shape.json":          0,
		"credits-negative.shape.json":      -4.25,
	} {
		got, err := ParseCredits(fixture(t, name))
		if err != nil || got != (Bound{ProductCredits, want}) {
			t.Errorf("%s: %+v, %v, want a balance of %v", name, got, err, want)
		}
	}
}

// TestParse_RefusesWhatItCannotRead: the sweep writes a refusal to the daemon
// log, so the error may not repeat what the response held.
func TestParse_RefusesWhatItCannotRead(t *testing.T) {
	const marker = "RESPONSE-CONTENT"
	parsers := map[string]func([]byte) error{
		"key":     func(b []byte) error { _, err := ParseKey(b); return err },
		"credits": func(b []byte) error { _, err := ParseCredits(b); return err },
	}
	both := []string{"", marker, `<html>` + marker, `[]`, `{"data":"` + marker + `"}`, `{"data":["` + marker + `"]}`, `{"data":null}`, `{"error":{"message":"` + marker + `"}}`}
	for name, bodies := range map[string][]string{
		"key": both,
		"credits": append([]string{
			`{"data":{"total_credits":5}}`, `{"data":{"total_usage":5}}`,
			`{"data":{"total_credits":null,"total_usage":0}}`, `{"data":{"total_credits":"` + marker + `","total_usage":0}}`,
			`{"data":{"total_credits":1e999,"total_usage":0}}`,
			// Two finite numbers whose difference is not: JSON cannot say it.
			`{"data":{"total_credits":1e308,"total_usage":-1e308}}`,
		}, both...),
	} {
		for _, body := range bodies {
			err := parsers[name]([]byte(body))
			if err == nil {
				t.Errorf("%s: %q was accepted", name, body)
				continue
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "1e999") {
				t.Errorf("%s: the refusal repeats the response: %v", name, err)
			}
		}
	}
}

func TestTightest_SelectsAndNeverCombines(t *testing.T) {
	limit, budget, credits := Bound{ProductKeyLimit, 5}, Bound{ProductBudget, 5}, Bound{ProductCredits, 5}
	for _, c := range []struct {
		bounds []Bound
		want   Bound
	}{
		{[]Bound{limit}, limit},
		{[]Bound{limit, {ProductBudget, 3}, {ProductCredits, 4}}, Bound{ProductBudget, 3}},
		{[]Bound{limit, budget, {ProductCredits, -1}}, Bound{ProductCredits, -1}},
		{[]Bound{limit, budget, credits}, limit},
		{[]Bound{budget, credits}, budget},
	} {
		if got, ok := Tightest(c.bounds); !ok || got != c.want {
			t.Errorf("Tightest(%+v) = %+v, %v, want %+v", c.bounds, got, ok, c.want)
		}
	}
	if got, ok := Tightest(nil); ok {
		t.Errorf("Tightest(nil) = %+v, want none", got)
	}
}

// The four values a balance can have must differ on the wire, where
// CreditsSnapshot.Balance's omitempty drops a zero.
func TestBuildSnapshot_UnknownAndZeroDifferOnTheWire(t *testing.T) {
	at := time.Unix(1798156800, 0)
	for _, c := range []struct {
		name  string
		bound Bound
		known bool
		want  string
	}{
		{"unknown", Bound{}, false, `{"has_credits":false}`},
		{"zero", Bound{ProductCredits, 0}, true, `{"has_credits":false,"balance_observed":true,"currency":"USD"}`},
		{"negative", Bound{ProductCredits, -4.25}, true, `{"has_credits":false,"balance":-4.25,"balance_observed":true,"currency":"USD"}`},
		{"positive", Bound{ProductBudget, 17.5}, true, `{"has_credits":true,"balance":17.5,"balance_observed":true,"currency":"USD"}`},
	} {
		snap := BuildSnapshot(c.bound, c.known, at)
		got, err := json.Marshal(snap.Credits)
		if err != nil {
			t.Fatal(err)
		}
		var gotMap, wantMap map[string]any
		if json.Unmarshal(got, &gotMap) != nil || json.Unmarshal([]byte(c.want), &wantMap) != nil || !reflect.DeepEqual(gotMap, wantMap) {
			t.Errorf("%s: credits = %s, want %s", c.name, got, c.want)
		}
		if snap.Windows == nil || len(snap.Windows) != 0 || snap.QuotaScope != session.BalanceScopeAPIKey || snap.QuotaID != "" || snap.ConfirmedAccountRef != "" {
			t.Errorf("%s: windows %v, scope %q, quota id %q, account %q; the caller names the key", c.name, snap.Windows, snap.QuotaScope, snap.QuotaID, snap.ConfirmedAccountRef)
		}
	}
}

func TestRedact_DropsEverythingIdentifying(t *testing.T) {
	out, err := RedactKeyResponse([]byte(documentedKey))
	if err != nil {
		t.Fatal(err)
	}
	requireNothingIdentifying(t, "the redacted response", string(out))
	before, _ := ParseKey([]byte(documentedKey))
	after, err := ParseKey(out)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Errorf("the redacted response parses to %+v (%v), want %+v", after, err, before)
	}

	// A string under an allowed name is dropped, and so is an undocumented
	// scope.
	const marker = "RESPONSE-CONTENT"
	out, err = RedactKeyResponse([]byte(`{"data":{"limit":"` + marker + `","usage":{"x":"` + marker + `"},"is_management_key":["` + marker + `"],"effective_budget":{"scope":"` + marker + `","remaining_usd":1}},"error":"` + marker + `"}`))
	if err != nil || strings.Contains(string(out), marker) {
		t.Errorf("redacted: %s, %v", out, err)
	}
	out, err = RedactCreditsResponse([]byte(`{"data":{"total_credits":1,"total_usage":"` + marker + `","email":"` + marker + `"}}`))
	if err != nil || strings.Contains(string(out), marker) || !strings.Contains(string(out), "total_credits") {
		t.Errorf("redacted: %s, %v", out, err)
	}
}

// `of provider verify` checks a fixture's top-level fields, which here is
// "data" alone, so the nested ones are checked here: every committed fixture
// is what its Redact function writes.
func TestFixtures_AreRedacted(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "replaydata", "providers", "openrouter", "fixtures", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures found: %v", err)
	}
	for _, path := range paths {
		name := filepath.Base(path)
		redact := RedactCreditsResponse
		if strings.HasPrefix(name, "key-") {
			redact = RedactKeyResponse
		}
		body := fixture(t, name)
		out, err := redact(body)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !bytes.Equal(bytes.TrimSpace(body), out) {
			t.Errorf("%s is not its own redaction:\n%s", name, out)
		}
	}
	documented, err := RedactKeyResponse([]byte(documentedKey))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(fixture(t, "key-response.documented.json")), documented) {
		t.Errorf("key-response.documented.json is not the documented example, redacted:\n%s", documented)
	}
}
