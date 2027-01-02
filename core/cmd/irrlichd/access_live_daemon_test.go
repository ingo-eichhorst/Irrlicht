package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	accessdoor "irrlicht/core/adapters/inbound/access"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/access"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// The fixture's tool calls. MARK-… is content, which may be nowhere in the record.
// MARKname-… is what a call touches, which may be there with its permission, and
// nowhere else.
const (
	accessBefore = `{"type":"assistant","uuid":"b1","timestamp":"T1","cwd":"CWD","sessionId":"SID","message":{"id":"m1","role":"assistant","model":"claude-opus-4-6","content":[{"type":"tool_use","id":"b1","name":"Read","input":{"file_path":"CWD/MARKname-before"}}],"stop_reason":"tool_use"}}
`
	accessCounted = `{"type":"assistant","uuid":"c1","timestamp":"T2","cwd":"CWD","sessionId":"SID","message":{"id":"m2","role":"assistant","model":"claude-opus-4-6","content":[{"type":"tool_use","id":"c1","name":"Read","input":{"file_path":"CWD/MARKname-counted"}}],"stop_reason":"tool_use"}}
`
	accessNamed = `{"type":"assistant","uuid":"n1","timestamp":"T3","cwd":"CWD","sessionId":"SID","message":{"id":"m3","role":"assistant","model":"claude-opus-4-6","content":[{"type":"tool_use","id":"n1","name":"Write","input":{"file_path":"CWD/MARKname-written","content":"MARK-filetext"}},{"type":"tool_use","id":"n2","name":"Bash","input":{"command":"grep MARK-pattern sub/MARKname-searched && curl -H 'X-Key: MARK-header' https://user:MARK-password@zqhost.example/MARK-path?q=MARK-query","description":"MARK-description"}},{"type":"tool_use","id":"n3","name":"Read","input":{"file_path":"/etc/MARKname-refused"}}],"stop_reason":"tool_use"}}
{"type":"user","uuid":"n4","timestamp":"T4","cwd":"CWD","sessionId":"SID","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"n1","content":"MARK-result"},{"type":"tool_result","tool_use_id":"n2","content":"MARK-output"},{"type":"tool_result","tool_use_id":"n3","is_error":true,"content":"Claude requested permissions to read from /etc/MARKname-refused, but you haven't granted it yet. MARK-refusal"}]}}
`
	accessAfterRestart = `{"type":"assistant","uuid":"r1","timestamp":"T5","cwd":"CWD","sessionId":"SID","message":{"id":"m4","role":"assistant","model":"claude-opus-4-6","content":[{"type":"tool_use","id":"r1","name":"Bash","input":{"command":"cat MARKname-restarted"}}],"stop_reason":"tool_use"}}
`
)

// accessRigDaemon is a daemon whose record of accesses a test looks at.
type accessRigDaemon struct {
	*numbersOnlyRig
	t *testing.T
	d *smokeDaemon
}

func (r accessRigDaemon) request(method, query string) (int, string) {
	r.t.Helper()
	req, err := http.NewRequest(method, "http://"+r.d.addr+"/api/v1/access?"+query, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return resp.StatusCode, strings.TrimSpace(string(body))
}

// waitForCalls waits until the record of s has n calls and returns the answer
// with names.
func (r accessRigDaemon) waitForCalls(s numbersOnlySession, n int) access.SessionDocument {
	r.t.Helper()
	var body string
	var doc access.Document
	if !pollUntil(r.t, 20*time.Second, 50*time.Millisecond, func() bool {
		doc = access.Document{}
		_, body = r.request(http.MethodGet, "names=1&session="+url.QueryEscape(s.id))
		return json.Unmarshal([]byte(body), &doc) == nil && len(doc.Sessions) == 1 && doc.Sessions[0].Calls != nil && doc.Sessions[0].Calls.Total == n
	}) {
		r.t.Fatalf("after 20 s the record of %s does not have %d calls: %s", s.word, n, body)
	}
	return doc.Sessions[0]
}

// list runs `irrlicht-ls` in a mode for the pane of s.
func (r accessRigDaemon) list(mode string, s numbersOnlySession) (code int, stdout, stderr string) {
	r.t.Helper()
	cmd := exec.Command(buildIrrlichtLS(r.t), mode)
	cmd.Env = []string{"HOME=" + r.t.TempDir(), "PATH=/usr/bin:/bin", "IRRLICHT_BIND_ADDR=" + r.d.addr,
		"HERDR_PANE_ID=" + s.pane(), "HERDR_SOCKET_PATH=" + r.herdrSocket()}
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(out), string(exit.Stderr)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return 0, string(out), ""
}

// stored is everything in the record's folder, or "" when there is none.
func (r accessRigDaemon) stored() string {
	r.t.Helper()
	var all strings.Builder
	files, _ := filepath.Glob(filepath.Join(r.stateDir, "access", "*"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			r.t.Fatal(err)
		}
		all.Write(data)
	}
	return all.String()
}

func targetsByName(d access.SessionDocument) map[string]access.TargetDocument {
	m := map[string]access.TargetDocument{}
	for _, target := range d.Targets {
		m[target.Name] = target
	}
	return m
}

// TestAccessRecord runs two sessions, one of them in a numbers-only folder,
// through a real daemon: without the permission, with the counts, with the names,
// over a restart, and until the user takes all of it back (#2375).
func TestAccessRecord(t *testing.T) {
	rig := newNumbersOnlyRig(t)
	rig.list(t)
	rig.openPanes(t)
	boot := func() *smokeDaemon { return bootSmokeDaemonIn(t, rig.bin, rig.homeDir, rig.stateDir, rig.env...) }
	r := accessRigDaemon{rig, t, boot()}
	listed, open := rig.ends[0], rig.ends[1]
	start := time.Now().Add(-10 * time.Second)
	both := func(text string) {
		for _, s := range rig.ends {
			s.append(t, s.text(text, start))
		}
	}

	for _, s := range rig.ends {
		rig.startClaude(t, s)
	}
	both(numbersOnlyOpening + accessBefore)
	for _, s := range rig.ends {
		waitForRow(t, r.d.addr, s, "working in its pane", func(row map[string]any) bool {
			launcher, _ := row["launcher"].(map[string]any)
			return hasState(session.StateWorking)(row) && launcher["herdr_pane_id"] == s.pane() && rowMetrics(row)["has_open_tool_call"] == true
		})
	}
	if code, body := r.request(http.MethodGet, "session="+open.id); code != http.StatusForbidden || body != accessdoor.NotGranted {
		t.Errorf("without the permission: %d %q", code, body)
	}
	if code, out, msg := r.list("--herdr-access", open); code != 3 || out != "" || !strings.Contains(msg, accessdoor.NotGranted) {
		t.Errorf("irrlicht-ls without the permission: %d %q %q", code, out, msg)
	}
	if got := r.stored(); got != "" {
		t.Errorf("stored without the permission: %s", got)
	}

	answerPermission(t, r.d.addr, accessdoor.Name, accessdoor.PermissionKeyCounts, true)
	both(accessCounted)
	counted := r.waitForCalls(open, 1) // the call from before the permission is not in it
	if counted.Complete || counted.Targets != nil || counted.Unavailable["targets"] != services.NamesNotAllowed {
		t.Errorf("with the counts only: %+v", counted)
	}
	r.waitForCalls(listed, 1)
	if got := r.stored(); got == "" || strings.Contains(got, "name-") {
		t.Errorf("stored with the counts only: %q", got)
	}

	answerPermission(t, r.d.addr, accessdoor.Name, accessdoor.PermissionKeyNames, true)
	both(accessNamed)
	r.waitForCalls(open, 4)
	var named map[string]access.TargetDocument
	if !pollUntil(t, 20*time.Second, 50*time.Millisecond, func() bool {
		named = targetsByName(r.waitForCalls(open, 4))
		return named["/etc/zqopenedname-refused"].Refused == 1
	}) {
		t.Fatalf("the refused read is not shown as refused: %+v", named)
	}
	for name, want := range map[string]access.Target{
		open.cwd + "/zqopenedname-written":      {Area: access.File, Use: access.Write, Source: access.FromToolCall},
		open.cwd + "/sub/zqopenedname-searched": {Area: access.File, Use: access.Read, Source: access.FromCommand},
		"zqhost.example":                        {Area: access.Network, Use: access.Reach, Source: access.FromCommand},
	} {
		want.Name = name
		if got := named[name]; got.Target != want || got.Allowed != 1 || got.Count != 1 {
			t.Errorf("%s = %+v, want %+v, allowed once", name, got, want)
		}
	}
	if len(named) != 4 {
		t.Errorf("%d targets, want 4: %+v", len(named), named)
	}
	if d := r.waitForCalls(listed, 4); d.Targets != nil || !strings.Contains(d.Unavailable["targets"], "numbers only") {
		t.Errorf("the session in the numbers-only folder: %+v", d)
	}
	code, byName, msg := r.list("--herdr-access-names", open)
	if code != 0 || !strings.Contains(byName, "zqopenedname-written") {
		t.Errorf("irrlicht-ls with names: %d %s %s", code, byName, msg)
	}
	if code, numbers, _ := r.list("--herdr-access", open); code != 0 || strings.Contains(numbers, "zq") || !strings.Contains(numbers, `"total": 4`) {
		t.Errorf("irrlicht-ls in numbers: %d %s", code, numbers)
	}
	r.requireNamesOnlyInTheRecord(byName)

	before := r.waitForCalls(open, 4)
	r.d.shutdown(t)
	r.d = boot()
	if after := r.waitForCalls(open, 4); asJSONText(t, after.Areas) != asJSONText(t, before.Areas) || len(after.Targets) != len(before.Targets) {
		t.Errorf("after a restart: %+v, before it %+v", after, before)
	}
	both(accessAfterRestart)
	if got := targetsByName(r.waitForCalls(open, 5)); got[open.cwd+"/zqopenedname-restarted"].Count != 1 {
		t.Errorf("after a restart a new call is missing: %+v", got)
	}

	if code, body := r.request(http.MethodDelete, "session="+open.id); code != http.StatusOK || body != `{"deleted":1}` {
		t.Errorf("delete: %d %s", code, body)
	}
	r.waitForCalls(open, 0)
	r.waitForCalls(listed, 5)
	if strings.Contains(r.stored(), "name-") {
		t.Error("a name is stored after its session's record was deleted")
	}
	open.append(t, open.text(strings.ReplaceAll(accessAfterRestart, "restarted", "again"), time.Now()))
	r.waitForCalls(open, 1)
	if !strings.Contains(r.stored(), "zqopenedname-again") {
		t.Error("the next name is not stored, so the checks on what is stored show nothing")
	}
	answerPermission(t, r.d.addr, accessdoor.Name, accessdoor.PermissionKeyNames, false)
	if got := r.stored(); got == "" || strings.Contains(got, "name-") {
		t.Errorf("stored after the names were taken back: %q", got)
	}
	answerPermission(t, r.d.addr, accessdoor.Name, accessdoor.PermissionKeyCounts, false)
	if _, err := os.Stat(filepath.Join(rig.stateDir, "access")); !os.IsNotExist(err) {
		t.Errorf("the folder is there after the record was taken back: %v", err)
	}
	if code, _ := r.request(http.MethodGet, "session="+open.id); code != http.StatusForbidden {
		t.Errorf("after the record was taken back: %d, want 403", code)
	}
}

// requireNamesOnlyInTheRecord searches everything the daemon gives out or stores.
// answer is the one answer that may have names.
func (r accessRigDaemon) requireNamesOnlyInTheRecord(answer string) {
	r.t.Helper()
	out := outputs{}
	out.collectRoutes(r.t, r.d.addr)
	out.collectFiles(r.t, r.numbersOnlyRig)
	inRecord := 0
	for name, data := range out {
		text := data.String()
		if !strings.HasPrefix(name, "file access") {
			if strings.Contains(text, "name-") && (strings.Contains(text, openWord+"name-") || strings.Contains(text, listedWord+"name-")) {
				r.t.Errorf("%s has the name of a target", name)
			}
			continue
		}
		if strings.Contains(text, openWord+"name-") {
			inRecord++
		}
		if strings.Contains(text, openWord+"-") || strings.Contains(text, listedWord) {
			r.t.Errorf("%s has content, or a name from the numbers-only folder: %s", name, text)
		}
	}
	if inRecord != 1 {
		r.t.Errorf("%d stored records with names, want 1", inRecord)
	}
	if strings.Contains(answer, openWord+"-") {
		r.t.Errorf("the answer has content: %s", answer)
	}
}

func asJSONText(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Another machine is refused before the permission is even looked at.
func TestAccessRoutesAnswerLoopbackOnly(t *testing.T) {
	permissions := services.NewPermissionService(services.PermissionServiceDeps{Store: filesystem.NewPermissionStore(t.TempDir()), Log: e2eLog{}})
	mux := http.NewServeMux()
	connectAccess(mux, newAccessRecorder(t.TempDir(), nil, e2eLog{}), permissions, nil, nil, e2eLog{})
	// What the handlers answer shows that a request got as far as them.
	for method, handler := range map[string]string{http.MethodGet: accessdoor.NotGranted, http.MethodDelete: "bad request"} {
		ask := func(peer string) (int, string) {
			req := httptest.NewRequest(method, "/api/v1/access", nil)
			req.RemoteAddr = peer
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			return rec.Code, rec.Body.String()
		}
		if code, body := ask("192.0.2.10:54321"); code != http.StatusForbidden || strings.Contains(body, handler) {
			t.Errorf("%s from another machine: %d %q, want 403 and not the handler's answer", method, code, body)
		}
		if _, body := ask("127.0.0.1:54321"); !strings.Contains(body, handler) {
			t.Errorf("%s from this machine: %q, want the handler's %q", method, body, handler)
		}
	}
}

type listedFolder string

func (f listedFolder) Judge(dir string) string {
	if dir == string(f) {
		return session.NumbersOnlyFolder
	}
	return ""
}

// The list of numbers-only folders holds for sessions that ended before it did.
func TestConnectAccess_AsksTheFolderList(t *testing.T) {
	t.Setenv("IRRLICHT_HOME", "")
	home := t.TempDir()
	store := filesystem.NewAccessStore(dataDir(home))
	repo := filesystem.NewWithDir(t.TempDir())
	if err := repo.Save(&session.SessionState{SessionID: "moved", State: session.StateReady, NumbersOnly: session.NumbersOnlyFolder}); err != nil {
		t.Fatal(err)
	}
	for id, folder := range map[string]string{"ended": "/listed", "moved": "/open", "open": "/open"} {
		rec := access.NewRecord(access.Session{ID: id, Folder: folder}, time.Now())
		call := access.Call{Tool: "Read", At: time.Now()}
		call.AddFile("name-of-"+id, folder, access.Read)
		rec.Add(&access.Pass{Calls: []access.Call{call}}, time.Now())
		if err := store.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	declared := accessdoor.PermissionDeclaration(func() error { return nil }, func() error { return nil })
	permissions := services.NewPermissionService(services.PermissionServiceDeps{
		Agents: []agent.Agent{declared}, Store: filesystem.NewPermissionStore(t.TempDir()), Push: services.NewPushService(), Log: e2eLog{},
	})
	if err := permissions.Answer([]services.PermissionAnswer{
		{Agent: accessdoor.Name, Permission: accessdoor.PermissionKeyCounts, Grant: true},
		{Agent: accessdoor.Name, Permission: accessdoor.PermissionKeyNames, Grant: true},
	}); err != nil {
		t.Fatal(err)
	}
	connectAccess(http.NewServeMux(), newAccessRecorder(home, nil, e2eLog{}), permissions, repo, services.NewNumbersOnlyGate(listedFolder("/listed"), repo), e2eLog{})
	all, err := store.All()
	if got := asJSONText(t, all); err != nil || len(all) != 3 || strings.Contains(got, "name-of-ended") || strings.Contains(got, "name-of-moved") || !strings.Contains(got, "name-of-open") {
		t.Errorf("stored after the start (%v): %s", err, got)
	}
}

// Permissions that were taken back while no daemon ran hold before the first pass.
func TestConnectAccess_SettlesWhatIsStored(t *testing.T) {
	t.Setenv("IRRLICHT_HOME", "")
	home := t.TempDir()
	store := filesystem.NewAccessStore(dataDir(home))
	if err := store.Save(access.NewRecord(access.Session{ID: "s"}, time.Now())); err != nil {
		t.Fatal(err)
	}
	permissions := services.NewPermissionService(services.PermissionServiceDeps{Store: filesystem.NewPermissionStore(t.TempDir()), Log: e2eLog{}})
	connectAccess(http.NewServeMux(), newAccessRecorder(home, nil, e2eLog{}), permissions, nil, nil, e2eLog{})
	if all, err := store.All(); len(all) != 0 || err != nil {
		t.Errorf("a record is still stored without the permission: %d (%v)", len(all), err)
	}
}
