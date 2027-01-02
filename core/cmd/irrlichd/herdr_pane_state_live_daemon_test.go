package main

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
)

// secretWord is in every text of paneStateTranscript and of the hooks these
// tests send, and must never be in a report to herdr.
const secretWord = "xyzzy"

const paneStateTranscript = `{"type":"user","uuid":"11111111-1111-1111-1111-111111111111","timestamp":"2026-08-25T10:33:00.000Z","message":{"role":"user","content":"xyzzy, please"},"cwd":"/tmp/xyzzy","session_id":"session-in-a-pane"}
{"type":"assistant","uuid":"22222222-2222-2222-2222-222222222222","timestamp":"2026-08-25T10:33:10.000Z","message":{"id":"m1","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"On xyzzy."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"echo xyzzy"}}],"usage":{"input_tokens":1000,"output_tokens":200,"cache_read_input_tokens":30,"cache_creation_input_tokens":4}},"session_id":"session-in-a-pane"}
`

const paneStateFailure = `{"type":"assistant","uuid":"33333333-3333-3333-3333-333333333333","timestamp":"2026-08-25T10:33:23.706Z","message":{"role":"assistant","model":"<synthetic>","stop_reason":"stop_sequence","content":[{"type":"text","text":"API Error: xyzzy"}],"usage":{"input_tokens":0,"output_tokens":0}},"error":"xyzzy_error","isApiErrorMessage":true,"apiErrorStatus":529,"session_id":"session-in-a-pane"}
`

// stateRig is a herdrRig whose session is one of Claude Code with a transcript,
// and can be moved from state to state.
type stateRig struct {
	*herdrRig
	transcript string
}

func newStateRig(t *testing.T, granted ...string) *stateRig {
	t.Helper()
	r := &stateRig{herdrRig: newHerdrRig(t, granted...)}
	project := filepath.Join(r.homeDir, ".claude", "projects", "-tmp-xyzzy")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	r.transcript = writeTranscript(t, project, herdrRigSession, paneStateTranscript)
	r.save(func(st *session.SessionState) { st.TranscriptPath = r.transcript })

	store := filesystem.NewPermissionStore(r.stateDir)
	set, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{claudecode.PermissionKeyTranscripts, claudecode.PermissionKeyHooks} {
		set.Put(claudecode.AdapterName, key, permission.StateGranted)
	}
	if err := store.Save(set); err != nil {
		t.Fatal(err)
	}
	return r
}

// hook sends one hook of Claude Code about the session: PermissionRequest makes
// it wait, PostToolUse makes it work.
func (r *stateRig) hook(event string) {
	r.t.Helper()
	body := fmt.Sprintf(`{"hook_event_name":%q,"session_id":%q,"transcript_path":%q,"cwd":"/tmp/xyzzy","tool_name":"Bash","tool_input":{"command":"echo xyzzy"}}`,
		event, herdrRigSession, r.transcript)
	resp, err := http.Post("http://"+r.daemon.addr+claudecode.HookEndpointPath, contentTypeJSON, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		r.t.Fatalf("hook %s: %d", event, resp.StatusCode)
	}
}

// irrTokens are irrlicht's tokens on the pane.
func (r *stateRig) irrTokens() map[string]string {
	tokens := r.server.Tokens(herdrRigPane)
	maps.DeleteFunc(tokens, func(name, _ string) bool { return !strings.HasPrefix(name, session.RefReservedPrefix) })
	return tokens
}

// waitForTokens waits until the pane has want among irrlicht's tokens, and none
// of them when want is nil.
func (r *stateRig) waitForTokens(when string, within time.Duration, want map[string]string) map[string]string {
	r.t.Helper()
	var got map[string]string
	ok := pollUntil(r.t, within, 10*time.Millisecond, func() bool {
		got = r.irrTokens()
		for name, value := range want {
			if got[name] != value {
				return false
			}
		}
		return want != nil || len(got) == 0
	})
	if !ok {
		r.t.Fatalf("%s the pane has %v after %s, want %v", when, got, within, want)
	}
	return got
}

// TestDaemonShowsTheStateOnTheHerdrPane is #2373's second part on a built
// irrlichd: each change is on the pane within two seconds, a burst of them takes
// at most one report a second, the tokens go with the permission and with the
// session, and no report has a word of the session in it.
func TestDaemonShowsTheStateOnTheHerdrPane(t *testing.T) {
	t.Parallel()
	const soon = 2 * time.Second
	r := newStateRig(t, processlifecycle.PermissionKeyPaneState)
	r.server.SetTokens(herdrRigPane, map[string]string{"owner_agent": "builder"})
	r.boot()
	defer r.checkReports() // also when a step fails: what was sent, was sent
	r.waitForTokens("after the start", 15*time.Second, map[string]string{"irr_state": "working", "irr_reason": "", "irr_tokens": "1234"})

	asked := time.Now()
	r.hook("PermissionRequest")
	got := r.waitForTokens("while it asks for a permission", soon, map[string]string{"irr_state": "waiting", "irr_reason": "permission_prompt"})
	since, err := time.Parse(time.RFC3339, got["irr_since"])
	if err != nil || since.Before(asked.Truncate(time.Second)) || since.After(time.Now()) {
		t.Errorf("the session waits since %q, want a time after %s", got["irr_since"], asked.UTC().Format(time.RFC3339))
	}
	r.hook("PostToolUse")
	r.waitForTokens("after the answer", soon, map[string]string{"irr_state": "working", "irr_reason": ""})

	burst := time.Now()
	for range 5 {
		r.hook("PostToolUse")
		r.hook("PermissionRequest")
	}
	took := time.Since(burst)
	r.waitForTokens("after ten changes", soon, map[string]string{"irr_state": "waiting", "irr_reason": "permission_prompt"})
	if took > time.Second {
		t.Logf("the ten changes took %s", took)
	}
	r.hook("PostToolUse")
	r.waitForTokens("after the last answer", soon, map[string]string{"irr_state": "working"})

	appendText(t, r.transcript, paneStateFailure)
	r.waitForTokens("after a failure of a kind of its own", 15*time.Second, map[string]string{"irr_state": "error", "irr_reason": "other"})

	r.answer(processlifecycle.PermissionKeyPaneState, false)
	r.waitForTokens("after the permission was withdrawn", soon, nil)
	r.answer(processlifecycle.PermissionKeyPaneState, true)
	r.waitForTokens("after it was given again", soon, map[string]string{"irr_state": "error"})

	_ = r.agent.Process.Kill()
	r.waitForTokens("after the session ended", 15*time.Second, nil)
	if got := r.server.Tokens(herdrRigPane); got["owner_agent"] != "builder" {
		t.Errorf("the pane has %v, want the other program's token untouched", got)
	}
	r.daemon.shutdown(t)
}

// checkReports goes through every report the server had.
func (r *stateRig) checkReports() {
	r.t.Helper()
	if len(r.server.Reports()) == 0 {
		r.t.Error("the server had no report at all")
	}
	names := []string{"irr_cost_usd", "irr_quota", "irr_quota_reset", "irr_reason", "irr_since", "irr_state", "irr_tokens"}
	var last time.Time
	for _, report := range r.server.Reports() {
		if got := slices.Sorted(maps.Keys(report.Tokens)); !slices.Equal(got, names) {
			r.t.Errorf("a report has the tokens %v, want all of %v", got, names)
		}
		if report.Pane != herdrRigPane || report.Source != processlifecycle.HerdrTokenSource || report.TTL != services.PaneStateTTL {
			r.t.Errorf("a report is for pane %q from %q for %s", report.Pane, report.Source, report.TTL)
		}
		if text := fmt.Sprint(report); strings.Contains(text, secretWord) {
			r.t.Errorf("a report has text of the session in it: %s", text)
		}
		// A little less than the second the daemon pauses, for the way to here.
		if gap := report.At.Sub(last); gap < 900*time.Millisecond {
			r.t.Errorf("two reports to one pane are %s apart, want at least a second", gap)
		}
		last = report.At
	}
}

// TestStateOnThePaneEndsWithTheDaemon kills one daemon, which leaves its tokens
// to herdr's clock, and stops the next one, which takes them along.
func TestStateOnThePaneEndsWithTheDaemon(t *testing.T) {
	t.Parallel()
	r := newStateRig(t, processlifecycle.PermissionKeyPaneState)
	r.boot()
	working := map[string]string{"irr_state": "working"}
	r.waitForTokens("after the start", 15*time.Second, working)
	_ = r.daemon.cmd.Process.Kill()
	<-r.daemon.exited
	r.daemon.stopped = true
	r.waitForTokens("right after the daemon was killed", time.Second, working)
	r.server.Advance(services.PaneStateTTL)
	if got := r.irrTokens(); len(got) != 0 {
		t.Errorf("a minute after the daemon was killed the pane has %v", got)
	}

	r.boot()
	r.waitForTokens("after a new start", 15*time.Second, working)
	r.daemon.shutdown(t)
	if got := r.irrTokens(); len(got) != 0 {
		t.Errorf("after the daemon stopped the pane has %v", got)
	}
}

// TestDaemonWritesNothingToHerdrUnlessGranted moves the session about without
// the permission. A daemon that has it writes within two seconds, which is what
// the first test in this file shows.
func TestDaemonWritesNothingToHerdrUnlessGranted(t *testing.T) {
	for name, granted := range map[string][]string{
		"unanswered": nil, "only the other permission": {processlifecycle.PermissionKeyPaneLabels},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStateRig(t, granted...)
			r.boot()
			requireSessionState(t, r.daemon.addr, herdrRigSession, session.StateWorking)
			r.hook("PermissionRequest")
			requireSessionState(t, r.daemon.addr, herdrRigSession, session.StateWaiting)
			if pollUntil(t, 3*time.Second, 50*time.Millisecond, func() bool { return len(r.server.Reports()) > 0 }) {
				t.Errorf("the daemon reported %v", r.server.Reports())
			}
			r.daemon.shutdown(t)
			if got := r.server.Reports(); len(got) > 0 {
				t.Errorf("the daemon reported %v when it stopped", got)
			}
		})
	}
}

func appendText(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}
