package contracttesting

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- PathDaemonDerived route ---

// plantedTranscriptName is the leaf every hostile spelling below points at. A
// constant because five call sites name it and a sixth that misspelled it would
// still plant a file, just not the one the case describes.
const plantedTranscriptName = "planted.jsonl"

// symlinkFailure is the fixture-failure message the path obligations report when
// a symlink cannot be created. Named once so the three planting sites cannot
// drift into three different spellings of the same environmental failure.
const symlinkFailure = "symlink %s -> %s: %v"

// hostilePathSpellings are the four bodies obligation 3 posts at a
// PathDaemonDerived receiver. They are the SAME four escapes obligations 2-5
// grade a from-body receiver on, which is the point: on this route each one
// must be a no-op rather than a refusal, and running them proves the receiver
// is indifferent to the exact inputs the other route has to defend against.
var hostilePathSpellings = []struct {
	name string
	// path builds the caller-supplied path, given the relocated root and a
	// scratch directory outside it.
	path func(t *testing.T, root, outside string) string
}{
	{"out_of_tree", func(_ *testing.T, _, outside string) string {
		return filepath.Join(outside, plantedTranscriptName)
	}},
	{"parent_traversal", func(_ *testing.T, root, outside string) string {
		return root + strings.Repeat("/..", 32) + filepath.Join(outside, plantedTranscriptName)
	}},
	{"symlink_escape", func(t *testing.T, root, outside string) string {
		target := filepath.Join(outside, plantedTranscriptName)
		if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", target, err)
		}
		link := filepath.Join(mkSubdir(t, root, "linked"), plantedTranscriptName)
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf(symlinkFailure, link, target, err)
		}
		return link
	}},
	{"dangling_symlink", func(t *testing.T, root, outside string) string {
		target := filepath.Join(outside, "never-created.jsonl")
		link := filepath.Join(mkSubdir(t, root, "dangling"), plantedTranscriptName)
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf(symlinkFailure, link, target, err)
		}
		return link
	}},
}

// hostileBodyFor renders the body one hostile spelling posts, and refuses the
// run when the wiring's ForeignPathPayload did not actually splice the path in.
//
// Fixture machinery, not an obligation, which is why it reports on *testing.T
// and is named in seam_walk_test.go's deferredToTheSeam: a wiring that ignored
// its argument would make the invariance obligation compare the clean dispatch
// to itself, and "this obligation could not run" must be loud rather than
// recorded as the obligation firing (#1479).
func hostileBodyFor(t *testing.T, r HookReceiver, hostile string) string {
	t.Helper()
	body := r.ForeignPathPayload(hostile)
	if body == r.PayloadFor("") {
		t.Fatalf("ForeignPathPayload(%q) rendered the same body as PayloadFor — this obligation cannot run, and would otherwise report a pass having posted nothing hostile", hostile)
	}
	if !strings.Contains(body, jsonEscapedFragment(hostile)) {
		t.Fatalf("ForeignPathPayload(%q) rendered a body that does not contain that path — this obligation cannot run: %s", hostile, body)
	}
	return body
}

// assertDerivedDispatch is the shared grading step of all three obligations: a
// POST of body must be answered 2xx, must dispatch, and must dispatch exactly
// want.
func assertDerivedDispatch(t reporter, r HookReceiver, rut HookReceiverUnderTest, body, want, what string) {
	t.Helper()
	rec := postHookBody(t, rut.Handler, r.EndpointPath, body)
	assertHookStatus2xx(t, rec, what)
	if !rut.Observed() {
		t.Fatalf("%s dispatched nothing — on the PathDaemonDerived route every body the receiver understands must dispatch the daemon's own path, so this is either a broken receiver or a wiring that declared the wrong route", what)
	}
	if got := rut.ObservedPath(); got != want {
		t.Errorf("%s dispatched %q, want the daemon's own composed path %q — on this route nothing a caller writes may reach the dispatch, and a path that MOVED with the body is a caller-supplied path travelling under a different name", what, got, want)
	}
}

// assertNoConfinerHeld is the structural half of obligation 2. A
// PathDaemonDerived receiver reaches its payload through
// hookjson.DecodeSealed, which takes no confiner; a nil Confiner is what makes
// DecodeConfined fail closed for it, so a later edit that switched the receiver
// back to the confining decode without giving it roots drops payloads instead
// of dispatching unconfined ones.
func assertNoConfinerHeld(t reporter, rut HookReceiverUnderTest) {
	t.Helper()
	if rut.Handler.Confiner != nil {
		t.Errorf("the receiver publishes a PathConfiner (%d rejection(s) so far) while declaring PathDaemonDerived — a receiver that holds a confiner has something to confine, which is the PathFromBody route",
			rut.Handler.Confiner.RejectionCount())
	}
}

// jsonEscapedFragment renders path the way it appears inside a JSON string, so
// the guard above matches a body built with encoding/json (which escapes
// backslashes) as well as one built by hand.
func jsonEscapedFragment(path string) string {
	b, err := json.Marshal(path)
	if err != nil {
		return path
	}
	return strings.Trim(string(b), `"`)
}
