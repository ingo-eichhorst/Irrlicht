// numbers_only_plan_relay_ended_test.go drives the made-up sessions of
// numbers_only_rig_test.go into the outputs that take more than a transcript:
// the plan share and the quota log (#2369, #2378), the relay (#2385), the herdr
// pane (#2373), and the records of sessions and subagents that have ended (#2061,
// #2374).
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/domain/session"
	"irrlicht/core/internal/fakeherdr"
	"irrlicht/core/internal/fakeproc"
)

const numbersOnlyAccount = "23720000-0000-4000-8000-00000000acc0"

// logIn puts the home on a subscription since before the sessions began, so
// that they get a share of it.
func (r *numbersOnlyRig) logIn(t *testing.T) {
	t.Helper()
	path := filepath.Join(r.homeDir, ".claude.json")
	body := fmt.Sprintf(`{"oauthAccount":{"accountUuid":%q,"organizationType":"claude_max"}}`, numbersOnlyAccount)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, before, before); err != nil {
		t.Fatal(err)
	}
}

// sendJSON sends body to the daemon and fails on any answer but 200.
func sendJSON(t *testing.T, method, addr, path string, body any) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, "http://"+addr+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s answered %d", method, path, resp.StatusCode)
	}
}

// reportQuota delivers a statusline of s that says how much of the 7 days is
// used. The line names the session as Claude Code does.
func reportQuota(t *testing.T, addr string, s numbersOnlySession, usedPercent float64, resetsAt int64) {
	t.Helper()
	sendJSON(t, http.MethodPost, addr, claudecode.StatuslineEndpointPath, map[string]any{
		"session_id": s.id, "transcript_path": s.transcript, "cwd": s.cwd, "session_name": "Name " + s.word + "-statusline",
		"rate_limits": map[string]any{"seven_day": map[string]any{"used_percentage": usedPercent, "resets_at": resetsAt}},
	})
}

func hasPlanShare(above float64) func(map[string]any) bool {
	return func(row map[string]any) bool {
		usage, _ := row["plan_usage"].(map[string]any)
		share, known := usage["month_share"].(float64)
		return known && share >= above
	}
}

// endedRecords are what is kept of one ended session and of its subagent.
type endedRecords struct {
	Root     *session.FinishedSession
	Subagent *session.FinishedSubagent
}

func endedRecordsOf(t *testing.T, addr string, s numbersOnlySession) (found endedRecords) {
	t.Helper()
	var resp struct {
		FinishedSessions  []session.FinishedSession  `json:"finished_sessions"`
		FinishedSubagents []session.FinishedSubagent `json:"finished_subagents"`
	}
	body := httpGetBody(t, "http://"+addr+"/api/v1/sessions?include=finished_subagents&include=finished_sessions")
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	for _, rec := range resp.FinishedSessions {
		if rec.SessionID == s.id {
			found.Root = &rec
		}
	}
	for _, rec := range resp.FinishedSubagents {
		if rec.ParentSessionID == s.id {
			found.Subagent = &rec
		}
	}
	return found
}

// What another program wrote on the herdr pane of each session of r.ends: a
// label that the session keeps, whatever its folder, and a token that is not for
// irrlicht and is named after the session's word.
const (
	paneLabel     = "owner_agent"
	paneOwner     = "builder"
	paneOtherText = "title"
)

// pane is the herdr pane s's process runs in. Its name must not hold s.word.
func (s numbersOnlySession) pane() string { return "w1:" + s.id[:8] }

func (r *numbersOnlyRig) herdrSocket() string {
	return filepath.Join(r.homeDir, ".config", "herdr", "herdr.sock")
}

// openPanes starts a herdr server with a pane for each session of r.ends.
func (r *numbersOnlyRig) openPanes(t *testing.T) *fakeherdr.Server {
	t.Helper()
	server := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{}}
	for _, s := range r.ends {
		server.Panes[s.pane()] = fakeherdr.Pane{}
		server.SetTokens(s.pane(), map[string]string{paneLabel: paneOwner, paneOtherText: "About " + s.word + "-pane"})
	}
	if err := os.MkdirAll(filepath.Dir(r.herdrSocket()), 0o755); err != nil {
		t.Fatal(err)
	}
	server.Listen(t, r.herdrSocket())
	return server
}

// waitForPane waits until irrlicht's tokens on the pane of s say that it waits
// for an answer, and returns them without the time.
func waitForPane(t *testing.T, server *fakeherdr.Server, s numbersOnlySession) map[string]string {
	t.Helper()
	var got map[string]string
	if !pollUntil(t, 20*time.Second, 50*time.Millisecond, func() bool {
		got = server.Tokens(s.pane())
		return got["irr_state"] == session.StateWaiting && got["irr_reason"] == "question"
	}) {
		t.Fatalf("the pane of %s has %v after 20 s, want it to wait for an answer", s.word, got)
	}
	delete(got, "irr_since")
	delete(got, paneOtherText)
	return got
}

// startClaude starts s's process in its herdr pane, as a background agent whose
// job has a name.
func (r *numbersOnlyRig) startClaude(t *testing.T, s numbersOnlySession) *exec.Cmd {
	t.Helper()
	cmd := fakeproc.Command(t, filepath.Join(t.TempDir(), "claude"))
	cmd.Dir = s.cwd
	cmd.Env = append(cmd.Env, "HERDR_PANE_ID="+s.pane(), "HERDR_SOCKET_PATH="+r.herdrSocket())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.homeDir, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"kind":"bg","name":"Repair %s-job","updatedAt":%d}`,
		cmd.Process.Pid, s.id, s.cwd, s.word, time.Now().UnixMilli())
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(cmd.Process.Pid)+".json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	return cmd
}

// subagent is a session that s started.
func (s numbersOnlySession) subagent() numbersOnlySession {
	sub := s
	sub.id = "agent-" + strings.ReplaceAll(s.id, "-", "")
	sub.transcript = filepath.Join(strings.TrimSuffix(s.transcript, ".jsonl"), "subagents", sub.id+".jsonl")
	return sub
}

// runToTheEnd runs the sessions of r.ends, each in a herdr pane and with a
// subagent, until nothing is left of them but their records. On the way it
// compares what their panes show, and at the end the records' figures.
func (r *numbersOnlyRig) runToTheEnd(t *testing.T, addr string, server *fakeherdr.Server, start time.Time) {
	t.Helper()
	var processes [2]*exec.Cmd
	for i, s := range r.ends {
		processes[i] = r.startClaude(t, s)
		s.append(t, s.text(numbersOnlyOpening+numbersOnlyWorking, start))
	}
	for _, s := range r.ends {
		waitForRow(t, addr, s, "working in its pane, with the label", func(row map[string]any) bool {
			launcher, _ := row["launcher"].(map[string]any)
			return hasState(session.StateWorking)(row) && launcher["herdr_pane_id"] == s.pane() &&
				maps.Equal(refValues(row["refs"]), map[string]string{paneLabel: paneOwner})
		})
		sub := s.subagent()
		sub.append(t, sub.text(numbersOnlyOpening+numbersOnlyWorking, start))
		waitForRow(t, addr, sub, "working as a subagent", func(row map[string]any) bool {
			return hasState(session.StateWorking)(row) && row["parent_session_id"] == s.id
		})
		sub.append(t, sub.text(numbersOnlyEnds, start))
		s.append(t, s.text(numbersOnlyEnds, start))
	}

	var panes [2]map[string]string
	for i, s := range r.ends {
		if !pollUntil(t, 30*time.Second, 50*time.Millisecond, func() bool { return endedRecordsOf(t, addr, s).Subagent != nil }) {
			t.Fatalf("30 s after the end of its turn nothing is kept of %s's subagent", s.word)
		}
		waitForRow(t, addr, s, "ready", hasState(session.StateReady))
		s.append(t, s.text(numbersOnlyOpening+numbersOnlyWorking+numbersOnlyAsks, start.Add(5*time.Second)))
		panes[i] = waitForPane(t, server, s)
	}
	if !maps.Equal(panes[0], panes[1]) || panes[1]["irr_cost_usd"] == "" {
		t.Errorf("the two folders' sessions did the same, and their panes show %v and %v", panes[0], panes[1])
	}

	var usage [2]endedRecords
	for i, s := range r.ends {
		_ = processes[i].Process.Kill()
		_ = processes[i].Wait()
		if !pollUntil(t, 30*time.Second, 50*time.Millisecond, func() bool {
			usage[i] = endedRecordsOf(t, addr, s)
			return usage[i].Root != nil
		}) {
			t.Fatalf("30 s after the end of its process nothing is kept of %s's session", s.word)
		}
	}
	listed, open := usage[0], usage[1]
	if !reflect.DeepEqual(listed.Root.Usage, open.Root.Usage) || !reflect.DeepEqual(listed.Subagent.Usage, open.Subagent.Usage) {
		t.Errorf("the listed folder's ended session has other figures than the open one's\nlisted: %+v, %+v\nopen: %+v, %+v",
			listed.Root.Usage, listed.Subagent.Usage, open.Root.Usage, open.Subagent.Usage)
	}
	if open.Root.Usage == nil || open.Root.Usage.EstimatedCostUSD <= 0 || open.Subagent.Usage == nil || open.Subagent.Usage.EstimatedCostUSD <= 0 {
		t.Errorf("the open folder's ended session has no cost, so equal figures prove nothing: %+v, %+v", open.Root.Usage, open.Subagent.Usage)
	}
}

// spreadPlanShare reports more use of the plan, so that the two asking sessions
// get a share each, and enters a price for it, which sends every session with a
// share to the clients again.
func (r *numbersOnlyRig) spreadPlanShare(t *testing.T, addr string, resetsAt int64) {
	t.Helper()
	var rows [2]map[string]any
	for _, s := range r.asks {
		reportQuota(t, addr, s, 20, resetsAt)
		// The next pass takes the report in, and this line starts one.
		s.append(t, s.text(`{"type":"ai-title","aiTitle":"Fix MARK-title","sessionId":"SID"}`, time.Now()))
	}
	for _, s := range r.asks {
		waitForRow(t, addr, s, "a share of the plan", hasPlanShare(0.0001))
	}
	sendJSON(t, http.MethodPut, addr, "/api/v1/plan-prices", map[string]any{
		"provider": session.ProviderAnthropic, "account_ref": numbersOnlyAccount, "monthly_usd": 100,
	})
	for i, s := range r.asks {
		rows[i] = waitForRow(t, addr, s, "a priced share", func(row map[string]any) bool {
			usage, _ := row["plan_usage"].(map[string]any)
			return usage["cost_usd"] != nil
		})
	}
	if !reflect.DeepEqual(rows[0]["plan_usage"], rows[1]["plan_usage"]) {
		t.Errorf("the two folders' sessions did the same and have different shares: %v, %v", rows[0]["plan_usage"], rows[1]["plan_usage"])
	}
}

func publishTo(t *testing.T, addr string, to *helloRelay) {
	t.Helper()
	sendJSON(t, http.MethodPut, addr, "/api/v1/relay/publish", map[string]any{"enabled": true, "url": to.url})
}

// requireWholeLog waits until the relay has the daemon's whole usage log, and
// checks that the sessions are in it: a log without them would show nothing.
func (r *helloRelay) requireWholeLog(t *testing.T, sessions []numbersOnlySession) {
	t.Helper()
	names := map[string]bool{}
	if !pollUntil(t, 20*time.Second, 50*time.Millisecond, func() bool {
		for _, frame := range bytes.Split(r.frames.bytes(), []byte("\n")) {
			var log relay.UsageLog
			if relay.FrameType(frame) != relay.MsgUsageLog || json.Unmarshal(frame, &log) != nil {
				continue
			}
			for _, name := range log.Names {
				names[name] = true
			}
			if log.Complete {
				return true
			}
		}
		return false
	}) {
		t.Fatal("the relay did not get the whole usage log within 20 s")
	}
	for _, s := range sessions {
		if !names[s.id] {
			t.Errorf("session %s of %s is not in the usage log the relay got", s.id, s.word)
		}
	}
}

// requireStores checks that the files of the daemon's newer stores were there to
// be searched. None of them holds text of any session, the open one's included,
// so no control word can show that.
func requireStores(t *testing.T, out outputs) {
	t.Helper()
	for store, holds := range map[string]string{
		"file quota/":                 numbersOnlyAccount,
		"file plans.json":             numbersOnlyAccount,
		"file cost/":                  paneLabel,
		"file finished-sessions.json": `"usage"`,
		"file finished-subagents/":    `"usage"`,
	} {
		found := false
		for name, data := range out {
			found = found || strings.HasPrefix(name, store) && bytes.Contains(data.Bytes(), []byte(holds))
		}
		if !found {
			t.Errorf("no %s with %s was searched", store, holds)
		}
	}
}
