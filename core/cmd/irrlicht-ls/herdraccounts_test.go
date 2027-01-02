package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/accounts"
	"irrlicht/core/domain/session"
)

// serveAccounts is a daemon that answers GET /api/v1/accounts with this.
func serveAccounts(t *testing.T, status int, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func runAccounts(url string, limit int) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = runHerdrAccounts(herdrAccountsEnv{url: url, client: &http.Client{Timeout: 2 * time.Second}, limit: limit}, &out, &errb)
	return code, out.String(), errb.String()
}

// manyAccounts are two accounts with a window each. The first has n sessions,
// with 1, 2, 3 … hundredths of a point.
func manyAccounts(t *testing.T, n int) (doc session.AccountsDocument, body string) {
	t.Helper()
	now := time.Unix(1_800_000_000, 0)
	sub := func(provider string, n int) session.SubscriptionUsage {
		w := session.UsedWindow{
			PlanWindow:  session.PlanWindow{Minutes: 300, ResetsAt: now.Unix() + 60, UsedPercent: 100, SampledAt: now.Unix()},
			ConfirmedAt: now.Unix(), SharedSince: now.Unix(),
		}
		for i := range n {
			w.Give(fmt.Sprintf("01999999-0000-7000-8000-%012d", i), "", float64(i+1)/100)
		}
		return session.SubscriptionUsage{QuotaSubject: session.QuotaSubject{Provider: provider, AccountRef: "x"}, PlanType: "pro", Source: "hook", Windows: []session.UsedWindow{w}}
	}
	doc = session.BuildAccountsDocument([]session.SubscriptionUsage{sub("a", n), sub("b", 1)}, now)
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return doc, string(data)
}

func TestHerdrAccounts_PrintsTheDaemonsDocument(t *testing.T) {
	doc, body := manyAccounts(t, 3)
	code, stdout, stderr := runAccounts(serveAccounts(t, http.StatusOK, body), herdrOutputLimit)
	want, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || stderr != "" || stdout != string(want)+"\n" {
		t.Errorf("exit %d, stderr %q, stdout %s\nwant %s", code, stderr, stdout, want)
	}
}

// A document that is too long still ends as valid JSON, says what is missing,
// and misses what matters least (#2374).
func TestHerdrAccounts_StaysWithinTheLimit(t *testing.T) {
	_, body := manyAccounts(t, 2000)
	url := serveAccounts(t, http.StatusOK, body)
	for _, tc := range []struct {
		name               string
		limit              int
		accounts, sessions bool // some are left out
	}{
		{"herdr's limit", herdrOutputLimit, false, true},
		{"no room for both accounts", 1000, true, true},
	} {
		code, stdout, stderr := runAccounts(url, tc.limit)
		if code != 0 || len(stdout) > tc.limit {
			t.Errorf("%s: exit %d, %d bytes of at most %d, stderr %q", tc.name, code, len(stdout), tc.limit, stderr)
		}
		var doc session.AccountsDocument
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil || doc.Shortened == nil {
			t.Fatalf("%s: %v, shortened = %+v", tc.name, err, doc.Shortened)
		}
		if got := len(doc.Accounts) + doc.Shortened.Accounts; got != 2 || (doc.Shortened.Accounts > 0) != tc.accounts {
			t.Errorf("%s: %d accounts listed, %d left out, of 2", tc.name, len(doc.Accounts), doc.Shortened.Accounts)
		}
		w := doc.Accounts[0].Windows[0]
		if (w.LeftOut != nil) != tc.sessions {
			t.Fatalf("%s: left out = %+v", tc.name, w.LeftOut)
		}
		if got := len(w.Sessions) + w.LeftOut.Sessions; got != 2000 {
			t.Errorf("%s: %d sessions listed and %d left out, of 2000", tc.name, len(w.Sessions), w.LeftOut.Sessions)
		}
		sum := *w.UnattributedPoints + w.LeftOut.Points
		for i, s := range w.Sessions {
			sum += s.Points
			if want := float64(2000-i) / 100; s.Points != want {
				t.Fatalf("%s: session %d has %v points, want %v: the ones with the most stay", tc.name, i, s.Points, want)
			}
		}
		if total := float64(2000*2001) / 200; sum < total-0.01 || sum > total+0.01 {
			t.Errorf("%s: the points add up to %v, want %v", tc.name, sum, total)
		}
		if spare := tc.limit - len(stdout); tc.limit == herdrOutputLimit && spare > 300 {
			t.Errorf("%s: %d bytes to spare, so more was left out than needed", tc.name, spare)
		}
	}
}

func TestHerdrAccounts_FailuresAreOneStderrLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
		code int
		want string
	}{
		{"no permission", serveAccounts(t, http.StatusForbidden, accounts.NotGranted+"\n"), 3, accounts.NotGranted},
		{"an older daemon", serveAccounts(t, http.StatusNotFound, "404 page not found"), 1, "older than this command"},
		{"a daemon in trouble", serveAccounts(t, http.StatusInternalServerError, "x"), 1, "answered 500"},
		{"not JSON", serveAccounts(t, http.StatusOK, "<html>"), 1, "unreadable answer"},
		{"another schema", serveAccounts(t, http.StatusOK, `{"schema":2,"accounts":[]}`), 1, "schema 2"},
		{"no daemon", "http://127.0.0.1:1", 1, "daemon unreachable"},
	} {
		code, stdout, stderr := runAccounts(tc.url, herdrOutputLimit)
		if !(pluginRun{code, stdout, stderr}).failedWithOneLine(tc.code, tc.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want %d, nothing and one line with %q", tc.name, code, stdout, stderr, tc.code, tc.want)
		}
	}
}

// The same limit holds for usage: the last subagents go first, with their
// reasons, and the document says how many.
func TestHerdrUsage_StaysWithinTheLimit(t *testing.T) {
	doc := usageDoc{Schema: usageSchema, Sessions: []harnessUsage{{SessionID: "r1", Unavailable: map[string]string{"model": "x"}}, {SessionID: "r2"}}}
	for i := range 400 {
		s := &doc.Sessions[0]
		s.Subagents = append(s.Subagents, subagentUsage{SessionID: fmt.Sprintf("child-%d", i)})
		s.Unavailable[fmt.Sprintf("subagents.%d.cost.usd", i)] = "no usage observed for this session yet"
	}
	if got := doc.entries(); got != 402 {
		t.Fatalf("entries = %d, want 402", got)
	}
	out, err := fitted(herdrOutputLimit, doc.entries(), func(n int) any { return doc.without(n) })
	if err != nil || len(out) > herdrOutputLimit {
		t.Fatalf("%d bytes of at most %d (%v)", len(out), herdrOutputLimit, err)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	var got factorySessionUsage
	if err := dec.Decode(&got); err != nil || got.Shortened == nil || len(got.Sessions) != 2 {
		t.Fatalf("%v, shortened %+v, %d sessions", err, got.Shortened, len(got.Sessions))
	}
	root := got.Sessions[0]
	listed := len(root.Subagents)
	if listed == 0 || listed+int(got.Shortened.Subagents) != 400 || got.Shortened.Sessions != 0 {
		t.Errorf("%d subagents listed, left out %+v", listed, got.Shortened)
	}
	if len(root.Unavailable) != listed+1 || root.Unavailable[fmt.Sprintf("subagents.%d.cost.usd", listed-1)] == "" {
		t.Errorf("%d reasons for %d subagents", len(root.Unavailable), listed)
	}
	all, err := json.Marshal(doc.without(401))
	if err != nil || !strings.Contains(string(all), `"shortened":{"sessions":1,"subagents":400}`) || !strings.Contains(string(all), "r1") {
		t.Errorf("without 401 entries: %s (%v), want only r1", all, err)
	}
	if len(doc.Sessions[0].Subagents) != 400 || len(doc.Sessions[0].Unavailable) != 401 {
		t.Error("leaving entries out changed the document itself")
	}
}
