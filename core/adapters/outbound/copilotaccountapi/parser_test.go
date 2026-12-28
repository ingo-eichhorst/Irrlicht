package copilotaccountapi

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

const (
	liveProbe   = "testdata/live_probe_2026-12-25_copilot_free.json"
	fixturesDir = "../../../../replaydata/providers/github-copilot/fixtures"
	freeFixture = "user-copilot-free.redacted.json"
	proFixture  = "user-copilot-pro.typed.json"
)

// probedAt is the time in the recorded answer.
var probedAt = time.Date(2026, 12, 25, 11, 38, 0, 0, time.UTC)

const newYear2027 = 1798761600 // 2027-01-01T00:00:00Z

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	return readFile(t, filepath.Join(fixturesDir, name))
}

// with is a fixture after edit changed it: a dotted path and its new JSON
// value, or "-" to remove the field.
func with(t *testing.T, name string, edits map[string]string) []byte {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(fixture(t, name), &body); err != nil {
		t.Fatal(err)
	}
	for path, value := range edits {
		at := body
		keys := strings.Split(path, ".")
		for _, k := range keys[:len(keys)-1] {
			next, ok := at[k].(map[string]any)
			if !ok {
				t.Fatalf("%s has no %s", name, path)
			}
			at = next
		}
		last := keys[len(keys)-1]
		if value == "-" {
			if _, ok := at[last]; !ok {
				t.Fatalf("%s has no %s to remove", name, path)
			}
			delete(at, last)
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			t.Fatal(err)
		}
		at[last] = v
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func build(t *testing.T, body []byte) session.RateLimitSnapshot {
	t.Helper()
	snap, err := BuildSnapshot(body, probedAt)
	if err != nil {
		t.Fatalf("BuildSnapshot: %v", err)
	}
	if len(snap.Windows) != 1 {
		t.Fatalf("%d windows, want 1", len(snap.Windows))
	}
	return snap
}

// TestBuildSnapshot_TheRecordedFreeAnswer: the plan is Copilot Free although
// copilot_plan says "individual", its allowance is the chat bucket's, and the
// reset is the account's, because the bucket's own is 0.
func TestBuildSnapshot_TheRecordedFreeAnswer(t *testing.T) {
	snap := build(t, fixture(t, freeFixture))
	want := session.RateLimitWindow{UsedPercent: 0, WindowMinutes: 31 * 24 * 60, ResetsAt: newYear2027,
		Measure: session.MeasureAICredits, LimitKind: session.LimitKindAllowance}
	if snap.Windows[0] != want {
		t.Errorf("window = %+v, want %+v", snap.Windows[0], want)
	}
	if snap.Provider != "github-copilot" || snap.Product != "Copilot Free" {
		t.Errorf("provider %q, product %q, want github-copilot and Copilot Free: access_type_sku names the plan, copilot_plan alone does not", snap.Provider, snap.Product)
	}
	if snap.AttributionEvidence != "user-asserted" || snap.AttributionQuality != session.AttributionQualityConfirmed || snap.ObservationSource != "account_api" {
		t.Errorf("attribution = %q, %q, %q", snap.AttributionEvidence, snap.AttributionQuality, snap.ObservationSource)
	}
	if snap.PlanType != "" || snap.ConfirmedAccountRef != "" || snap.Credits != nil || snap.QuotaScope != "" || snap.QuotaID != "" {
		t.Errorf("the reading claims something the answer does not say: %+v", snap)
	}
	if snap.SampledAt != probedAt.Unix() || snap.LastSuccessAt != probedAt.Unix() || snap.LastAttemptAt != probedAt.Unix() {
		t.Errorf("times = %d, %d, %d, want the fetch time", snap.SampledAt, snap.LastSuccessAt, snap.LastAttemptAt)
	}
}

// TestPlanTable: the product and the bucket it reads, for every pair of the
// closed table. In each body only that bucket holds an allowance, so a plan
// read from the other one shows nothing.
func TestPlanTable(t *testing.T) {
	cases := []struct{ sku, plan, product, bucket string }{
		{"free_limited_copilot", "individual", "Copilot Free", "chat"},
		{"free_educational_quota", "individual", "Copilot Student", "premium_interactions"},
		{"free_educational_quota", "individual_edu", "Copilot Student", "premium_interactions"},
		{"monthly_subscriber_quota", "individual", "Copilot Pro", "premium_interactions"},
		{"plus_monthly_subscriber_quota", "individual_pro", "Copilot Pro+", "premium_interactions"},
		{"max_monthly_subscriber_quota", "individual_max", "Copilot Max", "premium_interactions"},
	}
	pairs := 0
	for _, p := range plans {
		pairs += len(p.copilotPlans)
	}
	if pairs != len(cases) {
		t.Errorf("the plan table has %d pairs and this test %d", pairs, len(cases))
	}
	for _, c := range cases {
		edits := map[string]string{
			"access_type_sku": `"` + c.sku + `"`, "copilot_plan": `"` + c.plan + `"`,
			"quota_snapshots.chat":                 `{"entitlement":0,"quota_remaining":0,"unlimited":false}`,
			"quota_snapshots.premium_interactions": `{"entitlement":0,"quota_remaining":0,"unlimited":false}`,
		}
		edits["quota_snapshots."+c.bucket] = `{"entitlement":400,"quota_remaining":300,"unlimited":false}`
		snap, err := BuildSnapshot(with(t, freeFixture, edits), probedAt)
		if err != nil {
			t.Errorf("%s + %s: %v, want %s from the %s bucket", c.sku, c.plan, err, c.product, c.bucket)
			continue
		}
		if snap.Product != c.product || snap.Windows[0].UsedPercent != 25 {
			t.Errorf("%s + %s: %q at %v %%, want %q at 25 %%", c.sku, c.plan, snap.Product, snap.Windows[0].UsedPercent, c.product)
		}
	}
}

// TestBuildSnapshot_RefusesAPlanItDoesNotKnow: neither half of the pair is
// enough, and a tier word is never a plan.
func TestBuildSnapshot_RefusesAPlanItDoesNotKnow(t *testing.T) {
	for _, c := range []struct{ sku, plan string }{
		{"yearly_subscriber_quota", "individual"},
		{"free_trial", "individual"},
		{"", "individual"},
		{"", "pro"},
		{"pro", "pro"},
		{"free_limited_copilot", ""},
		{"free_limited_copilot", "individual_pro"},
		{"monthly_subscriber_quota", "individual_pro"},
		{"monthly_subscriber_quota", "pro"},
	} {
		_, err := BuildSnapshot(with(t, proFixture, map[string]string{
			"access_type_sku": `"` + c.sku + `"`, "copilot_plan": `"` + c.plan + `"`}), probedAt)
		if !errors.Is(err, ErrUnknownPlan) {
			t.Errorf("sku %q with copilot_plan %q: err = %v, want the body refused as an unknown plan", c.sku, c.plan, err)
			continue
		}
		if c.sku != "" && !strings.Contains(err.Error(), c.sku) {
			t.Errorf("the refusal does not name the sku, so nobody can report it: %v", err)
		}
	}
}

// TestBuildSnapshot_RefusesAPlanSomebodyElsePaysFor: whether an organization's
// quota may be shown is undecided (#2011 §9.2).
func TestBuildSnapshot_RefusesAPlanSomebodyElsePaysFor(t *testing.T) {
	owner := `{"universal_key":"k","account_type":"organization"}`
	for name, edits := range map[string]map[string]string{
		"business":                             {"copilot_plan": `"business"`, "access_type_sku": `"copilot_for_business_seat_quota"`},
		"enterprise":                           {"copilot_plan": `"enterprise"`, "access_type_sku": `"copilot_enterprise_seat_quota"`},
		"a business plan on an individual sku": {"copilot_plan": `"business"`},
		"a named payer on an individual plan":  {"billable_owner": owner},
		"a payer that is the user, as far as a type can say": {"billable_owner": `{"universal_key":"k","account_type":"user"}`},
		"a payer that says nothing":                          {"billable_owner": `{}`},
	} {
		for _, f := range []string{freeFixture, proFixture} {
			if _, err := BuildSnapshot(with(t, f, edits), probedAt); !errors.Is(err, ErrNotTheUsersPlan) {
				t.Errorf("%s (%s): err = %v, want it refused as somebody else's plan", name, f, err)
			}
		}
	}
	for _, f := range []string{freeFixture, proFixture} {
		if _, err := BuildSnapshot(with(t, f, map[string]string{"billable_owner": "null"}), probedAt); err != nil {
			t.Errorf("%s with billable_owner null: %v, want it read like an absent one", f, err)
		}
	}
}

// TestBuildSnapshot_UnitComesFromTheBillingFlagAlone: every published window
// names its unit, and the bucket's name never decides it.
func TestBuildSnapshot_UnitComesFromTheBillingFlagAlone(t *testing.T) {
	const flag, own = "token_based_billing", "quota_snapshots.premium_interactions.token_based_billing"
	cases := []struct {
		name  string
		edits map[string]string
		want  string
	}{
		{"premium_interactions counting AI credits", nil, "ai_credits"},
		{"premium_interactions counting premium requests", map[string]string{flag: "false", own: "false"}, "premium_requests"},
		{"only the bucket says", map[string]string{flag: "-"}, "ai_credits"},
		{"only the account says", map[string]string{own: "-"}, "ai_credits"},
		{"only the account says, premium requests", map[string]string{own: "-", flag: "false"}, "premium_requests"},
		{"nobody says", map[string]string{flag: "-", own: "-"}, ""},
		{"the two disagree", map[string]string{flag: "false"}, ""},
	}
	for _, c := range cases {
		snap, err := BuildSnapshot(with(t, proFixture, c.edits), probedAt)
		got := ""
		if err == nil {
			got = snap.Windows[0].Measure
			if got == "" {
				t.Errorf("%s: a window without a unit was published", c.name)
			}
		} else if !errors.Is(err, ErrNoWindow) {
			t.Errorf("%s: err = %v, want no window", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: unit = %q, want %q", c.name, got, c.want)
		}
	}
	free := build(t, with(t, freeFixture, map[string]string{flag: "false", "quota_snapshots.chat.token_based_billing": "false"}))
	if free.Windows[0].Measure != "premium_requests" {
		t.Errorf("the chat bucket counting premium requests: unit = %q", free.Windows[0].Measure)
	}
}

// TestBuildSnapshot_ResetFallsBackAndZeroIsMissing: 0 is not 1970, and a window
// with no reset is not published.
func TestBuildSnapshot_ResetFallsBackAndZeroIsMissing(t *testing.T) {
	const own = "quota_snapshots.premium_interactions.quota_reset_at"
	const utc, date = "quota_reset_date_utc", "quota_reset_date"
	cases := []struct {
		name  string
		edits map[string]string
		want  int64 // 0: no window
	}{
		{"the bucket's own time wins", map[string]string{own: "1801440000"}, 1801440000},
		{"a bucket time of 0 falls back to the UTC time", map[string]string{own: "0", utc: `"2027-02-01T00:00:00.000Z"`}, 1801440000},
		{"no bucket time", map[string]string{own: "-"}, newYear2027},
		{"a time in another zone", map[string]string{own: "-", utc: `"2027-01-01T01:00:00+01:00"`}, newYear2027},
		{"then to the date", map[string]string{own: "0", utc: "-"}, newYear2027},
		{"no reset at all", map[string]string{own: "0", utc: "-", date: "-"}, 0},
		{"null resets", map[string]string{own: "null", utc: "null", date: "null"}, 0},
		{"a reset that has passed", map[string]string{own: "1764547200"}, 0},
	}
	for _, c := range cases {
		snap, err := BuildSnapshot(with(t, proFixture, c.edits), probedAt)
		if c.want == 0 {
			if !errors.Is(err, ErrNoWindow) {
				t.Errorf("%s: err = %v, want no window; windows %+v", c.name, err, snap.Windows)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := snap.Windows[0].ResetsAt; got != c.want {
			t.Errorf("%s: resets at %d, want %d", c.name, got, c.want)
		}
	}
	feb := build(t, with(t, proFixture, map[string]string{own: "1803859200"})) // 2027-03-01
	if got, want := feb.Windows[0].WindowMinutes, 28*24*60; got != want {
		t.Errorf("a window that ends on 1 March is %d minutes, want February's %d", got, want)
	}
	for _, bad := range []map[string]string{{own: "0", utc: `"soon"`}, {own: "0", utc: "-", date: `"01/01/2027"`}} {
		if _, err := BuildSnapshot(with(t, proFixture, bad), probedAt); !errors.Is(err, ErrUnreadable) {
			t.Errorf("reset %v: err = %v, want the body refused", bad, err)
		}
	}
}

// TestBuildSnapshot_UsedIsEntitlementLessRemaining, in every form the figures
// are typed or were seen in.
func TestBuildSnapshot_UsedIsEntitlementLessRemaining(t *testing.T) {
	const bucket = "quota_snapshots.premium_interactions."
	cases := []struct {
		name  string
		edits map[string]string
		want  float64 // -1: no window
	}{
		{"an entitlement as a string", nil, 25},
		{"an entitlement as a number", map[string]string{bucket + "entitlement": "1000"}, 25},
		{"fractions", map[string]string{bucket + "entitlement": "200", bucket + "quota_remaining": "199.5"}, 0.25},
		{"nothing used", map[string]string{bucket + "quota_remaining": "1000"}, 0},
		{"nothing left", map[string]string{bucket + "quota_remaining": "0"}, 100},
		{"used beyond the plan", map[string]string{bucket + "quota_remaining": "-50"}, 100},
		{"more left than there was", map[string]string{bucket + "quota_remaining": "1001"}, -1},
		{"an unlimited bucket", map[string]string{bucket + "unlimited": "true"}, -1},
		{"a bucket that does not say whether it is unlimited", map[string]string{bucket + "unlimited": "-"}, -1},
		{"an empty bucket", map[string]string{bucket + "entitlement": "0", bucket + "quota_remaining": "0"}, -1},
		{"no entitlement", map[string]string{bucket + "entitlement": "-"}, -1},
		{"no remaining figure", map[string]string{bucket + "quota_remaining": "-"}, -1},
		{"no such bucket", map[string]string{"quota_snapshots.premium_interactions": "-"}, -1},
		{"no buckets", map[string]string{"quota_snapshots": "-"}, -1},
	}
	for _, c := range cases {
		snap, err := BuildSnapshot(with(t, proFixture, c.edits), probedAt)
		if c.want < 0 {
			if !errors.Is(err, ErrNoWindow) {
				t.Errorf("%s: err = %v, want no window; windows %+v", c.name, err, snap.Windows)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := snap.Windows[0].UsedPercent; got != c.want {
			t.Errorf("%s: used %v %%, want %v %%", c.name, got, c.want)
		}
	}
	for _, bad := range []string{`"many"`, `"NaN"`, `""`, `true`, `{}`} {
		if _, err := BuildSnapshot(with(t, proFixture, map[string]string{bucket + "entitlement": bad}), probedAt); !errors.Is(err, ErrUnreadable) {
			t.Errorf("entitlement %s: err = %v, want the body refused", bad, err)
		}
	}
	for _, bad := range []string{"", "[]", "null", "<html>", `{"message":"Not Found"}`} {
		if snap, err := BuildSnapshot([]byte(bad), probedAt); err == nil {
			t.Errorf("body %q was read as %+v", bad, snap)
		}
	}
}

// personal are the fields the published types name that must never reach a
// fixture, a snapshot or a log.
const personal = `"login":"octocat","analytics_tracking_id":"track-1","organization_login_list":["acme"],` +
	`"organization_list":[{"id":7,"login":"acme","name":"Acme Inc"}],"enterprise_list":[{"id":9}],"endpoints":{"api":"https://x.example"},` +
	`"billable_owner":{"universal_key":"payer-key","account_type":"organization"},"assigned_date":"2020-02-02"`

// TestRedactUser_KeepsTheAllowlistOnly: what a fixture may hold is what the
// parser reads, and an answer read through it says the same as before.
func TestRedactUser_KeepsTheAllowlistOnly(t *testing.T) {
	raw := strings.Replace(string(fixture(t, freeFixture)), "{", "{"+personal+",", 1)
	got, err := RedactUser([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, dropped := range []string{"octocat", "track-1", "acme", "Acme", "x.example", "payer-key", "organization", "2020", "login"} {
		if strings.Contains(string(got), dropped) {
			t.Errorf("%q survived the redaction: %s", dropped, got)
		}
	}
	if _, err := BuildSnapshot(got, probedAt); !errors.Is(err, ErrNotTheUsersPlan) {
		t.Errorf("err = %v: the redacted answer lost that somebody else pays", err)
	}
	if _, err := RedactUser([]byte("<html>")); !errors.Is(err, ErrUnreadable) {
		t.Errorf("err = %v, want an unreadable body refused", err)
	}
}

// entitlementsAsNumbers turns the entitlements an answer types as strings into
// the numbers they spell.
func entitlementsAsNumbers(t *testing.T, answer any) {
	t.Helper()
	for _, b := range []string{"chat", "premium_interactions"} {
		bucket := answer.(map[string]any)["quota_snapshots"].(map[string]any)[b].(map[string]any)
		var n float64
		if json.Unmarshal([]byte(bucket["entitlement"].(string)), &n) != nil {
			t.Fatal("the typed entitlement is not a number")
		}
		bucket["entitlement"] = n
	}
}

// TestFixtures_SayWhatTheProbePrinted: the Free fixture is the redacted form of
// the recorded answer, so neither can change alone, and no fixture holds a
// field the redaction drops.
func TestFixtures_SayWhatTheProbePrinted(t *testing.T) {
	var probe struct {
		Gaps    []string        `json:"gaps"`
		Printed json.RawMessage `json:"printed"`
	}
	if err := json.Unmarshal(readFile(t, liveProbe), &probe); err != nil {
		t.Fatal(err)
	}
	if len(probe.Gaps) == 0 || len(probe.Printed) == 0 {
		t.Fatal("the probe record lost its gaps or its answer")
	}
	for name, raw := range map[string][]byte{freeFixture: probe.Printed, proFixture: fixture(t, proFixture)} {
		redacted, err := RedactUser(raw)
		if err != nil {
			t.Fatal(err)
		}
		var want, got any
		if json.Unmarshal(redacted, &want) != nil || json.Unmarshal(fixture(t, name), &got) != nil {
			t.Fatal("a fixture is not JSON")
		}
		if name == proFixture { // typed as a string, redacted to a number
			entitlementsAsNumbers(t, got)
		}
		w, _ := json.Marshal(want)
		g, _ := json.Marshal(got)
		if string(w) != string(g) {
			t.Errorf("%s:\n%s\nwant the redacted answer:\n%s", name, g, w)
		}
	}
}
