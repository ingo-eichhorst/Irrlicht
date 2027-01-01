package antigravityusage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

const fixturesDir = "../../../../replaydata/providers/google/fixtures"

// The times the two fixtures were answered at.
var (
	starterAt = time.Date(2027, 1, 1, 15, 14, 0, 0, time.UTC)
	paidAt    = time.Date(2026, 10, 6, 22, 8, 15, 0, time.UTC)
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(fixturesDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// reading is a window as the tests below compare it: how long it is, how much of
// it is used to a tenth of a percent, and when it ends.
type reading struct {
	minutes int
	used    float64
	reset   string
}

func readings(windows []session.RateLimitWindow) (got []reading) {
	for _, w := range windows {
		got = append(got, reading{w.WindowMinutes, math.Round(w.UsedPercent*10) / 10,
			time.Unix(w.ResetsAt, 0).UTC().Format(time.RFC3339)})
	}
	return got
}

// TestBuildSnapshot_ShowsThePoolsOwnWindows over the measured Starter answer and
// the typed one of a paid plan: a model gets the windows of its own pool and no
// other's.
func TestBuildSnapshot_ShowsThePoolsOwnWindows(t *testing.T) {
	for _, c := range []struct {
		name, file string
		at         time.Time
		pool       Pool
		want       []reading
	}{
		{"Starter, Gemini", "usage-starter.redacted.json", starterAt, PoolGemini,
			[]reading{{10080, 3, "2027-01-02T14:29:56Z"}}},
		{"Starter, Claude and GPT", "usage-starter.redacted.json", starterAt, PoolThirdParty, nil},
		{"paid, Gemini", "usage-paid.typed.json", paidAt, PoolGemini,
			[]reading{{10080, 0, "2026-10-08T11:42:20Z"}, {300, 0, "2026-10-07T03:08:15Z"}}},
		{"paid, Claude and GPT", "usage-paid.typed.json", paidAt, PoolThirdParty,
			[]reading{{10080, 0, "2026-10-13T22:08:15Z"}, {300, 0, "2026-10-07T03:08:15Z"}}},
		{"paid, an unknown model", "usage-paid.typed.json", paidAt, PoolNone, nil},
	} {
		snap, err := BuildSnapshot(fixture(t, c.file), c.pool, c.at)
		if got := readings(snap.Windows); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: windows = %v, want %v", c.name, got, c.want)
		}
		if (c.want == nil) != errors.Is(err, ErrNoWindow) {
			t.Errorf("%s: err = %v", c.name, err)
		}
	}
}

// TestBuildSnapshot_SaysWhereTheReadingComesFrom: every stamp, and nothing where
// the answer says nothing. The pool is named twice: for the reader in the product,
// and as the quota id, which keeps the two pools in two chips.
func TestBuildSnapshot_SaysWhereTheReadingComesFrom(t *testing.T) {
	for pool, product := range map[Pool]string{
		PoolGemini: "Antigravity (Gemini)", PoolThirdParty: "Antigravity (Claude and GPT)",
	} {
		snap, err := BuildSnapshot(fixture(t, "usage-paid.typed.json"), pool, paidAt)
		if err != nil {
			t.Fatal(err)
		}
		if kind := snap.Windows[0].LimitKind; kind != session.LimitKindAllowance {
			t.Errorf("limit kind = %q", kind)
		}
		snap.Windows = nil
		at := paidAt.Unix()
		want := session.RateLimitSnapshot{
			Provider: "google", Product: product, QuotaScope: "model_group", QuotaID: string(pool),
			SampledAt: at, LastSuccessAt: at, LastAttemptAt: at,
			AttributionEvidence: "user-asserted", AttributionQuality: "confirmed", ObservationSource: "agent_cli",
		}
		if got := fmt.Sprintf("%+v", snap); got != fmt.Sprintf("%+v", want) {
			t.Errorf("snapshot = %s, want %+v", got, want)
		}
	}
}

// TestBuildSnapshot_LeavesOutWhatItCannotShow: one bad bucket beside a good one
// costs that bucket, and a bad one alone costs the reading.
func TestBuildSnapshot_LeavesOutWhatItCannotShow(t *testing.T) {
	const good = `{"id":"gemini-5h","remaining_fraction":0.25,"reset_time":"2027-01-01T18:00:00Z"}`
	answer := func(buckets string) []byte {
		return []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[` + buckets + `]}]}}}`)
	}
	for name, bad := range map[string]string{
		"an unknown bucket":        `{"id":"gemini-monthly","remaining_fraction":0.5,"reset_time":"2027-01-02T00:00:00Z"}`,
		"no id":                    `{"remaining_fraction":0.5,"reset_time":"2027-01-02T00:00:00Z"}`,
		"no fraction":              `{"id":"gemini-weekly","reset_time":"2027-01-02T00:00:00Z"}`,
		"a fraction above 1":       `{"id":"gemini-weekly","remaining_fraction":1.01,"reset_time":"2027-01-02T00:00:00Z"}`,
		"a fraction below 0":       `{"id":"gemini-weekly","remaining_fraction":-0.01,"reset_time":"2027-01-02T00:00:00Z"}`,
		"no reset":                 `{"id":"gemini-weekly","remaining_fraction":0.5}`,
		"a reset that is no time":  `{"id":"gemini-weekly","remaining_fraction":0.5,"reset_time":"tomorrow"}`,
		"a past reset":             `{"id":"gemini-weekly","remaining_fraction":0.5,"reset_time":"2027-01-01T15:13:59Z"}`,
		"a reset at the same time": `{"id":"gemini-weekly","remaining_fraction":0.5,"reset_time":"2027-01-01T15:14:00Z"}`,
		"a reset in ten years":     `{"id":"gemini-weekly","remaining_fraction":0.5,"reset_time":"2037-01-01T00:00:00Z"}`,
	} {
		snap, err := BuildSnapshot(answer(bad+","+good), PoolGemini, starterAt)
		if got := fmt.Sprint(readings(snap.Windows)); err != nil || got != "[{300 75 2027-01-01T18:00:00Z}]" {
			t.Errorf("%s beside a good bucket: %s, %v", name, got, err)
		}
		if _, err := BuildSnapshot(answer(bad), PoolGemini, starterAt); !errors.Is(err, ErrNoWindow) {
			t.Errorf("%s alone: err = %v, want %v", name, err, ErrNoWindow)
		}
	}
	used, err := BuildSnapshot(answer(`{"id":"gemini-5h","remaining_fraction":0,"reset_time":"2027-01-01T18:00:00Z"}`), PoolGemini, starterAt)
	if err != nil || used.Windows[0].UsedPercent != 100 {
		t.Errorf("a limit that is used up gives %+v, %v", used.Windows, err)
	}
}

// TestRedact_KeepsOnlyWhatTheParserReads over an answer with every field the
// measured one has, and a few more that must not get through.
func TestRedact_KeepsOnlyWhatTheParserReads(t *testing.T) {
	raw := []byte(`{"conversation_id":"c1","status":"SUCCESS","response":"Gemini Models 97%","email":"someone@example.com",
		"duration_seconds":0,"num_turns":0,"usage":{"total_tokens":0},
		"command":{"name":"usage","account":"someone","data":{"description":"Within each group","groups":[
			{"name":"Gemini Models","description":"Models within this group","buckets":[
				{"id":"gemini-weekly","name":"Weekly Limit Remaining","description":"You have used some","window":"weekly",
				 "remaining_fraction":0.9701984,"reset_time":"2027-01-02T14:29:56Z"}]}]}}}`)
	got, err := Redact(raw)
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := json.Compact(&want, fixture(t, "usage-starter.redacted.json")); err != nil {
		t.Fatal(err)
	}
	if string(got) != want.String() {
		t.Errorf("Redact = %s, want %s", got, want.String())
	}
}

func TestRedact_RefusesAnythingButASuccessfulUsageAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		want error
	}{
		"nothing":                  {"", ErrUnreadable},
		"the help of an older agy": {"Usage: agy [flags]\n", ErrUnreadable},
		"half an object":           {`{"status":"SUCCESS"`, ErrUnreadable},
		"a list":                   {`[]`, ErrUnreadable},
		"a fraction that is text":  {`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"remaining_fraction":"1"}]}]}}}`, ErrUnreadable},
		"a failure":                {`{"status":"ERROR","command":{"name":"usage"}}`, ErrNoSuccess},
		"another command":          {`{"status":"SUCCESS","command":{"name":"models"}}`, ErrNoSuccess},
		"no status":                {`{}`, ErrNoSuccess},
		"null":                     {`null`, ErrNoSuccess},
	} {
		if got, err := Redact([]byte(c.out)); !errors.Is(err, c.want) || got != nil {
			t.Errorf("%s: Redact = %s, %v, want %v", name, got, err, c.want)
		}
	}
}

func TestPoolOf(t *testing.T) {
	for model, want := range map[string]Pool{
		"gemini-3.5-flash-lite": PoolGemini,
		"gemini-4-helium":       PoolGemini,
		"claude-opus-5-5":       PoolThirdParty,
		"gpt-oss-120b":          PoolThirdParty,
		"Gemini 3.5 Flash":      PoolNone,
		"GPT-OSS 120B":          PoolNone,
		"gemini":                PoolNone,
		"o3":                    PoolNone,
		"":                      PoolNone,
	} {
		if got := PoolOf(model); got != want {
			t.Errorf("PoolOf(%q) = %q, want %q", model, got, want)
		}
	}
}
