package session

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

var resetsNow = time.Unix(1_900_000_000, 0)

func in(d time.Duration) int64 { return resetsNow.Add(d).Unix() }

// TestLimitResets_At: what is left of an answer as time passes, without a new one.
func TestLimitResets_At(t *testing.T) {
	soon, later, never := LimitReset{Title: "soon", ExpiresAt: in(time.Hour)}, LimitReset{Title: "later", ExpiresAt: in(48 * time.Hour)}, LimitReset{Title: "never"}
	three := LimitResets{Available: 4, List: []LimitReset{soon, later, never}, SampledAt: in(0)}
	one := LimitResets{Available: 1, List: []LimitReset{soon}, SampledAt: in(0)}
	for _, c := range []struct {
		name  string
		given LimitResets
		at    time.Duration
		want  *LimitResets
	}{
		{"at once", three, 0, &three},
		{"a second before the first expires", three, time.Hour - time.Second, &three},
		{"when it expires", three, time.Hour, &LimitResets{Available: 3, List: []LimitReset{later, never}, SampledAt: in(0)}},
		{"a day after the answer", three, 24 * time.Hour, nil},
		{"a second less than a day", three, 24*time.Hour - time.Second, &LimitResets{Available: 3, List: []LimitReset{later, never}, SampledAt: in(0)}},
		{"the last one expired: nobody said 0", one, time.Hour, nil},
		{"one without details is left", LimitResets{Available: 2, List: []LimitReset{soon}, SampledAt: in(0)}, time.Hour, &LimitResets{Available: 1, SampledAt: in(0)}},
		{"the provider said 0", LimitResets{SampledAt: in(0)}, 23 * time.Hour, &LimitResets{SampledAt: in(0)}},
		{"only the count is known", LimitResets{Available: 3, SampledAt: in(0)}, 23 * time.Hour, &LimitResets{Available: 3, SampledAt: in(0)}},
	} {
		before, _ := json.Marshal(c.given)
		if got := c.given.At(resetsNow.Add(c.at)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
		if after, _ := json.Marshal(c.given); string(after) != string(before) {
			t.Errorf("%s: At changed the answer itself: %s, was %s", c.name, after, before)
		}
	}
}

func TestLimitResets_SortByExpiry(t *testing.T) {
	r := LimitResets{List: []LimitReset{{Title: "never"}, {Title: "b", ExpiresAt: 20}, {Title: "never either"}, {Title: "a", ExpiresAt: 10}}}
	r.SortByExpiry()
	var order []string
	for _, reset := range r.List {
		order = append(order, reset.Title)
	}
	if got := strings.Join(order, ", "); got != "a, b, never, never either" {
		t.Errorf("order = %s", got)
	}
}

// TestRateLimitSnapshot_ResetsOnTheWire: none known has no field, which an older
// reader never saw, and none open has one that says 0.
func TestRateLimitSnapshot_ResetsOnTheWire(t *testing.T) {
	for want, snap := range map[string]RateLimitSnapshot{
		`{"windows":null,"sampled_at":5}`:                                         {SampledAt: 5},
		`{"windows":null,"resets":{"available":0,"sampled_at":4},"sampled_at":5}`: {SampledAt: 5, Resets: &LimitResets{SampledAt: 4}},
		`{"windows":null,"resets":{"available":2,"list":[{"title":"Full reset","expires_at":9}],"sampled_at":4},"sampled_at":5}`: {
			SampledAt: 5, Resets: &LimitResets{Available: 2, List: []LimitReset{{Title: "Full reset", ExpiresAt: 9}}, SampledAt: 4}},
	} {
		got, err := json.Marshal(snap)
		if err != nil || string(got) != want {
			t.Errorf("got %s, %v, want %s", got, err, want)
		}
	}
}
