package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/domain/session"
)

// notPlans stands for the handler of the other charts.
func notPlans(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "another chart") }

func getPlans(t *testing.T, log *filesystem.QuotaLog, logger *capturingLogger, query string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	historyPlans(log, logger, notPlans)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/history?"+query, nil))
	return rec
}

// openPlansLog is a log that began 30 days ago, with one reading that is two
// hours old.
func openPlansLog(t *testing.T) (log *filesystem.QuotaLog, dir string, now time.Time) {
	t.Helper()
	dir, now = t.TempDir(), time.Now()
	log, err := filesystem.OpenQuotaLog(dir, costRetentionDays, now.AddDate(0, 0, -30))
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Record(&session.RateLimitSnapshot{
		SampledAt: now.Unix() - 2*3600, Provider: session.ProviderAnthropic, ConfirmedAccountRef: "a", Product: "claude_max",
		AttributionQuality: session.AttributionQualityConfirmed,
		Windows:            []session.RateLimitWindow{{UsedPercent: 41, WindowMinutes: 10080, ResetsAt: now.Unix() + 3600}},
	}); err != nil {
		t.Fatal(err)
	}
	return log, dir, now
}

func TestHistoryPlans_Answer(t *testing.T) {
	log, _, now := openPlansLog(t)
	// Group, scope, filters and the cost basis mean nothing to this chart.
	query := fmt.Sprintf("chart=plans&start=%d&end=%d&group=token_type&scope=project:x&provider=openai&cost_basis=x",
		now.Unix()-24*3600, now.Unix())
	rec := getPlans(t, log, &capturingLogger{}, query)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var got any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"chart":"plans","end":%d,"range":"custom","recording_since":%d,"start":%d,"subscriptions":[`+
		`{"account_ref":"a","days_without_reading":0,"finished_windows":0,"first_reading":%d,"full_windows":0,"gaps":[],`+
		`"last_reading":%d,"product":"claude_max","provider":"anthropic","window_minutes":10080,`+
		`"windows":[{"end":%d,"last_reading":%d,"running":true,"start":%d,"used_percent":41}]}]}`,
		now.Unix(), now.AddDate(0, 0, -30).Unix(), now.Unix()-24*3600, now.Unix()-2*3600,
		now.Unix()-2*3600, now.Unix()+3600, now.Unix()-2*3600, now.Unix()+3600-7*24*3600)
	if b, _ := json.Marshal(got); string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestHistoryPlans_OnlyItsOwnChart(t *testing.T) {
	log, _, _ := openPlansLog(t)
	for _, query := range []string{"", "chart=cost", "chart=Plans", "range=day"} {
		if got := getPlans(t, log, &capturingLogger{}, query).Body.String(); got != "another chart" {
			t.Errorf("%q was answered with %s", query, got)
		}
	}
	if rec := getPlans(t, log, &capturingLogger{}, "chart=plans&range=decade"); rec.Code != http.StatusBadRequest {
		t.Errorf("an unknown range gave %d, want 400", rec.Code)
	}
}

// The readings carry no labels, so an answer to ?ref= would look filtered and
// not be (#2373).
func TestHistoryPlans_RefusesALabelFilter(t *testing.T) {
	log, _, _ := openPlansLog(t)
	if rec := getPlans(t, log, &capturingLogger{}, "chart=plans&range=day&ref=owner_agent:builder"); rec.Code != http.StatusBadRequest {
		t.Errorf("status %d, want 400: %s", rec.Code, rec.Body)
	}
}

// Without a log the answer says that nothing is recorded. It must not look like
// a log without readings.
func TestHistoryPlans_WithoutALog(t *testing.T) {
	rec := getPlans(t, nil, &capturingLogger{}, "chart=plans&start=10&end=20")
	want := `{"range":"custom","chart":"plans","start":10,"end":20,"recording_since":0,"subscriptions":[]}` + "\n"
	if got := rec.Body.String(); rec.Code != http.StatusOK || got != want {
		t.Errorf("got %d %s, want %s", rec.Code, got, want)
	}
}

func TestHistoryPlans_AnUnreadableLogIsAnError(t *testing.T) {
	log, dir, _ := openPlansLog(t)
	if err := os.WriteFile(filepath.Join(dir, "other.jsonl"), nil, 0); err != nil {
		t.Fatal(err)
	}
	logger := &capturingLogger{}
	if rec := getPlans(t, log, logger, "chart=plans"); rec.Code != http.StatusInternalServerError {
		t.Errorf("got %d %s, want 500", rec.Code, rec.Body)
	}
	requireOneError(t, logger, "read quota log: ")
}
