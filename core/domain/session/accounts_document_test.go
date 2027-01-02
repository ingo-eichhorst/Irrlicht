package session

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var accountsNow = time.Unix(1_800_000_000, 0)

func usedWindow(minutes int, resetsIn time.Duration, used float64) UsedWindow {
	w := UsedWindow{
		PlanWindow:  PlanWindow{Minutes: minutes, UsedPercent: used, SampledAt: accountsNow.Unix() - 90},
		ConfirmedAt: accountsNow.Unix() - 60, SharedSince: accountsNow.Unix() - 3600,
	}
	if resetsIn != 0 {
		w.ResetsAt = accountsNow.Add(resetsIn).Unix()
	}
	return w
}

func subscription(provider, ref string, windows ...UsedWindow) SubscriptionUsage {
	return SubscriptionUsage{
		QuotaSubject: QuotaSubject{Provider: provider, AccountRef: ref}, PlanType: "pro", Source: "hook", Windows: windows,
	}
}

func documentJSON(t *testing.T, doc AccountsDocument) string {
	t.Helper()
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestBuildAccountsDocument(t *testing.T) {
	w := usedWindow(300, 2*time.Hour, 14.000000000000002)
	w.Give("s1", "", 3)
	w.Give("s1a", "s1", 9)
	got := documentJSON(t, BuildAccountsDocument([]SubscriptionUsage{subscription("anthropic", "acct-a", w)}, accountsNow))
	want := `{
  "schema": 1,
  "sampled_at": "2027-01-15T08:00:00Z",
  "accounts": [
    {
      "provider": "anthropic",
      "account_ref": "` + (PlanAccount{"anthropic", "acct-a"}).PublicRef() + `",
      "plan_type": "pro",
      "source": "hook",
      "windows": [
        {
          "window_minutes": 300,
          "used_percent": 14,
          "resets_at": "2027-01-15T10:00:00Z",
          "expired": false,
          "sampled_at": "2027-01-15T07:59:00Z",
          "age_seconds": 60,
          "sessions": [
            {
              "session_id": "s1a",
              "parent_session_id": "s1",
              "points": 9
            },
            {
              "session_id": "s1",
              "points": 3
            }
          ],
          "sessions_since": "2027-01-15T07:00:00Z",
          "unattributed_points": 2
        }
      ]
    }
  ]
}`
	if got != want {
		t.Errorf("document = %s\nwant %s", got, want)
	}
}

// Each null has its reason, and nothing that has a value has one.
func TestBuildAccountsDocument_Unknowns(t *testing.T) {
	over := usedWindow(300, -time.Minute, 97)
	over.Give("s1", "", 50)
	always := []string{"sessions", "sessions_since", "unattributed_points"}
	for _, tc := range []struct {
		name   string
		sub    SubscriptionUsage
		nulls  []string
		reason string
	}{
		{"an ended window passes on no figure", subscription("p", "a", over), append([]string{"used_percent"}, always...), "has ended"},
		{"no confirmed account", subscription("p", "", usedWindow(300, time.Hour, 5)), append([]string{"account_ref"}, always...), "could not confirm"},
		{"no reset time", subscription("p", "a", usedWindow(300, 0, 5)), append([]string{"resets_at", "expired"}, always...), "no time at which"},
		{"an email address", subscription("p", "who@example.com", usedWindow(300, time.Hour, 5)), []string{"account_ref"}, "email address"},
		{"no plan", SubscriptionUsage{QuotaSubject: QuotaSubject{Provider: "p", AccountRef: "a"}, Source: "hook",
			Windows: []UsedWindow{usedWindow(300, time.Hour, 5)}}, []string{"plan_type"}, "names no plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := documentJSON(t, BuildAccountsDocument([]SubscriptionUsage{tc.sub}, accountsNow))
			var got struct {
				Accounts []struct {
					Windows     []map[string]any  `json:"windows"`
					Unavailable map[string]string `json:"unavailable"`
				} `json:"accounts"`
			}
			if err := json.Unmarshal([]byte(doc), &got); err != nil || len(got.Accounts) != 1 {
				t.Fatalf("%v in %s", err, doc)
			}
			if n := strings.Count(doc, ": null"); n != len(tc.nulls) || len(got.Accounts[0].Unavailable) != n {
				t.Errorf("%d nulls with %d reasons, want %d each: %s", n, len(got.Accounts[0].Unavailable), len(tc.nulls), doc)
			}
			for _, field := range tc.nulls {
				reason := got.Accounts[0].Unavailable[field] + got.Accounts[0].Unavailable["windows.0."+field]
				if !strings.Contains(reason, tc.reason) {
					t.Errorf("reason for %s = %q, want it to say %q", field, reason, tc.reason)
				}
			}
			if strings.Contains(doc, "example.com") || strings.Contains(doc, "97") {
				t.Errorf("the document passes on what it must not: %s", doc)
			}
		})
	}
}

func TestBuildAccountsDocument_WithoutAccounts(t *testing.T) {
	doc := BuildAccountsDocument(nil, accountsNow)
	if doc.Accounts == nil || len(doc.Accounts) != 0 || doc.Unavailable["accounts"] == "" {
		t.Errorf("document = %+v, want an empty list with a reason", doc)
	}
}

// A reading without a confirmed account is shown unless a confirmed one has it
// too: to hide another account's limits would be worse than to list one twice.
func TestBuildAccountsDocument_LeavesOutWhatAConfirmedAccountCovers(t *testing.T) {
	confirmed := subscription("p", "a", usedWindow(300, time.Hour, 40), usedWindow(10080, 90*time.Hour, 20))
	scoped := subscription("p", "", usedWindow(300, time.Hour, 40))
	scoped.Scope, scoped.ID = QuotaScopeModelGroup, "g"
	for _, tc := range []struct {
		name   string
		sub    SubscriptionUsage
		listed bool
	}{
		{"the same windows", subscription("p", "", usedWindow(299, time.Hour+time.Minute, 40)), false},
		{"an older value of them", subscription("p", "", usedWindow(300, time.Hour, 35)), false},
		{"only ended windows", subscription("p", "", usedWindow(300, -time.Hour, 90)), false},
		{"a higher value", subscription("p", "", usedWindow(300, time.Hour, 41)), true},
		{"another reset time", subscription("p", "", usedWindow(300, 2*time.Hour, 40)), true},
		{"one window of two is another's", subscription("p", "", usedWindow(300, time.Hour, 40), usedWindow(10080, 20*time.Hour, 5)), true},
		{"another provider", subscription("q", "", usedWindow(300, time.Hour, 40)), true},
		{"another part of the plan", scoped, true},
		{"another confirmed account", subscription("p", "b", usedWindow(300, time.Hour, 40)), true},
	} {
		doc := BuildAccountsDocument([]SubscriptionUsage{tc.sub, confirmed}, accountsNow)
		if got := len(doc.Accounts) == 2; got != tc.listed {
			t.Errorf("%s: listed = %v, want %v", tc.name, got, tc.listed)
		}
	}
}

func TestBuildAccountsDocument_Order(t *testing.T) {
	doc := BuildAccountsDocument([]SubscriptionUsage{
		subscription("a", "ended", usedWindow(300, -time.Hour, 1)),
		subscription("b", "", usedWindow(300, time.Hour, 2)),
		subscription("c", "x", usedWindow(10080, time.Hour, 4), usedWindow(300, time.Hour, 3)),
	}, accountsNow)
	var got string
	for _, a := range doc.Accounts {
		got += a.Provider
	}
	if got != "cba" || doc.Accounts[0].Windows[0].WindowMinutes != 300 {
		t.Errorf("order = %s, first window %d minutes; want cba and 300", got, doc.Accounts[0].Windows[0].WindowMinutes)
	}
}

func TestPublicRef(t *testing.T) {
	a := PlanAccount{Provider: "anthropic", Ref: "acct-a"}
	// printf 'anthropic\0acct-a' | shasum -a 256 | cut -c1-16. Who asks keeps
	// these references, so they must never change.
	if got, want := a.PublicRef(), "anthropic:36f6dc10ea966cde"; got != want {
		t.Errorf("PublicRef = %q, want %q", got, want)
	}
	if strings.Contains(a.PublicRef(), a.Ref) {
		t.Errorf("PublicRef %q holds the account id", a.PublicRef())
	}
	for _, other := range []PlanAccount{{"anthropic", "acct-b"}, {"openai", "acct-a"}, {"anthropica", "cct-a"}} {
		if other.PublicRef() == a.PublicRef() || strings.TrimPrefix(other.PublicRef(), other.Provider) == strings.TrimPrefix(a.PublicRef(), a.Provider) {
			t.Errorf("%+v has the reference of %+v", other, a)
		}
	}
	for _, none := range []PlanAccount{{}, {"anthropic", ""}, {"", "x"}, {"anthropic", "who@example.com"}} {
		if got := none.PublicRef(); got != "" {
			t.Errorf("PublicRef of %+v = %q, want none", none, got)
		}
	}
}
