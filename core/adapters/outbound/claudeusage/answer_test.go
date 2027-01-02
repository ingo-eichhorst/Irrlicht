package claudeusage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

const fixtures = "../../../../replaydata/providers/anthropic/fixtures"

// sampled is when the recorded answer came.
var sampled = time.Date(2027, 1, 2, 16, 5, 0, 0, time.UTC)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(fixtures, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestKeep_TheRecordedAnswer: what Claude Code 2.1.358 said on 2027-01-02, cut down to
// kinds, names, shares and resets. Only the limit for a single model is kept.
func TestKeep_TheRecordedAnswer(t *testing.T) {
	body, err := Keep(fixture(t, "model-limits.redacted.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"limits":[{"name":"Fable","percent":0,"resets_at":"2027-01-09T07:00:00+00:00"}]}`; string(body) != want {
		t.Errorf("kept %s, want %s", body, want)
	}
	got, err := Limits(body, sampled)
	want := []session.ModelLimit{{Name: "Fable", UsedPercent: 0, WindowMinutes: 10080,
		ResetsAt: time.Date(2027, 1, 9, 7, 0, 0, 0, time.UTC).Unix(), SampledAt: sampled.Unix()}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("limits = %+v, %v, want %+v", got, err, want)
	}
}

// row is a good row for a model's weekly limit, with the changes in edit made to it.
func row(t *testing.T, edit map[string]any) string {
	t.Helper()
	r := map[string]any{"kind": "weekly_scoped", "percent": 40, "resets_at": "2027-01-09T07:00:00Z",
		"scope": map[string]any{"model": map[string]any{"id": nil, "display_name": "Fable"}, "surface": nil}}
	for k, v := range edit {
		if r[k] = v; v == "absent" {
			delete(r, k)
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func model(name any) map[string]any {
	return map[string]any{"model": map[string]any{"display_name": name}}
}

// TestKeep_ARowIsWholeOrNotKept: nothing that is missing is filled in, and a row that
// is not understood does not take a good one with it, and is not forgotten either.
func TestKeep_ARowIsWholeOrNotKept(t *testing.T) {
	for name, c := range map[string]struct {
		edit     map[string]any
		forModel bool // a limit for a model that is not understood, and not just another limit
	}{
		"a kind that is not known":      {map[string]any{"kind": "monthly_scoped"}, true},
		"no kind":                       {map[string]any{"kind": "absent"}, true},
		"no share":                      {map[string]any{"percent": "absent"}, true},
		"a share that is null":          {map[string]any{"percent": nil}, true},
		"a share in words":              {map[string]any{"percent": "40"}, true},
		"a share over 100":              {map[string]any{"percent": 101}, true},
		"a share under 0":               {map[string]any{"percent": -1}, true},
		"no reset":                      {map[string]any{"resets_at": "absent"}, true},
		"a reset that is null":          {map[string]any{"resets_at": nil}, true},
		"a reset in words":              {map[string]any{"resets_at": "Saturday"}, true},
		"a reset as a number":           {map[string]any{"resets_at": 1799478000}, true},
		"a model without a name":        {map[string]any{"scope": model(nil)}, true},
		"a model with an empty name":    {map[string]any{"scope": model(" ")}, true},
		"a name that is a number":       {map[string]any{"scope": model(5)}, true},
		"the plan's weekly limit":       {map[string]any{"kind": "weekly_all", "scope": nil}, false},
		"the plan's 5-hour limit":       {map[string]any{"kind": "session", "scope": "absent"}, false},
		"a limit for a surface":         {map[string]any{"scope": map[string]any{"surface": "x"}}, false},
		"a limit for a model that null": {map[string]any{"scope": map[string]any{"model": nil}}, false},
	} {
		bad := row(t, c.edit)
		body, err := Keep([]byte(`{"rate_limits_available":true,"rate_limits":{"limits":[` + bad + `]}}`))
		switch {
		case c.forModel && !errors.Is(err, ErrNotUnderstood):
			t.Errorf("%s: kept %s, %v, want ErrNotUnderstood", name, body, err)
		case !c.forModel && (err != nil || string(body) != `{"limits":[]}`):
			t.Errorf("%s: kept %s, %v, want an empty list", name, body, err)
		}
		body, err = Keep([]byte(`{"rate_limits_available":true,"rate_limits":{"limits":[` + bad + `,` + row(t, nil) + `]}}`))
		want, wantErr := `{"limits":[{"name":"Fable","percent":40,"resets_at":"2027-01-09T07:00:00Z"}]}`, error(nil)
		if c.forModel {
			want, wantErr = strings.TrimSuffix(want, "}")+`,"not_understood":true}`, ErrNotUnderstood
		}
		if err != nil || string(body) != want {
			t.Errorf("%s, beside a good row: kept %s, %v, want %s", name, body, err, want)
		}
		if limits, err := Limits(body, sampled); !errors.Is(err, wantErr) || len(limits) != 1 || limits[0].UsedPercent != 40 {
			t.Errorf("%s, beside a good row: limits = %+v, %v, want the good one and %v", name, limits, err, wantErr)
		}
	}
}

// TestKeep_AnAnswerWithoutLimitsSaysWhy.
func TestKeep_AnAnswerWithoutLimitsSaysWhy(t *testing.T) {
	for answer, want := range map[string]error{
		`{"rate_limits_available":false,"rate_limits":null}`:             ErrNoPlan,
		`{"rate_limits_available":false}`:                                ErrNoPlan,
		`{"rate_limits_available":true,"rate_limits":null}`:              ErrNoLimits,
		`{"rate_limits_available":true,"rate_limits":{}}`:                ErrNoLimits,
		`{"rate_limits_available":true,"rate_limits":{"limits":null}}`:   ErrNoLimits,
		`{"rate_limits_available":true,"rate_limits":{"limits":"none"}}`: ErrUnreadable,
		`{"rate_limits":{"limits":[]}}`:                                  ErrUnreadable,
		`{"rate_limits_available":"yes","rate_limits":{"limits":[]}}`:    ErrUnreadable,
		`[]`:   ErrUnreadable,
		`null`: ErrUnreadable,
		``:     ErrUnreadable,
	} {
		if body, err := Keep([]byte(answer)); !errors.Is(err, want) || body != nil {
			t.Errorf("Keep(%s) = %s, %v, want %v", answer, body, err, want)
		}
	}
	if body, err := Keep([]byte(`{"rate_limits_available":true,"rate_limits":{"limits":[]}}`)); err != nil || string(body) != `{"limits":[]}` {
		t.Errorf("a plan without limits: %s, %v, want an empty list", body, err)
	}
}

// TestLimits_TwoModelsAndTheirResets.
func TestLimits_TwoModelsAndTheirResets(t *testing.T) {
	at := func(d time.Duration) string { return sampled.Add(d).Format(time.RFC3339) }
	body, err := json.Marshal(keptJSON{Limits: []keptLimit{
		{"Fable", 12.5, at(time.Second)}, {"Opus", 100, at(7 * 24 * time.Hour)},
		{"reset already", 5, at(0)}, {"two years", 5, at(2 * 365 * 24 * time.Hour)}, {"no time", 5, "soon"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Limits(body, sampled)
	want := []session.ModelLimit{
		{Name: "Fable", UsedPercent: 12.5, WindowMinutes: 10080, ResetsAt: sampled.Unix() + 1, SampledAt: sampled.Unix()},
		{Name: "Opus", UsedPercent: 100, WindowMinutes: 10080, ResetsAt: sampled.Unix() + 7*24*3600, SampledAt: sampled.Unix()},
	}
	if !errors.Is(err, ErrNotUnderstood) || !slices.Equal(got, want) {
		t.Errorf("limits = %+v, %v, want %+v and ErrNotUnderstood for the other three", got, err, want)
	}
	if got, err := Limits([]byte(`{"limits":[{"name":"Fable","percent":5,"resets_at":"`+at(0)+`"}]}`), sampled); !errors.Is(err, ErrNotUnderstood) {
		t.Errorf("limits = %+v, %v for one that was reset already, want ErrNotUnderstood", got, err)
	}
	if got, err := Limits([]byte(`{"limits":[]}`), sampled); got != nil || err != nil {
		t.Errorf("limits = %+v, %v for a plan that has none", got, err)
	}
	for _, body := range []string{"", "{}", `{"limits":null}`, strings.Repeat("[", 20)} {
		if got, err := Limits([]byte(body), sampled); !errors.Is(err, ErrUnreadable) {
			t.Errorf("Limits(%q) = %+v, %v, want ErrUnreadable", body, got, err)
		}
	}
}
