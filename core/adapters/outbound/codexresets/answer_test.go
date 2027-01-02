package codexresets

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

const (
	account = "account-one"
	// secret is in everything that must not get through.
	secret = "someone@example.com"
)

var fetchedAt = time.Unix(1_900_000_000, 0)

// readResult is what is known after an answer with result came at fetchedAt.
func readResult(t *testing.T, result string) (session.LimitResets, string, error) {
	t.Helper()
	var a answerJSON
	if err := json.Unmarshal([]byte(result), &a); err != nil {
		return session.LimitResets{}, "", errNoCount
	}
	kept, err := a.kept(account)
	if err != nil {
		return session.LimitResets{}, "", err
	}
	body, err := json.Marshal(keptJSON{Resets: kept})
	if err != nil {
		t.Fatal(err)
	}
	resets, err := Build(body, fetchedAt)
	return resets, string(body), err
}

func about(who, resets string) string {
	return `{"accountId":"` + who + `","rateLimits":{"planType":"plus"},"rateLimitResetCredits":` + resets + `}`
}

// TestAnswer_CountAndList: the count is the provider's whatever the list says, and the
// list has only what is certainly open.
func TestAnswer_CountAndList(t *testing.T) {
	weekly := `{"id":"` + secret + `","resetType":"codexRateLimits","status":"available","grantedAt":1,"expiresAt":1900500000,"title":"Full reset","description":"From ` + secret + `"}`
	first := `{"id":"b","resetType":"codexRateLimits","status":"available","grantedAt":1,"expiresAt":1900100000,"title":"First"}`
	endless := `{"id":"c","resetType":"codexRateLimits","status":"available","grantedAt":1,"expiresAt":null,"title":null}`
	full, one, none := session.LimitReset{Title: "Full reset", ExpiresAt: 1900500000}, session.LimitReset{Title: "First", ExpiresAt: 1900100000}, session.LimitReset{}
	for _, c := range []struct {
		name, resets string
		count        int64
		list         []session.LimitReset
	}{
		{"none open", `{"availableCount":0,"credits":[]}`, 0, nil},
		{"none open, no list", `{"availableCount":0,"credits":null}`, 0, nil},
		{"count and dates, the next to expire first", `{"availableCount":3,"credits":[` + endless + `,` + weekly + `,` + first + `]}`, 3, []session.LimitReset{one, full, none}},
		{"count alone", `{"availableCount":3,"credits":null}`, 3, nil},
		{"count alone, no field", `{"availableCount":3}`, 3, nil},
		{"a list shorter than the count", `{"availableCount":5,"credits":[` + weekly + `]}`, 5, []session.LimitReset{full}},
		{"a list longer than the count", `{"availableCount":1,"credits":[` + weekly + `,` + first + `]}`, 1, nil},
		{"an unknown status", `{"availableCount":2,"credits":[` + weekly + `,{"id":"d","resetType":"codexRateLimits","status":"unknown","grantedAt":1,"expiresAt":1900000500,"title":"X"}]}`, 2, []session.LimitReset{full}},
		{"one already used", `{"availableCount":1,"credits":[{"id":"d","status":"redeemed","expiresAt":1900000500},` + weekly + `]}`, 1, []session.LimitReset{full}},
		{"an unknown type", `{"availableCount":1,"credits":[` + strings.Replace(weekly, "codexRateLimits", "somethingNew", 1) + `]}`, 1, []session.LimitReset{full}},
		{"a type that is no text", `{"availableCount":1,"credits":[` + strings.Replace(weekly, `"codexRateLimits"`, `{"a":1}`, 1) + `]}`, 1, []session.LimitReset{full}},
		{"a status that is no text", `{"availableCount":2,"credits":[` + weekly + `,{"status":7}]}`, 2, []session.LimitReset{full}},
		{"a list that is none", `{"availableCount":2,"credits":"soon"}`, 2, nil},
		{"a date in milliseconds", `{"availableCount":2,"credits":[` + weekly + `,` + strings.Replace(first, "1900100000", "1900100000000", 1) + `]}`, 2, []session.LimitReset{full}},
		{"a date that is none", `{"availableCount":2,"credits":[` + weekly + `,` + strings.Replace(first, "1900100000", "0", 1) + `]}`, 2, []session.LimitReset{full}},
	} {
		got, body, err := readResult(t, about(account, c.resets))
		if want := (session.LimitResets{Available: c.count, List: c.list, SampledAt: fetchedAt.Unix()}); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v, want %+v", c.name, got, err, want)
		}
		if strings.Contains(body, secret) || strings.Contains(body, account) || strings.Contains(body, "plus") {
			t.Errorf("%s: what is kept has more in it than the resets: %s", c.name, body)
		}
	}
}

// TestAnswer_Unknown: no answer about the resets of the account is an error, never 0.
func TestAnswer_Unknown(t *testing.T) {
	for name, c := range map[string]struct {
		result string
		want   error
	}{
		"null":                    {about(account, `null`), errNoCount},
		"a missing field":         {`{"accountId":"` + account + `","rateLimits":{}}`, errNoCount},
		"no count":                {about(account, `{"credits":[]}`), errNoCount},
		"a count of null":         {about(account, `{"availableCount":null,"credits":[]}`), errNoCount},
		"a negative count":        {about(account, `{"availableCount":-1}`), errNoCount},
		"a count that is text":    {about(account, `{"availableCount":"2"}`), errNoCount},
		"an answer that is none":  {`[]`, errNoCount},
		"another account":         {about("account-two", `{"availableCount":2}`), errOtherAccount},
		"no account":              {`{"rateLimitResetCredits":{"availableCount":2}}`, errOtherAccount},
		"an account that is null": {`{"accountId":null,"rateLimitResetCredits":{"availableCount":2}}`, errOtherAccount},
	} {
		if got, _, err := readResult(t, c.result); !errors.Is(err, c.want) {
			t.Errorf("%s: %+v, %v, want %v", name, got, err, c.want)
		}
	}
	if got, err := Build([]byte(`{"rateLimitResetCredits":`), fetchedAt); !errors.Is(err, errUnreadable) {
		t.Errorf("a kept answer that is broken: %+v, %v", got, err)
	}
}

func TestCleanTitle(t *testing.T) {
	for given, want := range map[string]string{
		"Full reset (Weekly + 5 hr)":       "Full reset (Weekly + 5 hr)",
		"  a\tb\r\nc\x00\x1b[31m ":         "a b c[31m",
		"left\u202eright\u200b":            "leftright",
		"Full\u2028reset\n(weekly)\u00a0":  "Full reset (weekly)",
		strings.Repeat("ä", 79) + "bc":     strings.Repeat("ä", 79) + "b",
		"\n":                               "",
		strings.Repeat("x", 80) + "\u0007": strings.Repeat("x", 80),
	} {
		if got := cleanTitle(given); got != want {
			t.Errorf("cleanTitle(%q) = %q, want %q", given, got, want)
		}
	}
}

// fixtures are the kept answers in the provider's record: one that the real codex gave,
// and one with resets open, which is made up after codex's published types.
const fixtures = "../../../../replaydata/providers/openai/fixtures/"

// TestFixtures: both are what Fetch keeps, and read as the record says.
func TestFixtures(t *testing.T) {
	for file, want := range map[string]session.LimitResets{
		"limit-resets-none.redacted.json": {SampledAt: fetchedAt.Unix()},
		"limit-resets-open.typed.json": {Available: 3, SampledAt: fetchedAt.Unix(),
			List: []session.LimitReset{{Title: "Full reset", ExpiresAt: 1900100000}, {Title: "Weekly reset", ExpiresAt: 1900500000}}},
	} {
		raw, err := os.ReadFile(fixtures + file)
		if err != nil {
			t.Fatal(err)
		}
		strict := json.NewDecoder(bytes.NewReader(raw))
		strict.DisallowUnknownFields()
		if err := strict.Decode(&keptJSON{}); err != nil {
			t.Errorf("%s holds more than is kept of an answer: %v", file, err)
		}
		if got, err := Build(raw, fetchedAt); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v, want %+v", file, got, err, want)
		}
	}
}

// FuzzAnswer: whatever codex answers, the count is the provider's or unknown, and what
// gets into the daemon is short, clean text.
func FuzzAnswer(f *testing.F) {
	for _, resets := range []string{`null`, `{}`, `{"availableCount":0,"credits":[]}`, `{"availableCount":9,"credits":[7,{"status":"available"}]}`,
		`{"availableCount":2,"credits":[{"status":"available","title":"a\u0007\u202eb","expiresAt":1900000500},{"status":"redeemed","expiresAt":null}]}`} {
		f.Add(about(account, resets))
	}
	f.Add(`{"accountId":7}`)
	f.Fuzz(func(t *testing.T, result string) {
		got, _, err := readResult(t, result)
		if err != nil {
			return
		}
		if got.Available < 0 || int64(len(got.List)) > got.Available {
			t.Errorf("%d resets with %d in the list, from %s", got.Available, len(got.List), result)
		}
		for _, r := range got.List {
			if r.Title != cleanTitle(r.Title) || r.ExpiresAt < 0 {
				t.Errorf("a title that is not clean, or a date before 1970: %+v, from %s", r, result)
			}
		}
	})
}
