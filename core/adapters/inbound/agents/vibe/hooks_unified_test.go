package vibe

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents/hookjson"
	"irrlicht/core/internal/contracttesting"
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

// measuredHookBody reads a measured post_agent body and points its
// transcript_path at folder. It first checks the one property of the capture
// these tests rest on: Vibe named unified/<session_id> as the transcript path.
func measuredHookBody(t *testing.T, name, folder string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(hookFixtureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	id, _ := body["session_id"].(string)
	if got, want := body["transcript_path"], saveDirPlaceholder+"/unified/"+id; got != want {
		t.Fatalf("%s: transcript_path = %v, want %q — the fixture no longer shows Vibe naming the session's folder", name, got, want)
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

// unifiedReceiver builds a fully granted receiver over the production
// confiner, with a logger whose lines the test can read.
func unifiedReceiver() (h receiverUnderTest) {
	h.target = &mockTarget{}
	h.log = &contracttesting.RecordingLogger{}
	h.handler = NewHookHandler(h.target, keyedGate{PermissionKeyHooks: true, PermissionKeyTranscripts: true}, h.log)
	return h
}

type receiverUnderTest struct {
	handler hookjson.HookHandler
	target  *mockTarget
	log     *contracttesting.RecordingLogger
}

// TestPostAgentHook_A3xSessionFolderDispatchesUnderItsID is the defect test
// for #2189, the inversion of the lock #2171 left
// (TestPostAgentHook_A3xSessionDirectoryIsRefusedNotDispatched): the measured
// 3.1.5 parent body, whose transcript_path is unified/<id>, reaches
// HandleStopHook exactly once, under <id>, with the session's newest journal
// segment as the transcript, no text and no cue. Seen red before the fix: the
// receiver refused the folder as wrong_suffix and dispatched nothing.
func TestPostAgentHook_A3xSessionFolderDispatchesUnderItsID(t *testing.T) {
	root := vibeSessionRoot(t)
	folder, newest := writeUnifiedStore(t, filepath.Join(root, "unified"), measuredParentID,
		"0000000000000015", "0000000000000060")
	h := unifiedReceiver()

	rec := post(t, h.handler, measuredHookBody(t, "post_agent-parent.json", folder))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	stops := h.target.stops()
	if len(stops) != 1 {
		t.Fatalf("HandleStopHook called %d times, want 1 (errors logged: %v)", len(stops), h.log.Errors())
	}
	if got := stops[0]; got.sessionID != measuredParentID || got.transcriptPath != newest ||
		got.lastAssistantText != "" || got.waitingCue {
		t.Errorf("dispatch = %+v, want session %s, the newest segment %s, no text and no cue",
			got, measuredParentID, newest)
	}
	if errs := h.log.Errors(); len(errs) != 0 {
		t.Errorf("a 3.x session folder logged %d error(s): %v", len(errs), errs)
	}
}

// TestPostAgentHook_A3xSubagentFolderIsDroppedQuietly is a defect test for
// #2189, built from the measured subagent body: a subagent's turn fires
// post_agent too (three child bodies across two delegating sessions on 3.1.5,
// 2026-11-30), naming its own store, unified/child-<24 hex>, while the
// parent's turn is still running. A child
// store is not a session (transcript.VibeUnifiedSessionDir, #2188), so the
// hook is dropped with a 200: not dispatched under the child's ID, and not
// under the parent's either, which would mark the parent ready mid-turn. It is
// legitimate Vibe traffic, so it is dropped without an error line or a counted
// rejection. Seen red before the fix: the receiver refused the folder as
// wrong_suffix and logged an error for every subagent turn.
func TestPostAgentHook_A3xSubagentFolderIsDroppedQuietly(t *testing.T) {
	root := vibeSessionRoot(t)
	unified := filepath.Join(root, "unified")
	writeUnifiedStore(t, unified, measuredParentID, "0000000000000027")
	child, _ := writeUnifiedStore(t, unified, measuredChildID, "0000000000000037")
	h := unifiedReceiver()

	rec := post(t, h.handler, measuredHookBody(t, "post_agent-child.json", child))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if stops := h.target.stops(); len(stops) != 0 {
		t.Errorf("a subagent's post_agent dispatched %+v, want nothing — neither the child nor the parent", stops)
	}
	if errs := h.log.Errors(); len(errs) != 0 {
		t.Errorf("a subagent's post_agent logged %d error(s), want none: %v", len(errs), errs)
	}
	if got := h.handler.Confiner.Rejections(); len(got) != 0 {
		t.Errorf("a subagent's post_agent counted rejections %v, want none", got)
	}
}

// TestPostAgentHook_A3xFolderWithNoSegmentIsDroppedQuietly pins the triage's
// rule for a session folder whose journal holds no segment: a 200 and no
// dispatch, as for any path this adapter does not own, since there is no
// transcript to name. Seen red before the fix for the same reason as the two
// tests above: the folder was refused as wrong_suffix, with an error line.
func TestPostAgentHook_A3xFolderWithNoSegmentIsDroppedQuietly(t *testing.T) {
	root := vibeSessionRoot(t)
	folder, _ := writeUnifiedStore(t, filepath.Join(root, "unified"), measuredParentID)
	h := unifiedReceiver()

	rec := post(t, h.handler, measuredHookBody(t, "post_agent-parent.json", folder))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if stops := h.target.stops(); len(stops) != 0 {
		t.Errorf("a folder with no segment dispatched %+v, want nothing", stops)
	}
	if errs := h.log.Errors(); len(errs) != 0 {
		t.Errorf("a folder with no segment logged %d error(s), want none: %v", len(errs), errs)
	}
	if got := h.handler.Confiner.Rejections(); len(got) != 0 {
		t.Errorf("a folder with no segment counted rejections %v, want none", got)
	}
}

// assertFolderRefused posts the measured parent body naming posted, and
// requires a 200, no dispatch, and exactly one refusal: counted under reason
// and logged naming refused. Naming the refused path tells the two checks a
// 3.x hook goes through apart — the folder's confinement, and the
// confinement of the segment found in it — so a test of one cannot be passed
// by the other.
func assertFolderRefused(t *testing.T, posted, refused string, reason hookjson.RejectReason) {
	t.Helper()
	h := unifiedReceiver()

	rec := post(t, h.handler, measuredHookBody(t, "post_agent-parent.json", posted))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if stops := h.target.stops(); len(stops) != 0 {
		t.Errorf("dispatched %+v, want nothing", stops)
	}
	if got := h.handler.Confiner.Rejections(); len(got) != 1 || got[reason] != 1 {
		t.Errorf("rejections = %v, want one %s", got, reason)
	}
	want := fmt.Sprintf("rejected hook transcript_path %q: %s", refused, reason)
	if errs := h.log.Errors(); len(errs) != 1 || errs[0] != want {
		t.Errorf("errors logged = %q, want exactly %q", errs, want)
	}
}

// TestPostAgentHook_A3xFolderEscapesAreRefused pins the four refusals the
// triage names for a 3.x folder (#2189), each at the folder check. Each
// outside folder holds a journal segment, so that with the folder check
// loosened the segment check refuses instead, naming the segment, which
// assertFolderRefused tells apart: tools/lib/vibe-hook-folder-mutations_test.sh
// loosens the folder check and requires these to go red.
func TestPostAgentHook_A3xFolderEscapesAreRefused(t *testing.T) {
	outsideStore := func(t *testing.T) string {
		folder, _ := writeUnifiedStore(t, filepath.Join(t.TempDir(), "unified"), measuredParentID, "0000000000000015")
		return folder
	}

	t.Run("a folder outside the root", func(t *testing.T) {
		vibeSessionRoot(t)
		outside := outsideStore(t)
		assertFolderRefused(t, outside, outside, hookjson.RejectEscapesRoot)
	})
	t.Run("a parent traversal out of the root", func(t *testing.T) {
		root := vibeSessionRoot(t)
		traversal := root + strings.Repeat("/..", 32) + outsideStore(t)
		assertFolderRefused(t, traversal, traversal, hookjson.RejectEscapesRoot)
	})
	t.Run("a symlinked folder", func(t *testing.T) {
		root := vibeSessionRoot(t)
		unified := filepath.Join(root, "unified")
		if err := os.MkdirAll(unified, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(unified, measuredParentID)
		if err := os.Symlink(outsideStore(t), link); err != nil {
			t.Fatal(err)
		}
		assertFolderRefused(t, link, link, hookjson.RejectEscapesRoot)
	})
	t.Run("a folder not under unified", func(t *testing.T) {
		root := vibeSessionRoot(t)
		folder, _ := writeUnifiedStore(t, root, measuredParentID, "0000000000000015")
		assertFolderRefused(t, folder, folder, hookjson.RejectWrongDirectory)
	})
}

// TestPostAgentHook_A3xJournalSymlinkOutOfTheRootIsRefused pins the second
// check (#2189): the folder is a real session folder in the tree, but its
// journal/ is a symlink to a directory outside it. The segment found there is
// confined before it is dispatched, and refused, naming the segment.
func TestPostAgentHook_A3xJournalSymlinkOutOfTheRootIsRefused(t *testing.T) {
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
	segment := filepath.Join(folder, "journal", "0000000000000015.jsonl")

	assertFolderRefused(t, folder, segment, hookjson.RejectEscapesRoot)
}
