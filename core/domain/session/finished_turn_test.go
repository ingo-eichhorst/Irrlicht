package session

import (
	"reflect"
	"slices"
	"testing"
)

// finishedTurnFields are the fields of SessionMetrics that KeepFinishedTurn
// keeps.
var finishedTurnFields = []string{
	"LastEventType", "LastAssistantText", "LastTextAsks", "QuestionHeadline", "PendingQuestionMarker",
	"PendingWaitingCue", "SessionError", "TaskSummary", "IntentHeadline", "TaskEstimate",
	"TaskCompletionEta", "ExecutionConfidence", "ExecutionConfidenceLow", "ExecutionConfidenceTooltip",
}

// filled returns metrics with every field set to something other than zero.
func filled(t *testing.T, lastEvent string) *SessionMetrics {
	t.Helper()
	m := &SessionMetrics{}
	v := reflect.ValueOf(m).Elem()
	for i := range v.NumField() {
		switch f := v.Field(i); f.Kind() {
		case reflect.String:
			f.SetString("old")
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Int, reflect.Int64:
			f.SetInt(7)
		case reflect.Float64:
			f.SetFloat(7)
		case reflect.Pointer:
			f.Set(reflect.New(f.Type().Elem()))
		case reflect.Slice:
			f.Set(reflect.MakeSlice(f.Type(), 1, 1))
		case reflect.Map:
			f.Set(reflect.MakeMap(f.Type()))
		default:
			t.Fatalf("SessionMetrics.%s has kind %s, which this test does not set", v.Type().Field(i).Name, f.Kind())
		}
	}
	m.LastEventType = lastEvent
	return m
}

// setFields names the fields of m that are not zero.
func setFields(m *SessionMetrics) []string {
	var out []string
	v := reflect.ValueOf(m).Elem()
	for i := range v.NumField() {
		if !v.Field(i).IsZero() {
			out = append(out, v.Type().Field(i).Name)
		}
	}
	return out
}

// #2334: a reading that holds no event keeps the finished turn's fields and no
// other field of the old metrics; a reading with an event of its own, and one
// taken while the turn is running, keep none.
func TestKeepFinishedTurn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reading     string // the merge's LastEventType
		before      string
		wantAllKept bool
	}{
		{"no event read after a finished turn", "", "turn_done", true},
		{"an event read after a finished turn", "turn_start", "turn_done", false},
		{"no event read in a running turn", "", "assistant_message", false},
		{"no event read, and none before", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &SessionMetrics{LastEventType: tc.reading}
			want := setFields(m)
			if tc.wantAllKept {
				want = slices.Clone(finishedTurnFields)
			}
			m.KeepFinishedTurn(filled(t, tc.before))
			got := setFields(m)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("fields set = %v, want %v", got, want)
			}
		})
	}

	var none *SessionMetrics
	none.KeepFinishedTurn(filled(t, "turn_done")) // no metrics yet: nothing to keep them on
	m := &SessionMetrics{}
	m.KeepFinishedTurn(nil)
	if got := setFields(m); len(got) != 0 {
		t.Errorf("with nothing before: fields set = %v, want none", got)
	}
}
