package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	accessdoor "irrlicht/core/adapters/inbound/access"
	"irrlicht/core/domain/access"
)

// accessDaemon is a daemon with the sessions of a usage fixture, whose access
// route is answer. asked is the query of the last request to it.
func accessDaemon(t *testing.T, fixture string, answer http.HandlerFunc) (url string, asked *http.Request) {
	t.Helper()
	sessions, err := os.ReadFile(filepath.Join("testdata", "herdr-usage", fixture, "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	asked = &http.Request{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/sessions", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(sessions) })
	mux.HandleFunc("/api/v1/access", func(w http.ResponseWriter, r *http.Request) { *asked = *r; answer(w, r) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, asked
}

func runAccess(url, pane string, names bool, limit int) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = runHerdrAccess(herdrAccessEnv{
		herdrUsageEnv: usageEnv(url+"/api/v1/sessions", pane, ""),
		accessURL:     url + "/api/v1/access", names: names, limit: limit,
	}, &out, &errb)
	return code, out.String(), errb.String()
}

func answerWith(t *testing.T, v any) http.HandlerFunc {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }
}

func TestHerdrAccess_AsksForTheSessionsOfThePane(t *testing.T) {
	calls := access.CallCounts{Total: 1, None: 1}
	doc := access.Document{Schema: 1, SampledAt: "2027-01-02T10:00:00Z", Sessions: []access.SessionDocument{
		{SessionID: "x", Complete: true, Calls: &calls, Tools: []access.ToolDocument{}, Areas: []access.AreaDocument{}},
	}}
	for _, c := range []struct {
		fixture, pane string
		names         bool
		want          []string
	}{
		{"complete", "w1:p1", false, []string{"cc-complete"}},
		{"complete", "w1:p1", true, []string{"cc-complete"}},
		{"complete", "w9:p9", false, nil},
	} {
		url, asked := accessDaemon(t, c.fixture, answerWith(t, doc))
		if c.want == nil {
			url, asked = accessDaemon(t, c.fixture, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", http.StatusBadRequest) })
		}
		code, stdout, stderr := runAccess(url, c.pane, c.names, herdrOutputLimit)
		var got accessDoc
		if err := json.Unmarshal([]byte(stdout), &got); code != 0 || stderr != "" || err != nil {
			t.Fatalf("%+v: exit %d, stderr %q, %v", c, code, stderr, err)
		}
		if ids := asked.URL.Query()["session"]; !slices.Equal(ids, c.want) || (asked.URL.Query().Get("names") == "1") != c.names {
			t.Errorf("%+v: the daemon was asked %q", c, asked.URL.RawQuery)
		}
		if got.Schema != 1 || got.PaneID != c.pane || got.SampledAt == "" {
			t.Errorf("%+v: %s", c, stdout)
		}
		if c.want == nil && (got.Sessions == nil || len(got.Sessions) != 0 || got.Unavailable["sessions"] == "") {
			t.Errorf("a pane without a session: %s", stdout)
		}
		if c.want != nil && (len(got.Sessions) != 1 || got.Sessions[0].Calls == nil || *got.Sessions[0].Calls != calls) {
			t.Errorf("the answer is not passed on: %s", stdout)
		}
	}
}

// The sessions of the other modes are the same: with subagents, and the one that
// ended when nothing runs.
func TestHerdrAccess_ListsSubagentsAndEndedSessions(t *testing.T) {
	for fixture, want := range map[string]int{"subagents": 2, "ended": 1} {
		url, asked := accessDaemon(t, fixture, answerWith(t, access.Document{Schema: 1}))
		code, _, stderr := runAccess(url, "w1:p1", false, herdrOutputLimit)
		if got := asked.URL.Query()["session"]; code != 0 || len(got) < want {
			t.Errorf("%s: exit %d (%s), asked for %q, want at least %d sessions", fixture, code, stderr, got, want)
		}
	}
}

func TestHerdrAccess_FailuresAreOneStderrLine(t *testing.T) {
	status := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, body, code) }
	}
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		pane   string
		code   int
		want   string
	}{
		"no permission":                          {status(http.StatusForbidden, accessdoor.NotGranted), "w1:p1", 3, accessdoor.NotGranted},
		"an older daemon":                        {status(http.StatusNotFound, "x"), "w1:p1", 1, "older than this command"},
		"a daemon in need":                       {status(http.StatusInternalServerError, "x"), "w1:p1", 1, "answered 500"},
		"a refused question":                     {status(http.StatusBadRequest, "x"), "w1:p1", 1, "answered 400"},
		"not JSON":                               {answerWith(t, "x"), "w1:p1", 1, "unreadable answer"},
		"another schema":                         {answerWith(t, access.Document{Schema: 2}), "w1:p1", 1, "schema 2"},
		"no pane":                                {answerWith(t, access.Document{Schema: 1}), "", 2, "HERDR_PANE_ID is not set"},
		"no permission, and nothing in the pane": {status(http.StatusForbidden, accessdoor.NotGranted), "w9:p9", 3, accessdoor.NotGranted},
	} {
		url, _ := accessDaemon(t, "complete", c.answer)
		code, stdout, stderr := runAccess(url, c.pane, false, herdrOutputLimit)
		if !(pluginRun{code, stdout, stderr}).failedWithOneLine(c.code, c.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want %d, nothing and one line with %q", name, code, stdout, stderr, c.code, c.want)
		}
	}
	code, stdout, stderr := runAccess("http://127.0.0.1:1", "w1:p1", false, herdrOutputLimit)
	if !(pluginRun{code, stdout, stderr}).failedWithOneLine(1, "daemon unreachable") {
		t.Errorf("no daemon: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// A document that is too long stays valid JSON, says what is missing, and misses
// what was used longest ago.
func TestHerdrAccess_StaysWithinTheLimit(t *testing.T) {
	doc := access.Document{Schema: 1, SampledAt: "x"}
	for s := range 2 {
		d := access.SessionDocument{SessionID: fmt.Sprintf("s%d", s), Calls: &access.CallCounts{}, Tools: []access.ToolDocument{}, Areas: []access.AreaDocument{}}
		for i := range 1000 { // newest first; all of the second session are older
			d.Targets = append(d.Targets, access.TargetDocument{
				Target:  access.Target{Area: access.File, Name: fmt.Sprintf("/work/file-%d", i), Use: access.Read, Source: access.FromToolCall},
				Outcome: access.Outcome{Count: 1, LastAt: fmt.Sprintf("2027-01-02T%05d", 99999-1000*s-i)},
			})
		}
		doc.Sessions = append(doc.Sessions, d)
	}
	url, _ := accessDaemon(t, "complete", answerWith(t, doc))
	for _, limit := range []int{herdrOutputLimit, 700, 450} {
		code, stdout, stderr := runAccess(url, "w1:p1", true, limit)
		var got accessDoc
		if err := json.Unmarshal([]byte(stdout), &got); code != 0 || err != nil || len(stdout) > limit {
			t.Fatalf("limit %d: exit %d (%s), %d bytes, %v", limit, code, stderr, len(stdout), err)
		}
		if len(got.Sessions)+got.LeftOutSessions != 2 {
			t.Errorf("limit %d: %d sessions listed, %d left out, of 2", limit, len(got.Sessions), got.LeftOutSessions)
		}
		for i, s := range got.Sessions {
			if len(s.Targets)+s.LeftOut != 1000 {
				t.Errorf("limit %d: session %d has %d targets and %d left out, of 1000", limit, i, len(s.Targets), s.LeftOut)
			}
			if !slices.EqualFunc(s.Targets, doc.Sessions[i].Targets[:len(s.Targets)], func(a, b access.TargetDocument) bool { return a.Name == b.Name }) {
				t.Errorf("limit %d: session %d kept other targets than the newest", limit, i)
			}
		}
		switch {
		case limit == herdrOutputLimit:
			if a, b := len(got.Sessions[0].Targets), len(got.Sessions[1].Targets); a == 0 || b != 0 || got.LeftOutSessions != 0 {
				t.Errorf("%d and %d targets are left, want only newer ones, which the first session has", a, b)
			}
			if spare := limit - len(stdout); spare > 600 {
				t.Errorf("%d bytes to spare, so more was left out than needed", spare)
			}
		case limit == 450 && got.LeftOutSessions == 0:
			t.Errorf("limit %d: no session was left out: %s", limit, stdout)
		}
	}
}

func TestHerdrAccess_PanicIsContained(t *testing.T) {
	env := herdrAccessEnv{herdrUsageEnv: usageEnv("http://127.0.0.1:1", "w1:p1", "")}
	env.client = nil
	var out, errb bytes.Buffer
	if code := runHerdrAccess(env, &out, &errb); code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "internal error") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}
