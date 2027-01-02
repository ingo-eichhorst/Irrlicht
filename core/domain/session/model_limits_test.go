package session

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestModelLimit_IsFor(t *testing.T) {
	for _, c := range []struct {
		name, model string
		want        bool
	}{
		{"Fable", "claude-fable-5-2", true},
		{"Fable", "claude-fable-5-2[1m]", true},
		{"Fable", "us.anthropic.claude-fable-5-2-20261104-v1:0", true},
		{"fable", "CLAUDE-FABLE-5-2", true},
		{"Claude Fable", "claude-fable-5-2", true},
		{"Fable 5", "claude-fable-5-2", true},
		{"Fable 5.2", "claude-fable-5-2", true},
		{"Opus 5.6", "claude-opus-5-6", true},

		{"Fable", "claude-opus-5-6", false},
		{"Opus 5.5", "claude-opus-5-6", false},
		{"Fable 2", "claude-fable-5-2", false}, // not in one piece
		{"Opus and Fable", "claude-fable-5-2", false},
		{"Fab", "claude-fable-5-2", false},
		{"able", "claude-fable-5-2", false},
		{"Claude", "claude-fable-5-2", false}, // every id has it
		{"5", "claude-fable-5-2", false},
		{"All models", "claude-fable-5-2", false},
		{"", "claude-fable-5-2", false},
		{"…", "claude-fable-5-2", false},
		{"Fable", "", false},
		{"Fable", "unknown", false},
	} {
		if got := (ModelLimit{Name: c.name}).IsFor(c.model); got != c.want {
			t.Errorf("a limit for %q is for %q: %v, want %v", c.name, c.model, got, c.want)
		}
	}
}

func TestModelLimitsOf(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	good := ModelLimit{Name: "Fable", UsedPercent: 0, WindowMinutes: 10080, ResetsAt: now.Unix() + 1, SampledAt: now.Add(-ModelLimitMaxAge).Unix() + 1}
	reset, old, other := good, good, good
	reset.ResetsAt = now.Unix()
	old.SampledAt--
	other.Name = "Opus"
	got := ModelLimitsOf([]ModelLimit{reset, good, other, old}, "claude-fable-5-2", now)
	if !slices.Equal(got, []ModelLimit{good}) {
		t.Errorf("shown = %+v, want only the limit that is current and for the model", got)
	}
	if got := ModelLimitsOf([]ModelLimit{reset, old, other}, "claude-fable-5-2", now); got != nil {
		t.Errorf("shown = %#v, want nil, so that the field is left out", got)
	}
}

// TestModelLimit_ZeroPercentIsSent: a limit that is not used yet is a fact, and a
// client must not have to guess it.
func TestModelLimit_ZeroPercentIsSent(t *testing.T) {
	b, err := json.Marshal(SessionMetrics{ModelLimits: []ModelLimit{{Name: "Fable", WindowMinutes: 10080, ResetsAt: 3, SampledAt: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(b, &sent); err != nil {
		t.Fatal(err)
	}
	if want := `[{"name":"Fable","used_percent":0,"window_minutes":10080,"resets_at":3,"sampled_at":2}]`; string(sent["model_limits"]) != want {
		t.Errorf("model_limits = %s, want %s", sent["model_limits"], want)
	}
}

// TestMergeMetrics_ModelLimitsFollowTheModel: no transcript has the limits, so a pass
// keeps them, and drops them when it sees another model.
func TestMergeMetrics_ModelLimitsFollowTheModel(t *testing.T) {
	fable := []ModelLimit{{Name: "Fable", ResetsAt: 1}}
	before := &SessionMetrics{ModelName: "claude-fable-5-2", ModelLimits: fable}
	for _, c := range []struct {
		pass string
		new  *SessionMetrics
		want []ModelLimit
	}{
		{"the same model", &SessionMetrics{ModelName: "claude-fable-5-2"}, fable},
		{"no model in this pass", &SessionMetrics{}, fable},
		{"another model", &SessionMetrics{ModelName: "claude-opus-5-6"}, nil},
	} {
		if got := MergeMetrics(c.new, before); !slices.Equal(got.ModelLimits, c.want) {
			t.Errorf("%s: the limits are %+v, want %+v", c.pass, got.ModelLimits, c.want)
		}
	}
	if !slices.Equal(before.ModelLimits, fable) {
		t.Errorf("the merge changed the earlier metrics: %+v", before.ModelLimits)
	}
}
