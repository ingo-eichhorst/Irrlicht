// numbers_only_live_daemon_test.go proves the numbers-only folders (#2372) on
// a real daemon process: the same made-up session runs once in a listed folder
// and once in a folder that is not listed, every text field of both carries a
// marker word, and every output of the daemon is searched for the words.
//
// The unlisted session is the control. Its words have to turn up, or a search
// that finds nothing in the listed one would say nothing.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
)

func TestNumbersOnlyFolder_TextReachesNoOutput(t *testing.T) {
	r := newNumbersOnlyRig(t)
	r.list(t)
	r.spentBefore(t)
	server := r.openPanes(t)
	stderr := &syncBuffer{}
	d := bootSmokeDaemonWriting(t, stderr, r.bin, r.homeDir, r.stateDir, r.env...)
	stream := recordStream(t, d.addr)
	out := outputs{}
	start := time.Now().Add(-10 * time.Second)
	resetsAt := start.Add(5 * 24 * time.Hour).Unix()
	// The daemon sends its usage log when it connects and then once a minute, so
	// the log with these sessions goes to a second relay at the end.
	live, late := newHelloRelay(t), newHelloRelay(t)
	publishTo(t, d.addr, live.url)

	for _, s := range r.all() {
		s.append(t, s.text(numbersOnlyOpening, start))
		waitForRow(t, d.addr, s, "working", hasState(session.StateWorking))
		s.append(t, s.text(numbersOnlyWorking, start))
	}
	for _, pair := range [][2]numbersOnlySession{r.asks, r.fails} {
		var rows [2]map[string]any
		for i, s := range pair {
			rows[i] = waitForRow(t, d.addr, s, "working with its task", func(row map[string]any) bool {
				return hasState(session.StateWorking)(row) && rowMetrics(row)["tasks"] != nil
			})
		}
		requireSameNumbers(t, "while working", rows[0], rows[1])
		if rows[0]["numbers_only"] != "folder" {
			t.Errorf("listed session: numbers_only = %v, want \"folder\"", rows[0]["numbers_only"])
		}
		if v, set := rows[1]["numbers_only"]; set {
			t.Errorf("open session: numbers_only = %v, want it left out", v)
		}
	}
	for _, s := range r.asks {
		reportQuota(t, d.addr, s, 10, resetsAt)
	}
	for _, s := range r.all() {
		postClaudeHook(t, d.addr, s, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_use_id": "t2",
			"tool_input": map[string]string{"command": "echo " + s.word + "-hookinput",
				"description": `Run <!-- {"marker":"irrlicht-summary","summary":"Hooked ` + s.word + `-hooksummary"} --> <!-- {"marker":"irrlicht-eta","total_rounds":4,"completed_rounds":2,"risk":"` + s.word + `-hookrisk"} -->`}})
		postClaudeHook(t, d.addr, s, map[string]any{"hook_event_name": "PermissionRequest", "tool_name": "Bash",
			"tool_input": map[string]string{"command": "rm " + s.word + "-permission"}})
		waitForRow(t, d.addr, s, "waiting for the permission", hasState(session.StateWaiting))
		postClaudeHook(t, d.addr, s, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "t2",
			"tool_input": map[string]string{"command": "rm " + s.word + "-permission"}, "tool_response": s.word + "-response"})
		waitForRow(t, d.addr, s, "working again", hasState(session.StateWorking))
	}
	out.collectRoutes(t, d.addr)

	for _, s := range r.asks {
		waitForRow(t, d.addr, s, "on the plan", hasPlanShare(0))
		s.append(t, s.text(numbersOnlyAsks, start))
		postClaudeHook(t, d.addr, s, map[string]any{"hook_event_name": "Stop",
			"last_assistant_message": "The answer is done. Should I delete " + s.word + "-hookquestion?"})
	}
	for _, s := range r.fails {
		s.append(t, s.text(numbersOnlyFails, start))
	}
	for state, pair := range map[string][2]numbersOnlySession{session.StateWaiting: r.asks, session.StateError: r.fails} {
		listed := waitForRow(t, d.addr, pair[0], "state "+state, hasState(state))
		open := waitForRow(t, d.addr, pair[1], "state "+state, hasState(state))
		requireSameNumbers(t, "in state "+state, listed, open)
	}
	r.runToTheEnd(t, d.addr, server, start)
	r.spreadPlanShare(t, d.addr, resetsAt)
	publishTo(t, d.addr, late.url)
	sessions := append(r.all(), r.ends[:]...)
	late.requireWholeLog(t, sessions)
	out.collectHistory(t, d.addr, append(live.frames.bytes(), late.frames.bytes()...), sessions)
	out.collectRoutes(t, d.addr)
	for _, s := range r.ends {
		out.add("irrlicht-ls --herdr-usage", herdrUsage(t, d.addr, s.pane(), r.herdrSocket()))
	}
	out.collectFiles(t, r)
	d.shutdown(t)
	out.collectFiles(t, r)
	out.add("websocket", stream.bytes())
	out.add("relay", append(live.frames.bytes(), late.frames.bytes()...))
	out.add("herdr pane", fmt.Append(nil, server.Reports()))
	out.add("stderr", stderr.bytes())

	for name, words := range out.words(listedWord) {
		t.Errorf("text of the listed folder in %s: %v", name, words)
	}
	requireNoTextInHistory(t, out)
	requireControlWords(t, out)
	requireStores(t, out)
}

// requireControlWords checks that the search finds what it looks for: the open
// session's words, in the outputs a listed folder's words must stay out of.
func requireControlWords(t *testing.T, out outputs) {
	t.Helper()
	want := map[string][]string{
		"GET /api/v1/sessions": {"title", "prompt", "hooksummary", "subject", "description", "active", "hookrisk", "question", "failure"},
		"websocket":            {"title", "summary", "subject", "risk", "question", "failure", "hookquestion", "job"},
		"relay":                {"title", "summary", "subject", "risk", "question", "failure", "hookquestion", "job"},
		"bundle sessions.json": {"title", "failure"},
		"file instances/":      {"title", "question", "failure"},
		"file sessions/":       {"title", "prompt", "subject", "question", "failure"},
		"file recordings/":     {"subject"},
		"bundle instances/":    {"title"},
		"bundle ledgers/":      {"title"},
	}
	found := out.words(openWord)
	for output, words := range want {
		var got []string
		for name, hits := range found {
			if strings.HasPrefix(name, output) {
				got = append(got, hits...)
			}
		}
		for _, w := range words {
			if !slices.Contains(got, openWord+"-"+w) {
				t.Errorf("the open folder's %q is not in %q (found %v): the search would miss a leak there", w, output, got)
			}
		}
	}
}

// requireNoTextOutsideLogs skips the bundle's copy of the log's end: a log is
// not rewritten when a folder is listed later.
func requireNoTextOutsideLogs(t *testing.T, out outputs) {
	t.Helper()
	for name, words := range out.words(listedWord) {
		if !strings.HasPrefix(name, "bundle logs/") {
			t.Errorf("text of the listed folder in %s: %v", name, words)
		}
	}
	var open []string
	for name, words := range out.words(openWord) {
		if strings.HasPrefix(name, "bundle instances/") || strings.HasPrefix(name, "bundle ledgers/") {
			open = append(open, words...)
		}
	}
	if !slices.Contains(open, openWord+"-title") {
		t.Errorf("the open folder's text is not in the bundle (%v): the search would miss a leak", open)
	}
}

// TestNumbersOnlyFolder_ListedLater lists the folder after its session was
// stored with its text: the next start removes the text before it serves
// anything, and the session still waits for its answer.
func TestNumbersOnlyFolder_ListedLater(t *testing.T) {
	r := newNumbersOnlyRig(t)
	d := bootSmokeDaemonIn(t, r.bin, r.homeDir, r.stateDir, r.env...)
	r.settle(t, d)
	before := waitForRow(t, d.addr, r.asks[0], "waiting", hasState(session.StateWaiting))
	d.shutdown(t)
	if got := r.wordsOnDisk(t, listedWord); len(got) < 2 {
		t.Fatalf("the first daemon stored no text in both the session and the ledger (%v), so nothing can be removed", got)
	}

	r.list(t)
	// Before any daemon has cleaned up, the bundle has to do it by itself.
	requireNoTextOutsideLogs(t, r.diagnose(t))
	d = bootSmokeDaemonIn(t, r.bin, r.homeDir, r.stateDir, r.env...)
	if got := r.wordsOnDisk(t, listedWord); len(got) > 0 {
		t.Errorf("text is still stored after the start: %v", got)
	}
	out := outputs{}
	row := waitForRow(t, d.addr, r.asks[0], "its row after the restart", func(row map[string]any) bool { return rowMetrics(row) != nil })
	// A ledger that no session claims could be from any folder.
	stray := filepath.Join(r.stateDir, "sessions", "stray.ledger.json")
	if err := os.WriteFile(stray, []byte(`{"session_title":"`+listedWord+`-stray"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.collectRoutes(t, d.addr)
	requireNoTextOutsideLogs(t, out)
	if row["state"] != session.StateWaiting || row["numbers_only"] != session.NumbersOnlyFolder {
		t.Errorf("after the restart: state %v, numbers_only %v, want waiting and folder", row["state"], row["numbers_only"])
	}
	if a, b := numbersOf(before), numbersOf(row); !reflect.DeepEqual(a, b) {
		t.Errorf("the numbers changed over the restart\nbefore: %v\nafter: %v", a, b)
	}
	if got := r.wordsOnDisk(t, openWord); len(got) < 2 {
		t.Errorf("the open session lost its stored text: %v", got)
	}
	d.shutdown(t)
}

// TestNumbersOnlyFolder_UnreadableSettings: a list nobody can read covers every
// session, and the sessions route says so.
func TestNumbersOnlyFolder_UnreadableSettings(t *testing.T) {
	r := newNumbersOnlyRig(t)
	if err := os.WriteFile(filepath.Join(r.stateDir, filesystem.PrivacyFile), []byte(`{"numbers_only_folders": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	d := bootSmokeDaemonIn(t, r.bin, r.homeDir, r.stateDir, r.env...)
	r.settle(t, d)
	for _, s := range r.asks {
		if row := liveSessionRow(t, d.addr, s.id); row["numbers_only"] != session.NumbersOnlySettings {
			t.Errorf("%s: numbers_only = %v, want settings", s.word, row["numbers_only"])
		}
	}
	out := outputs{}
	out.collectRoutes(t, d.addr)
	out.collectFiles(t, r)
	for _, word := range []string{listedWord, openWord} {
		if got := out.words(word); len(got) > 0 {
			t.Errorf("text got out although the list is unreadable: %v", got)
		}
	}
	var resp struct {
		DaemonErrors []services.DaemonError `json:"daemon_errors"`
	}
	if err := json.Unmarshal(httpGetBody(t, "http://"+d.addr+"/api/v1/sessions"), &resp); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(resp.DaemonErrors, func(e services.DaemonError) bool {
		return e.Kind == services.DaemonErrorPrivacySettingsUnreadable && e.Message != "" && e.Detail != ""
	}) {
		t.Errorf("the sessions route does not report the unreadable list: %+v", resp.DaemonErrors)
	}
	d.shutdown(t)
}
