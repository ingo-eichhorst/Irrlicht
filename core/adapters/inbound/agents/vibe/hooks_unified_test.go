package vibe

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/internal/contracttesting"
	"irrlicht/core/pkg/tailer"
)

// Vibe 3.x's post_agent hook names the session's FOLDER, <save_dir>/unified/<id>,
// as its transcript_path, not a file (#2189). The bodies below are two measured
// Vibe 3.1.5 post_agent payloads from one subagent turn, captured on 2026-11-30
// by the orchestrator and scrubbed of local paths: the subagent's own hook
// (post_agent-child.json, fired at 04:49:50 while the parent's turn still ran)
// and the parent's (post_agent-parent.json, 04:49:54).
const hookFixtureDir = "testdata/vibe-3.1.5-subagent/hooks"

// saveDirPlaceholder is what the scrub put in place of the capture's
// <VIBE_HOME>/logs/session.
const saveDirPlaceholder = "<SAVE_DIR>"

// hookFixture names one measured body in hookFixtureDir.
type hookFixture string

const (
	parentBody hookFixture = "post_agent-parent.json"
	childBody  hookFixture = "post_agent-child.json"
)

// measuredHookBody reads a measured post_agent body and points its
// transcript_path at folder. It first checks the one property of the capture
// these tests rest on: Vibe named unified/<session_id> as the transcript path.
func measuredHookBody(t *testing.T, fixture hookFixture, folder string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(hookFixtureDir, string(fixture)))
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("%s: %v", fixture, err)
	}
	id, _ := body["session_id"].(string)
	if got, want := body["transcript_path"], saveDirPlaceholder+"/unified/"+id; got != want {
		t.Fatalf("%s: transcript_path = %v, want %q — the fixture no longer shows Vibe naming the session's folder", fixture, got, want)
	}
	body["transcript_path"] = folder
	out, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// The two session IDs of the measured capture.
const (
	measuredParentID = "3c53f235-2558-1fcc-5cb8-2061bf37a916"
	measuredChildID  = "child-51dcb0ede879714065413aa2"
)

// writeUnifiedStore lays down <parent>/<name>/journal/ with one
// one-line segment per name in segs, and returns the store's folder and the
// path of its last segment ("" when segs is empty).
func writeUnifiedStore(t *testing.T, parent, name string, segs ...string) (folder, newest string) {
	t.Helper()
	folder = filepath.Join(parent, name)
	journal := filepath.Join(folder, "journal")
	if err := os.MkdirAll(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, seg := range segs {
		newest = filepath.Join(journal, seg+".jsonl")
		if err := os.WriteFile(newest, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return folder, newest
}

type receiverUnderTest struct {
	handler hookjson.HookHandler
	target  *mockTarget
	log     *contracttesting.RecordingLogger
}

// postMeasured builds a fully granted receiver over the production confiner,
// with a logger whose lines the test can read, and posts the measured body
// fixture naming folder. It requires the 200 every outcome here answers with.
func postMeasured(t *testing.T, fixture hookFixture, folder string) receiverUnderTest {
	t.Helper()
	h := receiverUnderTest{target: &mockTarget{}, log: &contracttesting.RecordingLogger{}}
	h.handler = NewHookHandler(h.target, keyedGate{PermissionKeyHooks: true, PermissionKeyTranscripts: true}, h.log)
	if rec := post(t, h.handler, measuredHookBody(t, fixture, folder)); rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	return h
}

// assertDroppedQuietly requires that nothing was dispatched, logged at error
// level or counted as a refusal: what a legitimate body this adapter has
// nothing to dispatch for gets.
func (h receiverUnderTest) assertDroppedQuietly(t *testing.T) {
	t.Helper()
	if stops := h.target.stops(); len(stops) != 0 {
		t.Errorf("dispatched %+v, want nothing — neither the child nor the parent", stops)
	}
	if errs := h.log.Errors(); len(errs) != 0 {
		t.Errorf("logged %d error(s), want none: %v", len(errs), errs)
	}
	if got := h.handler.Confiner.Rejections(); len(got) != 0 {
		t.Errorf("counted rejections %v, want none", got)
	}
}

// TestPostAgentHook_A3xSessionFolderDispatchesUnderItsID is the defect test
// for #2189, the inversion of the lock #2171 left, which pinned the refusal
// and is removed by this change: the measured
// 3.1.5 parent body, whose transcript_path is unified/<id>, reaches
// HandleStopHook exactly once, under <id>, with the session's newest journal
// segment as the transcript. Seen red before the fix: the receiver refused the
// folder as wrong_suffix and dispatched nothing. What it hands on of the
// answer is TestPostAgentHook_3xAnswerTextReachesTheTarget's.
func TestPostAgentHook_A3xSessionFolderDispatchesUnderItsID(t *testing.T) {
	root := vibeSessionRoot(t)
	folder, newest := writeUnifiedStore(t, filepath.Join(root, "unified"), measuredParentID,
		"0000000000000015", "0000000000000060")

	h := postMeasured(t, parentBody, folder)

	stops := h.target.stops()
	if len(stops) != 1 {
		t.Fatalf("HandleStopHook called %d times, want 1 (errors logged: %v)", len(stops), h.log.Errors())
	}
	if got := stops[0]; got.sessionID != measuredParentID || got.transcriptPath != newest {
		t.Errorf("dispatch = %+v, want session %s on its newest segment %s", got, measuredParentID, newest)
	}
	if errs := h.log.Errors(); len(errs) != 0 {
		t.Errorf("a 3.x session folder logged %d error(s): %v", len(errs), errs)
	}
}

// TestPostAgentHook_3xAnswerTextReachesTheTarget is a defect test (#2334): Vibe
// 3's body carries the turn's answer as response_text, and the target gets it
// with the verdict whether it asks the user something. Without it a turn that
// ended on a question showed ready until the journal's record of the answer was
// read, which Vibe writes only after the hook. The first case is the measured
// body unchanged; the others replace its answer. Seen red before the fix: no
// text and no cue in any case.
func TestPostAgentHook_3xAnswerTextReachesTheTarget(t *testing.T) {
	root := vibeSessionRoot(t)
	folder, _ := writeUnifiedStore(t, filepath.Join(root, "unified"), measuredParentID, "0000000000000001")
	long := strings.Repeat("One more line of the answer. ", 100) + "Which file should I change?"

	for _, tc := range []struct {
		name    string
		answer  string // empty leaves the measured answer
		wantCue bool
	}{
		{name: "the measured answer"},
		{name: "a question", answer: "Which file should I change?", wantCue: true},
		{name: "a question after a long answer", answer: long, wantCue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, answer := parentBodyAnswering(t, folder, tc.answer)
			h, target := newReceiver(t)
			if rec := post(t, h, body); rec.Code != http.StatusOK {
				t.Errorf("status = %d, want 200", rec.Code)
			}
			stops := target.stops()
			if len(stops) != 1 {
				t.Fatalf("HandleStopHook called %d times, want 1", len(stops))
			}
			want := tailer.TruncateAssistantText(answer)
			if got := stops[0]; got.lastAssistantText != want || got.waitingCue != tc.wantCue {
				t.Errorf("text = %q, cue = %v; want %q, %v", got.lastAssistantText, got.waitingCue, want, tc.wantCue)
			}
		})
	}
}

// parentBodyAnswering is the measured parent body naming folder, with answer in
// place of its response_text unless answer is empty. It returns the body and the
// response_text it carries.
func parentBodyAnswering(t *testing.T, folder, answer string) (body, responseText string) {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(measuredHookBody(t, parentBody, folder)), &fields); err != nil {
		t.Fatal(err)
	}
	if answer != "" {
		fields["response_text"] = answer
	}
	responseText, _ = fields["response_text"].(string)
	if responseText == "" {
		t.Fatal("the measured body holds no response_text")
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), responseText
}

// TestPostAgentHook_A3xSubagentFolderIsDroppedQuietly is a defect test for
// #2189, built from the measured subagent body: a subagent's turn fires
// post_agent too (three child bodies across two delegating sessions on 3.1.5,
// 2026-11-30), naming its own store, unified/child-<24 hex>, while the
// parent's turn is still running. A child store is not a session
// (transcript.VibeUnifiedSessionDir, #2188), so the hook is dropped with a
// 200: not dispatched under the child's ID, and not under the parent's either,
// which would mark the parent ready mid-turn. It is legitimate Vibe traffic,
// so it is dropped without an error line or a counted rejection. Seen red
// before the fix: the receiver refused the folder as wrong_suffix and logged
// an error for every subagent turn.
func TestPostAgentHook_A3xSubagentFolderIsDroppedQuietly(t *testing.T) {
	root := vibeSessionRoot(t)
	unified := filepath.Join(root, "unified")
	writeUnifiedStore(t, unified, measuredParentID, "0000000000000027")
	child, _ := writeUnifiedStore(t, unified, measuredChildID, "0000000000000037")

	postMeasured(t, childBody, child).assertDroppedQuietly(t)
}

// TestPostAgentHook_A3xFolderWithNoSegmentIsDroppedQuietly pins the triage's
// rule for a session folder whose journal holds no segment: a 200 and no
// dispatch, as for any path this adapter does not own, since there is no
// transcript to name. Seen red before the fix for the same reason as the two
// tests above: the folder was refused as wrong_suffix, with an error line.
func TestPostAgentHook_A3xFolderWithNoSegmentIsDroppedQuietly(t *testing.T) {
	root := vibeSessionRoot(t)
	folder, _ := writeUnifiedStore(t, filepath.Join(root, "unified"), measuredParentID)

	postMeasured(t, parentBody, folder).assertDroppedQuietly(t)
}

// assertFolderRefused posts the measured parent body naming posted, and
// requires no dispatch and exactly one refusal by the confiner's directory
// mode: counted under reason, and logged naming posted.
func assertFolderRefused(t *testing.T, posted string, reason hookjson.RejectReason) {
	t.Helper()
	h := postMeasured(t, parentBody, posted)

	if stops := h.target.stops(); len(stops) != 0 {
		t.Errorf("dispatched %+v, want nothing", stops)
	}
	if got := h.handler.Confiner.Rejections(); len(got) != 1 || got[reason] != 1 {
		t.Errorf("rejections = %v, want one %s", got, reason)
	}
	want := fmt.Sprintf("rejected hook transcript_path %q: %s", posted, reason)
	if errs := h.log.Errors(); len(errs) != 1 || errs[0] != want {
		t.Errorf("errors logged = %q, want exactly %q", errs, want)
	}
}

// TestPostAgentHook_A3xFolderRefusals pins two of the triage's four refusals
// for a 3.x folder (#2189) with their reason and log line. The other two, a
// folder outside the root and a parent traversal, are obligations of the
// shared contract, which TestHookPathConfined_SessionFolder runs on folders.
// The contract's symlink obligation plants its link outside unified/: with the
// folder left unresolved (the fixture's second mutation) that case stayed
// green while this one dispatched the outside segment, so the symlinked folder
// is pinned here, under unified/. Both folders hold a journal segment, so that
// a receiver accepting either would have something to dispatch.
func TestPostAgentHook_A3xFolderRefusals(t *testing.T) {
	t.Run("a symlinked folder", func(t *testing.T) {
		root := vibeSessionRoot(t)
		outside, _ := writeUnifiedStore(t, filepath.Join(t.TempDir(), "unified"), measuredParentID, "0000000000000015")
		unified := filepath.Join(root, "unified")
		if err := os.MkdirAll(unified, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(unified, measuredParentID)
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		assertFolderRefused(t, link, hookjson.RejectEscapesRoot)
	})
	t.Run("a folder not under unified", func(t *testing.T) {
		root := vibeSessionRoot(t)
		folder, _ := writeUnifiedStore(t, root, measuredParentID, "0000000000000015")
		assertFolderRefused(t, folder, hookjson.RejectWrongDirectory)
	})
}

// TestPostAgentHook_A3xJournalSymlinkOutOfTheFolderIsRefused pins the listing
// rule (#2189 review): the folder is a real session folder in the tree, but
// its journal/ is a symlink to a directory outside it, holding a segment. The
// journal is opened beneath the folder, so the link is not followed and the
// outside directory is never listed: nothing is dispatched, and one error line
// names the folder and os.Root's refusal. The confiner never sees the journal,
// so it counts nothing.
func TestPostAgentHook_A3xJournalSymlinkOutOfTheFolderIsRefused(t *testing.T) {
	root := vibeSessionRoot(t)
	folder := filepath.Join(root, "unified", measuredParentID)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideJournal := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideJournal, "0000000000000015.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideJournal, filepath.Join(folder, "journal")); err != nil {
		t.Fatal(err)
	}

	h := postMeasured(t, parentBody, folder)

	if stops := h.target.stops(); len(stops) != 0 {
		t.Errorf("dispatched %+v, want nothing", stops)
	}
	errs := h.log.Errors()
	namesTheEscape := len(errs) == 1 && strings.Contains(errs[0], fmt.Sprintf("%q", folder)) &&
		strings.Contains(errs[0], "path escapes from parent")
	if !namesTheEscape {
		t.Errorf("errors logged = %q, want one naming %s and the escape", errs, folder)
	}
}

// TestNewestSegmentName_PicksTheGreatestNameInAnyOrder pins that the newest
// segment is the greatest segment name, not the last entry: an *os.File's
// ReadDir, which the hook receiver lists the journal with, does not sort.
func TestNewestSegmentName_PicksTheGreatestNameInAnyOrder(t *testing.T) {
	entries := []os.DirEntry{
		fakeEntry{"0000000000000060.jsonl", 0},
		fakeEntry{"0000000000000099.jsonl", fs.ModeSymlink}, // not a regular file
		fakeEntry{"meta.json", 0},
		fakeEntry{"0000000000000101.jsonl", 0},
		fakeEntry{"0000000000000015.jsonl", 0},
	}
	if got := newestSegmentName(entries); got != "0000000000000101.jsonl" {
		t.Errorf("newestSegmentName = %q, want 0000000000000101.jsonl", got)
	}
	if got := newestSegmentName(entries[1:3]); got != "" {
		t.Errorf("newestSegmentName(no regular segment) = %q, want \"\"", got)
	}
}

// fakeEntry is an os.DirEntry with a name and a type, nothing else.
type fakeEntry struct {
	name string
	mode fs.FileMode
}

func (e fakeEntry) Name() string               { return e.name }
func (e fakeEntry) IsDir() bool                { return e.mode.IsDir() }
func (e fakeEntry) Type() fs.FileMode          { return e.mode.Type() }
func (e fakeEntry) Info() (fs.FileInfo, error) { return nil, fs.ErrInvalid }
