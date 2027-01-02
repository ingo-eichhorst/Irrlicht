package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/pi"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/domain/permission"
	"irrlicht/core/internal/fakeherdr"
	"irrlicht/core/internal/fakeproc"
)

// #2374 from end to end: a real irrlichd, a stand-in for the pi process, a
// herdr server that answers like 0.8.0, and a real `irrlicht-ls --herdr-usage`.
// Nothing in this file needs the fix to compile, so the tests could be run
// against the commit before it, where both were red.

const (
	herdrPiPane  = "w1:p1"
	herdrPiModel = "claude-haiku-4-5"
)

// herdrPiRig is one isolated home with its daemon, its herdr server and the
// commands to ask both.
type herdrPiRig struct {
	work, sessions, socket string
	daemon                 *smokeDaemon
	herdr                  *fakeherdr.Server
}

func newHerdrPiRig(t *testing.T) *herdrPiRig {
	t.Helper()
	// Under /tmp: below darwin's TMPDIR the herdr socket's path is longer than
	// the 104 bytes a unix socket address holds.
	home, err := os.MkdirTemp("/tmp", "irrpi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	if home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	r := &herdrPiRig{
		work:     filepath.Join(home, "work"),
		sessions: filepath.Join(home, ".pi", "agent", "sessions", "--work--"),
		socket:   filepath.Join(home, ".config", "herdr", "sessions", "t", "herdr.sock"),
	}
	state := filepath.Join(home, "irr")
	for _, dir := range []string{r.work, r.sessions, filepath.Dir(r.socket), state} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	prices := filepath.Join(home, "prices.json")
	if err := os.WriteFile(prices, fmt.Appendf(nil, `{"fetched_at":%q,"config":{"version":"test","last_updated":"2027-01-01","models":{%q:{"context_window":200000,"pricing":{"input_per_mtok":1,"output_per_mtok":5,"cache_read_per_mtok":0.1,"cache_creation_per_mtok":1.25}}}}}`,
		time.Now().Format(time.RFC3339), herdrPiModel), 0o600); err != nil {
		t.Fatal(err)
	}
	consent := permission.Set{}
	consent.Put(pi.AdapterName, pi.PermissionKeyTranscripts, permission.StateGranted)
	consent.Put(processlifecycle.LauncherName, processlifecycle.PermissionKeyLauncherEnv, permission.StateGranted)
	if err := filesystem.NewPermissionStore(state).Save(consent); err != nil {
		t.Fatal(err)
	}
	r.herdr = &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{
		herdrPiPane: {CWD: r.work, ForegroundCWD: r.work, ShellPID: 1},
	}}
	r.herdr.Listen(t, r.socket)
	r.daemon = bootSmokeDaemonIn(t, buildIrrlichd(t), home, state,
		"IRRLICHT_MODEL_CAPACITY_CACHE="+prices, "PI_CODING_AGENT_DIR=", "PI_CODING_AGENT_SESSION_DIR=")
	return r
}

// piRun is one pi process in the pane and its transcript.
type piRun struct {
	t          *testing.T
	rig        *herdrPiRig
	cmd        *exec.Cmd
	id         string
	transcript string
}

// startPi starts pi in the pane. Like a real one it hides its environment: the
// stand-in's has no HERDR_ variable.
func (r *herdrPiRig) startPi(t *testing.T, id string) *piRun {
	t.Helper()
	dir := t.TempDir()
	cmd := fakeproc.Command(t, filepath.Join(dir, "pi"))
	cmd.Dir = r.work
	env := cmd.Env[:0:0]
	for _, kv := range cmd.Env {
		if !strings.HasPrefix(kv, "HERDR_") {
			env = append(env, kv)
		}
	}
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r.herdr.SetForeground(herdrPiPane, cmd.Process.Pid)
	p := &piRun{t: t, rig: r, cmd: cmd, id: id, transcript: filepath.Join(r.sessions, id+".jsonl")}
	p.write(fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":%q,"cwd":%q}`, id, now(), r.work),
		fmt.Sprintf(`{"type":"message","id":"u1","timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`, now()))
	return p
}

func now() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// write appends lines to the transcript in one write, as pi does.
func (p *piRun) write(lines ...string) {
	p.t.Helper()
	f, err := os.OpenFile(p.transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		p.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		p.t.Fatal(err)
	}
}

// answer writes one model answer: 600 input, 200 output and 400 cached tokens.
// stop is "toolUse" while the turn goes on and "stop" when it is over.
func (p *piRun) answer(stop string) {
	p.t.Helper()
	content := `{"type":"text","text":"done"}`
	if stop == "toolUse" {
		content = `{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"true"}}`
	}
	p.write(fmt.Sprintf(`{"type":"message","id":%q,"timestamp":%q,"message":{"role":"assistant","content":[%s],"provider":"standin","model":%q,"usage":{"input":600,"output":200,"cacheRead":400,"cacheWrite":0,"totalTokens":1200,"cost":{"total":0}},"stopReason":%q}}`,
		stop, now(), content, herdrPiModel, stop))
}

// exit ends the process and waits until the OS has reaped it.
func (p *piRun) exit() {
	p.t.Helper()
	if err := p.cmd.Process.Kill(); err != nil {
		p.t.Fatal(err)
	}
	_ = p.cmd.Wait()
	p.rig.herdr.SetForeground(herdrPiPane)
}

// herdrPiDoc is the part of the usage document these tests read.
type herdrPiDoc struct {
	Sessions []struct {
		SessionID string `json:"session_id"`
		Tokens    struct {
			Input     *int64 `json:"input"`
			Output    *int64 `json:"output"`
			CacheRead *int64 `json:"cache_read"`
		} `json:"tokens"`
		Cost struct {
			USD *float64 `json:"usd"`
		} `json:"cost"`
		EndedAt string `json:"ended_at"`
	} `json:"sessions"`
	Unavailable map[string]string `json:"unavailable"`
}

// usage asks for pane as the herdr plugin does.
func (r *herdrPiRig) usage(t *testing.T, pane string) (herdrPiDoc, string) {
	t.Helper()
	out := herdrUsage(t, r.daemon.addr, pane, r.socket)
	var doc herdrPiDoc
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("document %s: %v", out, err)
	}
	return doc, string(out)
}

// shows reports whether doc lists exactly session id with the figures of that
// many answers, and a cost.
func (d herdrPiDoc) shows(id string, answers int64) bool {
	if len(d.Sessions) != 1 || d.Sessions[0].SessionID != id {
		return false
	}
	s := d.Sessions[0]
	counted := int64Is(s.Tokens.Input, 600*answers) && int64Is(s.Tokens.Output, 200*answers) && int64Is(s.Tokens.CacheRead, 400*answers)
	return counted && s.Cost.USD != nil && *s.Cost.USD > 0
}

// The two moments at which Factory's runs came back empty: while pi is still in
// its first turn, and just after its process ended, here 0.1 seconds after the
// only turn.
func TestHerdrUsage_PiIsAnsweredInItsFirstTurnAndAfterItsProcessEnded(t *testing.T) {
	r := newHerdrPiRig(t)
	pi := r.startPi(t, "2027-01-01T10-00-00-000Z_first")
	pi.answer("toolUse")

	var doc herdrPiDoc
	var raw string
	if !pollUntil(t, 30*time.Second, 100*time.Millisecond, func() bool {
		doc, raw = r.usage(t, herdrPiPane)
		return doc.shows(pi.id, 1)
	}) {
		t.Errorf("30s into pi's first turn usage is\n%s\nwant %s with one answer's tokens and a cost", raw, pi.id)
	}

	pi.write(fmt.Sprintf(`{"type":"message","id":"r1","timestamp":%q,"message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":[]}}`, now()))
	pi.answer("stop")
	time.Sleep(100 * time.Millisecond) // the gap measured on real runs, not a wait
	pi.exit()

	// No answer from here on may be empty, and once the daemon has seen the end
	// it says when that was.
	ended := time.Now()
	if !pollUntil(t, 30*time.Second, 100*time.Millisecond, func() bool {
		doc, raw = r.usage(t, herdrPiPane)
		if len(doc.Sessions) == 0 {
			t.Fatalf("%.1fs after the process ended usage is\n%s\nwant %s", time.Since(ended).Seconds(), raw, pi.id)
		}
		return doc.shows(pi.id, 2) && doc.Sessions[0].EndedAt != ""
	}) {
		t.Fatalf("30s after the process ended usage is\n%s\nwant %s with both answers' tokens, a cost and ended_at", raw, pi.id)
	}

	// The next agent in the same pane is answered alone, and the one before it
	// does not come back when it ends.
	next := r.startPi(t, "2027-01-01T10-05-00-000Z_next")
	next.answer("stop")
	if !pollUntil(t, 30*time.Second, 100*time.Millisecond, func() bool {
		doc, raw = r.usage(t, herdrPiPane)
		return doc.shows(next.id, 1)
	}) {
		t.Fatalf("30s after the next pi started in the pane usage is\n%s\nwant %s alone", raw, next.id)
	}
	next.exit()
	if !pollUntil(t, 30*time.Second, 100*time.Millisecond, func() bool {
		doc, raw = r.usage(t, herdrPiPane)
		for _, s := range doc.Sessions {
			if s.SessionID == pi.id {
				t.Fatalf("the session before came back:\n%s", raw)
			}
		}
		return doc.shows(next.id, 1) && doc.Sessions[0].EndedAt != ""
	}) {
		t.Fatalf("30s after the next pi ended usage is\n%s\nwant %s with ended_at", raw, next.id)
	}

	if doc, raw = r.usage(t, "w9:p9"); len(doc.Sessions) != 0 || doc.Unavailable["sessions"] == "" {
		t.Errorf("a pane without an agent answers\n%s\nwant no session and the reason", raw)
	}
}

// A herdr server that refuses what the daemon asks is named in the daemon's
// log. Without that line it cannot be told from a pi that is in no pane.
func TestDaemon_LogsAHerdrServerThatRefuses(t *testing.T) {
	r := newHerdrPiRig(t)
	r.herdr.Refuse("invalid_request")
	r.startPi(t, "2027-01-01T10-00-00-000Z_refused")
	const want = `herdr server \"t\" refused pane.list with \"invalid_request\"`
	var log []byte
	if !pollUntil(t, 30*time.Second, 50*time.Millisecond, func() bool {
		log, _ = os.ReadFile(r.daemon.eventsLog())
		return strings.Contains(string(log), want)
	}) {
		t.Errorf("the daemon did not log %s within 30s (%d bytes of log)", want, len(log))
	}
}
