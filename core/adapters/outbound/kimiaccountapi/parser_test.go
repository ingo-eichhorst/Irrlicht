package kimiaccountapi

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

const fixtureDir = "../../../../replaydata/providers/kimi/fixtures/"

// The fixtures have no clock of their own. Each of these lies inside every window of
// its fixture.
var (
	ratiosNow   = time.Date(2026, 9, 11, 15, 0, 0, 0, time.UTC)
	countersNow = time.Date(2026, 7, 23, 20, 0, 0, 0, time.UTC)
	bothNow     = time.Date(2026, 10, 6, 11, 0, 0, 0, time.UTC)
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(fixtureDir + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// shown renders the windows of a snapshot as minutes:used, "300:30 10080:20".
func shown(s session.RateLimitSnapshot) string {
	var out []string
	for _, w := range s.Windows {
		out = append(out, fmt.Sprintf("%d:%.4g", w.WindowMinutes, w.UsedPercent))
	}
	return strings.Join(out, " ")
}

// Target of P1, P2 and P3 in tools/lib/kimi-plan-quota-mutations_test.sh. The month that
// ends on 2026-10-01 is September, 43200 minutes, and limit_month_code is not shown.
func TestBuildSnapshot_Ratios(t *testing.T) {
	s, err := BuildSnapshot(fixture(t, "usages-ratios.typed.json"), ratiosNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(s); got != "300:30 10080:20 43200:40" {
		t.Errorf("windows (minutes:used) = %s, want 300:30 10080:20 43200:40", got)
	}
	assertResets(t, s, "2026-09-11T18:00:00Z", "2026-09-17T00:00:00Z", "2026-10-01T00:00:00Z")
	assertIdentity(t, s, ratiosNow)
}

// Target of P4. The 5-hour figure has only what remains, all of it.
func TestBuildSnapshot_Counters(t *testing.T) {
	s, err := BuildSnapshot(fixture(t, "usages-counters.typed.json"), countersNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := shown(s); got != "300:0 10080:5" {
		t.Errorf("windows (minutes:used) = %s, want 300:0 10080:5", got)
	}
	assertResets(t, s, "2026-07-23T23:27:17Z", "2026-07-30T13:27:17Z")
	assertIdentity(t, s, countersNow)
}

// The published answer of a user whose 5-hour limit was used up: its ratio is 0 and its
// counter says 100 of 100.
func TestBuildSnapshot_PublishedAnswerWithBoth(t *testing.T) {
	s, err := BuildSnapshot(fixture(t, "usages-both.published.json"), bothNow)
	if err != nil {
		t.Fatal(err)
	}
	// The month that ends on 2026-10-22 has the 30 days from 2026-09-22.
	if got := shown(s); got != "300:100 43200:55.31" {
		t.Errorf("windows (minutes:used) = %s, want 300:100 43200:55.31", got)
	}
	assertResets(t, s, "2026-10-06T13:23:46Z", "2026-10-22T14:26:29Z")
	assertIdentity(t, s, bothNow)
}

// Target of B1 to B3. The weekly limit has a ratio and a counter; the month, which has
// only a ratio, shows that the rest of the answer is still read.
func TestBuildSnapshot_ALimitWithRatioAndCounter(t *testing.T) {
	const monthAlone = "43200:40"
	for name, tc := range map[string]struct{ ratio, counter, want string }{
		// The figures and resets of CodexBar's issue 3754, in this table's week. Kimi's
		// website said 18.69 %.
		"ratio 0, counter not": {`0,"reset_time":"2026-09-17T16:45:58Z"`, `19,"resetTime":"2026-09-17T16:45:59.449979Z"`, "10080:19 43200:40"},
		"ratio higher":         {`0.205,"reset_time":"2026-09-17T16:45:58Z"`, `20,"resetTime":"2026-09-17T16:45:59Z"`, "10080:20.5 43200:40"},
		"both 0":               {`0,"reset_time":"2026-09-17T16:45:58Z"`, `0,"resetTime":"2026-09-17T16:45:59Z"`, "10080:0 43200:40"},
		"a minute apart":       {`0,"reset_time":"2026-09-17T16:45:00Z"`, `19,"resetTime":"2026-09-17T16:46:00Z"`, "10080:19 43200:40"},
		"another period":       {`0,"reset_time":"2026-09-18T16:45:58Z"`, `19,"resetTime":"2026-09-11T16:45:58Z"`, monthAlone},
		"another, earlier":     {`0,"reset_time":"2026-09-11T16:45:58Z"`, `19,"resetTime":"2026-09-18T16:45:58Z"`, monthAlone},
		"counter reset past":   {`0,"reset_time":"2026-09-17T16:45:58Z"`, `19,"resetTime":"2026-09-10T16:45:58Z"`, monthAlone},
		"counter unreadable":   {`0,"reset_time":"2026-09-17T16:45:58Z"`, `"some","resetTime":"2026-09-17T16:45:58Z"`, monthAlone},
		"ratio unreadable":     {`"some","reset_time":"2026-09-17T16:45:58Z"`, `19,"resetTime":"2026-09-17T16:45:58Z"`, monthAlone},
	} {
		body := `{"usages":{"limit_7d":{"used_ratio":` + tc.ratio + `},"limit_month_total":{"used_ratio":0.4,"reset_time":"2026-10-01T00:00:00Z"}},` +
			`"usage":{"limit":100,"used":` + tc.counter + `}}`
		s, err := BuildSnapshot([]byte(body), ratiosNow)
		if got := shown(s); err != nil || got != tc.want {
			t.Errorf("%s: windows (minutes:used) = %s, %v, want %s", name, got, err, tc.want)
		}
	}
}

func assertResets(t *testing.T, s session.RateLimitSnapshot, want ...string) {
	t.Helper()
	var got []string
	for _, w := range s.Windows {
		got = append(got, time.Unix(w.ResetsAt, 0).UTC().Format(time.RFC3339))
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("resets = %v, want %v", got, want)
	}
}

// assertIdentity checks everything in s that both shapes have in common: whose quota
// it is, when it was read, and that it claims nothing the answer does not say.
func assertIdentity(t *testing.T, s session.RateLimitSnapshot, fetchedAt time.Time) {
	t.Helper()
	for _, w := range s.Windows {
		if w.LimitKind != session.LimitKindAllowance || w.Measure != "" {
			t.Errorf("window = %+v, want an allowance with no unit: the answer names none", w)
		}
	}
	s.Windows = nil
	at := fetchedAt.Unix()
	want := session.RateLimitSnapshot{Provider: "kimi", Product: "Kimi Code", ObservationSource: "account_api",
		AttributionEvidence: "kimi_account_api", AttributionQuality: session.AttributionQualityConfirmed,
		SampledAt: at, LastSuccessAt: at, LastAttemptAt: at}
	if fmt.Sprintf("%+v", s) != fmt.Sprintf("%+v", want) {
		t.Errorf("identity = %+v, want %+v", s, want)
	}
}

// ratios is an answer with used ratios whose 5-hour limit is entry. Its weekly limit is
// always readable.
func ratios(entry string) string {
	return `{"usages":{"limit_5h":` + entry + `,"limit_7d":{"used_ratio":0.2,"reset_time":"2026-09-17T00:00:00Z"}}}`
}

// counters is an answer with counters whose one listed limit is entry. Its weekly limit
// is always readable.
func counters(entry string) string {
	return `{"usage":{"limit":100,"used":20,"resetTime":"2026-09-17T00:00:00Z"},"limits":[` + entry + `]}`
}

const (
	soon      = `"2026-09-11T18:00:00Z"`
	minutes   = `{"duration":300,"timeUnit":"TIME_UNIT_MINUTE"}`
	weekAlone = "10080:20"
)

// Target of P5 to P10. Each row changes the 5-hour limit only, so what becomes of it is
// seen beside a weekly one that stays.
func TestBuildSnapshot_FiveHourLimit(t *testing.T) {
	ratio := func(v string) string { return ratios(`{"used_ratio":` + v + `,"reset_time":` + soon + `}`) }
	reset := func(v string) string { return ratios(`{"used_ratio":0.3,"reset_time":` + v + `}`) }
	figures := func(v string) string {
		return counters(`{"window":` + minutes + `,"detail":{` + v + `,"resetTime":` + soon + `}}`)
	}
	window := func(v string) string {
		return counters(`{"window":` + v + `,"detail":{"limit":50,"used":10,"resetTime":` + soon + `}}`)
	}
	olderReset := func(v string) string {
		return counters(`{"window":` + minutes + `,"detail":{"limit":50,"used":10,"resetTime":` + v + `}}`)
	}
	for name, tc := range map[string]struct{ body, want string }{
		"ratio":                   {ratio(`0.3`), "300:30 10080:20"},
		"ratio in a string":       {ratio(`"0.25"`), "300:25 10080:20"},
		"ratio 0":                 {ratio(`0`), "300:0 10080:20"},
		"ratio 1":                 {ratio(`1`), "300:100 10080:20"},
		"ratio with an exponent":  {ratio(`1e-3`), "300:0.1 10080:20"},
		"ratio missing":           {ratios(`{"reset_time":` + soon + `}`), weekAlone},
		"ratio null":              {ratio(`null`), weekAlone},
		"ratio empty":             {ratio(`""`), weekAlone},
		"ratio below 0":           {ratio(`-0.01`), weekAlone},
		"ratio above 1":           {ratio(`1.01`), weekAlone},
		"ratio NaN":               {ratio(`"NaN"`), weekAlone},
		"ratio hexadecimal":       {ratio(`"0x1p-2"`), weekAlone},
		"ratio too large to hold": {ratio(`1e999`), weekAlone},
		"ratio true":              {ratio(`true`), weekAlone},
		"entry null":              {ratios(`null`), weekAlone},
		"entry empty":             {ratios(`{}`), weekAlone},

		"reset with an offset":  {reset(`"2026-09-11T20:00:00+02:00"`), "300:30 10080:20"},
		"reset with a fraction": {reset(`"2026-09-11T18:00:00.443553353Z"`), "300:30 10080:20"},
		"reset missing":         {ratios(`{"used_ratio":0.3}`), weekAlone},
		"reset null":            {reset(`null`), weekAlone},
		"reset empty":           {reset(`""`), weekAlone},
		"reset no time":         {reset(`"soon"`), weekAlone},
		"reset without a zone":  {reset(`"2026-09-11T18:00:00"`), weekAlone},
		"reset in seconds":      {reset(`1789149600`), weekAlone},
		"reset past":            {reset(`"2026-09-11T14:59:59Z"`), weekAlone},
		"reset now":             {reset(`"2026-09-11T15:00:00Z"`), weekAlone},
		"reset in two years":    {reset(`"2028-09-11T18:00:00Z"`), weekAlone},

		"used":                        {figures(`"limit":50,"used":10`), "300:20 10080:20"},
		"used in strings":             {figures(`"limit":"50","used":"10"`), "300:20 10080:20"},
		"used none":                   {figures(`"limit":50,"used":0`), "300:0 10080:20"},
		"used all":                    {figures(`"limit":50,"used":50`), "300:100 10080:20"},
		"remaining only":              {figures(`"limit":50,"remaining":10`), "300:80 10080:20"},
		"used beats remaining":        {figures(`"limit":50,"used":10,"remaining":10`), "300:20 10080:20"},
		"used null, remaining given":  {figures(`"limit":50,"used":null,"remaining":10`), "300:80 10080:20"},
		"used empty, remaining given": {figures(`"limit":50,"used":"","remaining":10`), weekAlone},
		"neither used nor remaining":  {figures(`"limit":50`), weekAlone},
		"limit missing":               {figures(`"used":10`), weekAlone},
		"limit missing, remaining":    {figures(`"remaining":10`), weekAlone},
		"limit 0":                     {figures(`"limit":0,"used":0`), weekAlone},
		"limit below 0":               {figures(`"limit":-50,"used":-10`), weekAlone},
		"used over the limit":         {figures(`"limit":100,"used":143,"remaining":-43`), weekAlone},
		"used below 0":                {figures(`"limit":50,"used":-1`), weekAlone},
		"remaining over the limit":    {figures(`"limit":50,"remaining":51`), weekAlone},
		"remaining below 0":           {figures(`"limit":50,"remaining":-1`), weekAlone},

		"5 hours":             {window(`{"duration":5,"timeUnit":"TIME_UNIT_HOUR"}`), "300:20 10080:20"},
		"5 hours, plain":      {window(`{"duration":"5","timeUnit":"hour"}`), "300:20 10080:20"},
		"5 minutes":           {window(`{"duration":5,"timeUnit":"TIME_UNIT_MINUTE"}`), weekAlone},
		"1 hour":              {window(`{"duration":60,"timeUnit":"TIME_UNIT_MINUTE"}`), weekAlone},
		"7 days":              {window(`{"duration":7,"timeUnit":"day"}`), weekAlone},
		"300 of no unit":      {window(`{"duration":300}`), weekAlone},
		"300 of another unit": {window(`{"duration":300,"timeUnit":"TIME_UNIT_MONTH"}`), weekAlone},
		"a unit, no duration": {window(`{"timeUnit":"TIME_UNIT_MINUTE"}`), weekAlone},
		"no window":           {counters(`{"detail":{"limit":50,"used":10,"resetTime":` + soon + `}}`), weekAlone},
		"no detail":           {counters(`{"window":` + minutes + `}`), weekAlone},
		"counter reset past":  {olderReset(`"2026-09-11T14:59:59Z"`), weekAlone},
		"no listed limit":     {counters(``), weekAlone},
	} {
		s, err := BuildSnapshot([]byte(tc.body), ratiosNow)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := shown(s); got != tc.want {
			t.Errorf("%s: windows (minutes:used) = %s, want %s", name, got, tc.want)
		}
	}
}

// Target of P11. An answer that is refused gives no window at all, and the refusal,
// which the sweep writes to the daemon log, repeats nothing of the answer.
func TestBuildSnapshot_RefusesTheAnswer(t *testing.T) {
	const five = `{"window":` + minutes + `,"detail":{"limit":50,"used":10,"resetTime":` + soon + `}}`
	for name, tc := range map[string]struct {
		body string
		want error
	}{
		"neither shape":    {`{"goods_version":1,"boosterWallet":{"balance":{"type":"BOOSTER","amount":"20000000000"}}}`, ErrNoShape},
		"empty object":     {`{}`, ErrNoShape},
		"null":             {`null`, ErrNoShape},
		"every shape null": {`{"usages":null,"usage":null,"limits":null}`, ErrNoShape},
		// The body both hosts sent with their 401 to a request without a key
		// (docs/providers/catalog.md, "Kimi (Kimi Code)").
		"Kimi's refusal":               {`{"error":{"message":"Invalid Authentication","type":"invalid_authentication_error"}}`, ErrNoShape},
		"empty ratios and no counters": {`{"usages":{},"limits":[]}`, ErrNoWindow},
		"no limit in it":               {`{"usages":{}}`, ErrNoWindow},
		"the coding part alone":        {`{"usages":{"limit_month_code":{"used_ratio":0.25,"reset_time":` + soon + `}}}`, ErrNoWindow},
		"two 5-hour limits":            {counters(five + "," + five), ErrTwoFiveHourLimits},
		"not JSON":                     {`<html>RESPONSE-CONTENT</html>`, ErrUnreadable},
		"empty":                        {``, ErrUnreadable},
		"a list":                       {`[]`, ErrUnreadable},
		"usages not an object":         {`{"usages":"RESPONSE-CONTENT"}`, ErrUnreadable},
		"an entry not an object":       {ratios(`"RESPONSE-CONTENT"`), ErrUnreadable},
		"limits not a list":            {`{"limits":{"RESPONSE-CONTENT":1}}`, ErrUnreadable},
		"a listed one not an object":   {counters(`"RESPONSE-CONTENT"`), ErrUnreadable},
	} {
		s, err := BuildSnapshot([]byte(tc.body), ratiosNow)
		if err != tc.want || len(s.Windows) != 0 {
			t.Errorf("%s: %v with windows %q, want %v and none", name, err, shown(s), tc.want)
		}
	}
}

// Target of R1. The redaction keeps what the parser reads and nothing else, and a
// string that is no number, time or unit does not pass through a field it does read.
func TestRedactUsages(t *testing.T) {
	sent := fixture(t, "usages-counters.typed.json")
	if out, err := RedactUsages(sent); err != nil || string(out)+"\n" != string(sent) {
		t.Errorf("the counters fixture came out as %s, %v, want it unchanged", out, err)
	}
	out, err := RedactUsages([]byte(`{"user":{"userId":"u-1","membership":{"level":"LEVEL_SECRET"}},"boosterWallet":{"balance":"b-1"},
		"usages":{"limit_5h":{"used_ratio":"k-1","reset_time":"t-1","account":"a-1"},"limit_7d":{"used_ratio":"0.20","reset_time":7},"limit_month_code":{"used_ratio":0.987}},
		"usage":{"limit":"l-1","used":1.50,"remaining":["r-1"],"resetTime":"2026-09-17T00:00:00Z","name":"n-1"},
		"limits":[{"window":{"duration":"d-1","timeUnit":"w-1"},"title":"t-2"},{"window":{"duration":1e2,"timeUnit":"TIME_UNIT_DAY"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "usages": {
    "limit_5h": {
      "used_ratio": "undocumented",
      "reset_time": "undocumented"
    },
    "limit_7d": {
      "used_ratio": "0.20",
      "reset_time": "undocumented"
    }
  },
  "usage": {
    "limit": "undocumented",
    "used": 1.50,
    "remaining": "undocumented",
    "resetTime": "2026-09-17T00:00:00Z"
  },
  "limits": [
    {
      "window": {
        "duration": "undocumented",
        "timeUnit": "undocumented"
      }
    },
    {
      "window": {
        "duration": 1e2,
        "timeUnit": "TIME_UNIT_DAY"
      }
    }
  ]
}`
	if string(out) != want {
		t.Errorf("redacted = %s\nwant %s", out, want)
	}
	if out, err := RedactUsages([]byte(`not json, a@b.c`)); err == nil || out != nil || strings.Contains(err.Error(), "a@b.c") {
		t.Errorf("a body that is not JSON gave %q, %v, want nothing to write", out, err)
	}
}
