package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
	"irrlicht/core/internal/fakeherdr"
)

const (
	herdrRigPane    = "w1:p1"
	herdrRigSession = "session-in-a-pane"
)

// herdrRig is a built irrlichd over a home of its own with one herdr server, and
// one session in a pane of it. The session's process is a real one, so that the
// daemon keeps the session.
type herdrRig struct {
	t                 *testing.T
	homeDir, stateDir string
	socket            string
	server            *fakeherdr.Server
	repo              *filesystem.SessionRepository
	agent             *exec.Cmd
	daemon            *smokeDaemon
}

// newHerdrRig seeds everything and starts nothing. granted are the herdr
// permissions that are granted; the others stay unanswered.
func newHerdrRig(t *testing.T, granted ...string) *herdrRig {
	t.Helper()
	r := &herdrRig{t: t, homeDir: shortTempDir(t), stateDir: shortTempDir(t),
		server: &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{herdrRigPane: {}, "w1:p2": {}}}}
	r.socket = filepath.Join(r.homeDir, ".config", "herdr", "herdr.sock")
	if err := os.MkdirAll(filepath.Dir(r.socket), 0o755); err != nil {
		t.Fatal(err)
	}
	r.server.Listen(t, r.socket)

	r.agent = exec.Command("sleep", "600")
	if err := r.agent.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = r.agent.Wait() }()
	t.Cleanup(func() { _ = r.agent.Process.Kill() })

	r.repo = filesystem.NewWithDir(filepath.Join(r.stateDir, "instances"))
	r.save(func(*session.SessionState) {})

	set := permission.Set{}
	for _, key := range granted {
		set.Put(processlifecycle.HerdrName, key, permission.StateGranted)
	}
	if err := filesystem.NewPermissionStore(r.stateDir).Save(set); err != nil {
		t.Fatal(err)
	}
	return r
}

// save stores the rig's session after change. Only for before the daemon starts:
// afterwards the file is the daemon's.
func (r *herdrRig) save(change func(*session.SessionState)) {
	r.t.Helper()
	now := time.Now().Unix()
	st := &session.SessionState{
		Version: 1, SessionID: herdrRigSession, Adapter: "claude-code", State: session.StateWorking, ProjectName: "demo",
		CWD: r.homeDir, FirstSeen: now, UpdatedAt: now, PID: r.agent.Process.Pid,
		Launcher: &session.Launcher{HerdrPaneID: herdrRigPane, HerdrSocketPath: r.socket},
	}
	change(st)
	if err := r.repo.Save(st); err != nil {
		r.t.Fatal(err)
	}
}

func (r *herdrRig) boot(extraEnv ...string) {
	r.t.Helper()
	r.daemon = bootSmokeDaemonIn(r.t, buildIrrlichd(r.t), r.homeDir, r.stateDir, extraEnv...)
}

func (r *herdrRig) answer(key string, grant bool) {
	r.t.Helper()
	body := fmt.Sprintf(`{"answers":[{"agent":%q,"permission":%q,"grant":%t}]}`, processlifecycle.HerdrName, key, grant)
	resp, err := http.Post("http://"+r.daemon.addr+"/api/v1/permissions/answer", contentTypeJSON, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		text, _ := io.ReadAll(resp.Body)
		r.t.Fatalf("answering %s: %d %s", key, resp.StatusCode, text)
	}
}

// refs are the labels of the session as the sessions route serves them.
func (r *herdrRig) refs() map[string]string {
	r.t.Helper()
	row := liveSessionRow(r.t, r.daemon.addr, herdrRigSession)
	if row == nil {
		r.t.Fatal("the daemon does not serve the session")
	}
	return refValues(row["refs"])
}

// refValues are the values of a refs object, after checking that each names its
// source.
func refValues(raw any) map[string]string {
	out := map[string]string{}
	refs, _ := raw.(map[string]any)
	for name, v := range refs {
		ref, _ := v.(map[string]any)
		out[name], _ = ref["value"].(string)
		if ref["source"] != session.RefSourceHerdrPaneToken {
			out[name] = fmt.Sprintf("source %v", ref["source"])
		}
	}
	return out
}

func (r *herdrRig) waitForRefs(when string, want map[string]string) {
	r.t.Helper()
	var got map[string]string
	if !pollUntil(r.t, 15*time.Second, 50*time.Millisecond, func() bool { got = r.refs(); return maps.Equal(got, want) }) {
		r.t.Fatalf("%s the session has the labels %v, want %v", when, got, want)
	}
}

// refsOnStream connects to the WebSocket, runs act, and returns the labels of
// the first message about the session that want accepts.
func (r *herdrRig) refsOnStream(act func(), want map[string]string) {
	r.t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws://"+r.daemon.addr+"/api/v1/sessions/stream", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	act()
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			r.t.Fatalf("no message with the labels %v: %v", want, err)
		}
		var msg any
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if row := findSessionRow(msg, herdrRigSession); row != nil && maps.Equal(refValues(row["refs"]), want) {
			return
		}
	}
}

// refsInList are the labels `irrlicht-ls --format json` prints for the session.
// It reads the state files below $HOME, so it gets a home with a link to those
// of the daemon.
func (r *herdrRig) refsInList() map[string]string {
	r.t.Helper()
	home := r.t.TempDir()
	support := filepath.Join(home, "Library", "Application Support", "Irrlicht")
	if err := os.MkdirAll(support, 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(r.stateDir, "instances"), filepath.Join(support, "instances")); err != nil {
		r.t.Fatal(err)
	}
	bin := filepath.Join(r.t.TempDir(), "irrlicht-ls")
	if out, err := exec.Command("go", "build", "-o", bin, "../irrlicht-ls").CombinedOutput(); err != nil {
		r.t.Fatalf("go build irrlicht-ls: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "--format", "json")
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("irrlicht-ls: %v", err)
	}
	var payload any
	if err := json.Unmarshal(out, &payload); err != nil {
		r.t.Fatalf("irrlicht-ls printed %s: %v", out, err)
	}
	row := findSessionRow(payload, herdrRigSession)
	if row == nil {
		r.t.Fatalf("irrlicht-ls does not list the session: %s", out)
	}
	return refValues(row["refs"])
}

func serveStatus(t *testing.T, h http.HandlerFunc, target string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec.Code
}
