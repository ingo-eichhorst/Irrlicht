// numbers_only_rig_test.go is the fixture of numbers_only_live_daemon_test.go:
// the made-up sessions, the daemon home they run in, and the search for their
// marker words in what the daemon gives out.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/inbound/agents/processlifecycle"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"

	"github.com/gorilla/websocket"
)

// listedWord and openWord start every marker word of the two sessions. They
// have the same length, so both sessions' texts are cut at the same place.
const (
	listedWord = "zqlisted"
	openWord   = "zqopened"
)

// numbersOnlyPrices prices the fixture's model, so that an equal cost in both
// folders is a comparison of two amounts and not of two zeros.
const numbersOnlyPrices = `{"fetched_at":"FETCHED_AT","config":{"version":"remote-v2","last_updated":"2027-01-01","models":{"claude-opus-4-6":{"context_window":200000,"max_output":64000,"family":"anthropic","display_name":"claude-opus-4-6","pricing":{"input_per_mtok":5,"output_per_mtok":25,"cache_read_per_mtok":0.5,"cache_creation_per_mtok":6.25}}}}}`

// The fixture is made up, in the line shapes claudecode's parser reads. Each
// text field has a word of its own, so a leak names the field it came from.
// numbersOnlyOpening is the prompt, and numbersOnlyWorking, in a later pass,
// leaves the turn open with a tool call running.
const numbersOnlyOpening = `{"type":"user","uuid":"u1","timestamp":"T0","cwd":"CWD","sessionId":"SID","message":{"role":"user","content":"Please look at MARK-prompt now"}}
{"type":"ai-title","aiTitle":"Fix MARK-title","sessionId":"SID"}
`

const numbersOnlyWorking = `{"type":"assistant","uuid":"a1","timestamp":"T1","cwd":"CWD","sessionId":"SID","message":{"id":"m1","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"Started on MARK-progress. <!-- {\"marker\":\"irrlicht-summary\",\"summary\":\"Repair MARK-summary\"} --> <!-- {\"marker\":\"irrlicht-eta\",\"total_rounds\":4,\"completed_rounds\":1,\"risk\":\"MARK-risk\"} -->"},{"type":"tool_use","id":"t1","name":"TaskCreate","input":{"subject":"Read MARK-subject","description":"Study MARK-description","activeForm":"Reading MARK-active"}}],"stop_reason":"tool_use","usage":{"input_tokens":1000,"output_tokens":200,"cache_read_input_tokens":300,"cache_creation_input_tokens":400}}}
{"type":"user","uuid":"u2","timestamp":"T2","cwd":"CWD","sessionId":"SID","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"Task #1 created successfully: Read MARK-subject"}]},"toolUseResult":{"task":{"id":"1","subject":"Read MARK-subject"}}}
{"type":"assistant","uuid":"a2","timestamp":"T3","cwd":"CWD","sessionId":"SID","message":{"id":"m2","role":"assistant","model":"claude-opus-4-6","content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"echo MARK-command","description":"Print MARK-input"}}],"stop_reason":"tool_use","usage":{"input_tokens":50,"output_tokens":20}}}
`

// numbersOnlyAsks ends the turn on a question, numbersOnlyFails on a provider
// error and numbersOnlyEnds on neither. Each follows numbersOnlyWorking.
const (
	numbersOnlyEnds = `{"type":"user","uuid":"u3","timestamp":"T4","cwd":"CWD","sessionId":"SID","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"MARK-output"}]}}
{"type":"assistant","uuid":"a3","timestamp":"T5","cwd":"CWD","sessionId":"SID","message":{"id":"m3","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"The MARK-answer is done."}],"stop_reason":"end_turn","usage":{"input_tokens":60,"output_tokens":30}}}
{"type":"system","subtype":"turn_duration","uuid":"s1","timestamp":"T6","cwd":"CWD","sessionId":"SID","durationMs":4000}
`
	numbersOnlyAsks = `{"type":"user","uuid":"u3","timestamp":"T4","cwd":"CWD","sessionId":"SID","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"MARK-output"}]}}
{"type":"assistant","uuid":"a3","timestamp":"T5","cwd":"CWD","sessionId":"SID","message":{"id":"m3","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"The MARK-answer is done. Should I delete MARK-question?"}],"stop_reason":"end_turn","usage":{"input_tokens":60,"output_tokens":30}}}
{"type":"system","subtype":"turn_duration","uuid":"s1","timestamp":"T6","cwd":"CWD","sessionId":"SID","durationMs":4000}
`
	numbersOnlyFails = `{"type":"user","uuid":"u3","timestamp":"T4","cwd":"CWD","sessionId":"SID","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"MARK-output"}]}}
{"type":"assistant","uuid":"a3","timestamp":"T5","cwd":"CWD","sessionId":"SID","message":{"id":"m3","role":"assistant","model":"<synthetic>","stop_reason":"stop_sequence","content":[{"type":"text","text":"API Error: Overloaded while reading MARK-failure"}],"usage":{"input_tokens":0,"output_tokens":0}},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":529}
`
)

// numbersOnlySession is one made-up session of the fixture.
type numbersOnlySession struct {
	id, word, cwd, transcript string
}

// text fills one part of the fixture in for s. Times are relative to start, so
// both folders get the same ones.
func (s numbersOnlySession) text(part string, start time.Time) string {
	r := []string{"MARK", s.word, "CWD", s.cwd, "SID", s.id}
	for i := range 7 {
		r = append(r, fmt.Sprintf(`"T%d"`, i), `"`+start.Add(time.Duration(i)*time.Second).UTC().Format("2006-01-02T15:04:05.000Z")+`"`)
	}
	return strings.NewReplacer(r...).Replace(part)
}

func (s numbersOnlySession) append(t *testing.T, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(s.transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	appendLine(t, s.transcript, strings.TrimSuffix(text, "\n"))
}

// numbersOnlyRig is one daemon home with a listed and an open folder.
type numbersOnlyRig struct {
	bin, homeDir, stateDir string
	// Each is the two sessions of one ending, the listed one first.
	asks, fails, ends [2]numbersOnlySession
	env               []string
}

func newNumbersOnlyRig(t *testing.T) *numbersOnlyRig {
	t.Helper()
	// The daemon compares file identity, but the transcript has to name the
	// folder the way an agent would: resolved.
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &numbersOnlyRig{bin: buildIrrlichd(t), homeDir: shortTempDir(t), stateDir: shortTempDir(t)}
	pair := func(app, number string) [2]numbersOnlySession {
		var out [2]numbersOnlySession
		for i, f := range []struct{ dir, word, id string }{{"listed", listedWord, "a"}, {"opened", openWord, "b"}} {
			cwd := filepath.Join(work, f.dir, app)
			if err := os.MkdirAll(cwd, 0o755); err != nil {
				t.Fatal(err)
			}
			id := fmt.Sprintf("2372%s000-0000-4000-8000-00000000%s", f.id, number)
			out[i] = numbersOnlySession{id: id, word: f.word, cwd: cwd,
				transcript: filepath.Join(r.homeDir, ".claude", "projects", "-"+f.dir+"-"+app, id+".jsonl")}
		}
		return out
	}
	r.asks, r.fails, r.ends = pair("app", "0001"), pair("app", "0002"), pair("ended", "0003")

	// A daemon that starts without ~/.claude waits for a new entry in the home
	// and looks once for ~/.claude/projects. When the two are made one after the
	// other, that look can come between them, and no session is seen any more.
	if err := os.MkdirAll(filepath.Join(r.homeDir, ".claude", "projects"), 0o755); err != nil {
		t.Fatal(err)
	}

	consent := permission.Set{}
	for _, key := range []string{claudecode.PermissionKeyTranscripts, claudecode.PermissionKeyHooks, claudecode.PermissionKeyStatusline} {
		consent.Put(claudecode.AdapterName, key, permission.StateGranted)
	}
	consent.Put(claudecode.AccountName, claudecode.PermissionKeyAccount, permission.StateGranted)
	consent.Put(processlifecycle.LauncherName, processlifecycle.PermissionKeyLauncherEnv, permission.StateGranted)
	consent.Put(processlifecycle.HerdrName, processlifecycle.PermissionKeyPaneLabels, permission.StateGranted)
	consent.Put(processlifecycle.HerdrName, processlifecycle.PermissionKeyPaneState, permission.StateGranted)
	if err := filesystem.NewPermissionStore(r.stateDir).Save(consent); err != nil {
		t.Fatal(err)
	}
	r.logIn(t)
	prices := filepath.Join(r.stateDir, "prices.json")
	body := strings.Replace(numbersOnlyPrices, "FETCHED_AT", time.Now().UTC().Format(time.RFC3339), 1)
	if err := os.WriteFile(prices, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	r.env = []string{"IRRLICHT_MODEL_CAPACITY_CACHE=" + prices, "IRRLICHT_RECORD=1",
		"PATH=" + fakeClaudeCLIDir(t) + string(os.PathListSeparator) + os.Getenv("PATH")}
	return r
}

// list turns numbers-only mode on for the listed folder.
func (r *numbersOnlyRig) list(t *testing.T) {
	t.Helper()
	body, err := json.Marshal(map[string][]string{"numbers_only_folders": {filepath.Dir(r.asks[0].cwd)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.stateDir, filesystem.PrivacyFile), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *numbersOnlyRig) all() []numbersOnlySession {
	return append(r.asks[:], r.fails[:]...)
}

// outputs collects what the daemon gave out, by the name of the output.
type outputs map[string]*bytes.Buffer

func (o outputs) add(name string, data []byte) {
	if o[name] == nil {
		o[name] = &bytes.Buffer{}
	}
	o[name].Write(data)
	o[name].WriteByte('\n')
}

// words lists the distinct marker words starting with word, per output.
func (o outputs) words(word string) map[string][]string {
	re := regexp.MustCompile(word + `-[a-z]+`)
	found := map[string][]string{}
	for name, buf := range o {
		hits := re.FindAllString(buf.String(), -1)
		if len(hits) == 0 && strings.Contains(buf.String(), word) {
			hits = []string{word} // cut in the middle of a word
		}
		if len(hits) > 0 {
			slices.Sort(hits)
			found[name] = slices.Compact(hits)
		}
	}
	return found
}

// collectRoutes reads every GET route that answers with session data, and the
// diagnostics bundle file by file.
func (o outputs) collectRoutes(t *testing.T, addr string) {
	t.Helper()
	for _, path := range []string{
		"/state", "/api/v1/sessions", "/api/v1/agents", "/api/v1/permissions", "/api/v1/relay/publish", "/api/v1/plan-prices",
		"/api/v1/sessions?include=finished_subagents&include=finished_sessions",
		"/api/v1/history?range=day&by_machine=1", "/api/v1/history?range=day&cost_basis=plan", "/api/v1/history?range=day&chart=plans",
		"/api/v1/sessions?ref=" + paneLabel + ":" + paneOwner, "/api/v1/history?range=day&ref=" + paneLabel + ":" + paneOwner,
		"/api/v1/history?range=day", "/api/v1/history?range=day&chart=agents", "/api/v1/history?range=day&chart=yield",
		"/api/v1/history?range=day&chart=autonomy", "/api/v1/history?range=day&chart=activity",
	} {
		o.add("GET "+path, httpGetBody(t, "http://"+addr+path))
	}
	for name, data := range readBundleEntries(t, httpGetBody(t, "http://"+addr+"/debug/bundle")) {
		o.add("bundle "+name, data)
	}
}

// collectFiles reads every file below the daemon's two homes, except the
// agent's own transcripts and process files: those are the input. A file that is gone between the
// listing and the read is left out: a running daemon writes each stored file
// under a temporary name first and then renames it.
func (o outputs) collectFiles(t *testing.T, r *numbersOnlyRig) {
	t.Helper()
	for _, root := range []string{r.homeDir, r.stateDir} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) && path != root {
				return nil
			}
			if err != nil {
				return err
			}
			if dir := filepath.Dir(path); d.IsDir() && dir == filepath.Join(r.homeDir, ".claude") {
				return filepath.SkipDir
			}
			if !d.Type().IsRegular() {
				return nil
			}
			data, err := os.ReadFile(path)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(filepath.Dir(root), path)
			o.add("file "+rel[strings.IndexByte(rel, filepath.Separator)+1:], data)
			return nil
		})
		if err != nil {
			t.Fatalf("search %s: %v", root, err)
		}
	}
}

func httpGetBody(t *testing.T, url string) []byte {
	t.Helper()
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	return body
}

// postClaudeHook delivers one hook and fails on any answer but 200.
func postClaudeHook(t *testing.T, addr string, s numbersOnlySession, fields map[string]any) {
	t.Helper()
	fields["session_id"], fields["transcript_path"], fields["cwd"] = s.id, s.transcript, s.cwd
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post("http://"+addr+claudecode.HookEndpointPath, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post hook: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hook %v answered %d", fields["hook_event_name"], resp.StatusCode)
	}
}

// syncBuffer is a buffer two goroutines may use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// recordStream writes every WebSocket message to the returned buffer until the
// daemon closes the connection.
func recordStream(t *testing.T, addr string) *syncBuffer {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws://"+addr+"/api/v1/sessions/stream", nil)
	if err != nil {
		t.Fatalf("connect the stream: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	out := &syncBuffer{}
	go func() {
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			_, _ = out.Write(append(msg, '\n'))
		}
	}()
	return out
}

// waitForRow polls the sessions route until ok accepts s's row.
func waitForRow(t *testing.T, addr string, s numbersOnlySession, what string, ok func(row map[string]any) bool) map[string]any {
	t.Helper()
	var row map[string]any
	if !pollUntil(t, 20*time.Second, 50*time.Millisecond, func() bool {
		row = liveSessionRow(t, addr, s.id)
		return row != nil && ok(row)
	}) {
		got, _ := json.Marshal(row)
		t.Fatalf("session of %s never reached: %s\nlast row: %s", s.word, what, got)
	}
	return row
}

func rowMetrics(row map[string]any) map[string]any {
	m, _ := row["metrics"].(map[string]any)
	return m
}

func hasState(want string) func(map[string]any) bool {
	return func(row map[string]any) bool { return row["state"] == want && rowMetrics(row) != nil }
}

// numbersOf returns a row without the fields that may differ between the two
// folders: what identifies the session, the clock, and the conversation's text.
func numbersOf(row map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range row {
		switch k {
		case "session_id", "cwd", "transcript_path", "project_name", "first_seen", "updated_at",
			"event_count", "waiting_start_time", "autonomy_span_start", "autonomy_span_pending_end", "numbers_only", "metrics",
			"account_binding":
		default:
			out[k] = v
		}
	}
	for k, v := range rowMetrics(row) {
		switch k {
		case "session_title", "task_summary", "intent_headline", "question_headline", "last_assistant_text",
			"last_text_asks", "task_completion_eta":
			continue
		case "tasks":
			for _, task := range v.([]any) {
				for _, text := range []string{"subject", "description", "active_form"} {
					delete(task.(map[string]any), text)
				}
			}
		case "session_error":
			delete(v.(map[string]any), "message")
		case "task_estimate":
			delete(v.(map[string]any), "risk")
		case "rate_limit":
			delete(v.(map[string]any), "sampled_at")
		}
		out["metrics."+k] = v
	}
	return out
}

func requireSameNumbers(t *testing.T, when string, listed, open map[string]any) {
	t.Helper()
	a, b := numbersOf(listed), numbersOf(open)
	if !reflect.DeepEqual(a, b) {
		x, _ := json.MarshalIndent(a, "", " ")
		y, _ := json.MarshalIndent(b, "", " ")
		t.Errorf("%s: the listed folder's session differs from the open one's\nlisted: %s\nopen: %s", when, x, y)
	}
	if c, _ := rowMetrics(open)["estimated_cost_usd"].(float64); c <= 0 {
		t.Errorf("%s: the open session has no cost, so equal costs prove nothing", when)
	}
}

// settle runs the asking pair in d until both wait on their question.
func (r *numbersOnlyRig) settle(t *testing.T, d *smokeDaemon) {
	t.Helper()
	start := time.Now().Add(-10 * time.Second)
	for _, s := range r.asks {
		s.append(t, s.text(numbersOnlyOpening+numbersOnlyWorking+numbersOnlyAsks, start))
		waitForRow(t, d.addr, s, "waiting", hasState(session.StateWaiting))
	}
}

// wordsOnDisk searches the stored sessions and ledgers. Logs and recordings
// are left out: they are not rewritten when a folder is listed later.
func (r *numbersOnlyRig) wordsOnDisk(t *testing.T, word string) map[string][]string {
	t.Helper()
	out := outputs{}
	out.collectFiles(t, r)
	found := map[string][]string{}
	for name, words := range out.words(word) {
		if strings.HasPrefix(name, "file instances/") || strings.HasPrefix(name, "file sessions/") {
			found[name] = words
		}
	}
	return found
}

// diagnose runs irrlichd --diagnose, which reads the stored files with no daemon
// running, and returns the bundle's files.
func (r *numbersOnlyRig) diagnose(t *testing.T) outputs {
	t.Helper()
	cmd := exec.Command(r.bin, "--diagnose")
	cmd.Dir = t.TempDir()
	cmd.Env = append(sanitizedChildEnv(r.homeDir, r.stateDir), r.env...)
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("irrlichd --diagnose: %v\n%s", err, msg)
	}
	data, err := os.ReadFile(filepath.Join(cmd.Dir, "irrlicht-diag.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	out := outputs{}
	for name, data := range readBundleEntries(t, data) {
		out.add("bundle "+name, data)
	}
	return out
}
