package hookjson

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The seeds of both targets run in every `go test`; .github/workflows/fuzz.yml
// mutates them every night. transcript_fuzz_test.go, one directory up, says how
// to run one by hand.

// FuzzDecodeConfined posts a body to the one function that reads a hook's body.
// Any local program can send one. It must not panic, and a path it accepts must
// lie inside the declared root, also through a link.
func FuzzDecodeConfined(f *testing.F) {
	root := confinedRoot(f)

	// ROOT stands for the folder, which has another name in every run.
	const honest = `{"transcript_path":"ROOT/a.jsonl","hook_event_name":"Stop"}`
	for _, body := range []string{
		honest,
		`{"transcript_path":"ROOT/sub/b.jsonl"}`,
		`{"transcript_path":"ROOT/new.jsonl"}`,
		`{"transcript_path":"ROOT/../outside/c.jsonl"}`,
		`{"transcript_path":"ROOT/file.jsonl"}`,
		`{"transcript_path":"ROOT/dir/c.jsonl"}`,
		`{"transcript_path":"ROOT/gone.jsonl"}`,
		`{"transcript_path":"ROOT/dir/../a.jsonl"}`,
		`{"transcript_path":"ROOT/a.jsonl\u0000"}`,
		`{"transcript_path":7}`,
		`{"transcript_path":"ROOT/a.jsonl","transcript_path":"/etc/passwd"}`,
		`[]`, `null`, `{`, ``,
	} {
		f.Add(body)
	}

	f.Fuzz(func(t *testing.T, body string) {
		var p decodeTestPayload
		rec := httptest.NewRecorder()
		ok := DecodeConfined(rec, postDecode(t, strings.ReplaceAll(body, "ROOT", root)), &countingLogger{},
			"fuzz-receiver", decodeConsent(), staticRoots(root), &p, getDecodePath, setDecodePath)
		if !ok {
			if body == honest {
				t.Fatal("refused a transcript inside the root, so nothing here is ever checked for being inside it")
			}
			if rec.Code != http.StatusOK && rec.Code != http.StatusBadRequest {
				t.Fatalf("refused with status %d", rec.Code)
			}
			return
		}
		resolved, err := filepath.EvalSymlinks(p.TranscriptPath)
		if os.IsNotExist(err) { // a transcript that is not written yet: its folder decides
			resolved, err = filepath.EvalSymlinks(filepath.Dir(p.TranscriptPath))
			resolved = filepath.Join(resolved, "x")
		}
		if err != nil || !strings.HasPrefix(resolved, root+string(filepath.Separator)) {
			t.Fatalf("accepted %q, which is %q (%v), outside %s", p.TranscriptPath, resolved, err, root)
		}
	})
}

// confinedRoot makes a declared root with transcripts in it and links that lead
// out of it, next to a folder that lies outside, and returns the root.
func confinedRoot(f *testing.F) string {
	f.Helper()
	base, err := filepath.EvalSymlinks(f.TempDir())
	if err != nil {
		f.Fatal(err)
	}
	root, outside := filepath.Join(base, "root"), filepath.Join(base, "outside")
	for _, dir := range []string{filepath.Join(root, "sub"), outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			f.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(root, "a.jsonl"), filepath.Join(root, "sub", "b.jsonl"), filepath.Join(outside, "c.jsonl")} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			f.Fatal(err)
		}
	}
	for link, target := range map[string]string{"file.jsonl": filepath.Join(outside, "c.jsonl"), "dir": outside, "gone.jsonl": filepath.Join(outside, "new.jsonl")} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			f.Fatal(err)
		}
	}
	return root
}

// FuzzSettingsRoundTrip installs our hook entries into an arbitrary settings
// file and takes them out again. The file is the user's: one that cannot be
// read must stay as it is, and one that can must come back with its content.
func FuzzSettingsRoundTrip(f *testing.F) {
	for _, seed := range []string{
		``, `{}`, `null`, `[]`, `{"hooks":null}`, `{"hooks":{}}`, `{"hooks":[]}`,
		`{"theme":"dark","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`,
		"{\n  // mine\n  \"a\": 1, /* b */\n  \"hooks\": {\"PermissionRequest\": [{\"matcher\": \"Bash\", \"hooks\": []}]}\n}\n",
		`{"hooks":{"Stop":[{"hooks":[{"type":"http","url":"` + httpURL + `"}]}]}}`,
		`{"hooks":{"Stop":{"hooks":[]}}}`, `{"a":1e999}`, `{"a":1,"a":2}`, `{"a":1`, "\xef\xbb\xbf{}",
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, original []byte) {
		path := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := httpConfig(path)
		before, readErr := ReadSettings(path)

		if _, err := EnsureInstalled(cfg); err != nil {
			after, _ := os.ReadFile(path)
			if string(after) != string(original) {
				t.Fatalf("install failed (%v) and changed the file\n--- before ---\n%s\n--- after ---\n%s", err, original, after)
			}
			return
		}
		if readErr != nil {
			t.Fatalf("installed into a file that cannot be read: %v\n%s", readErr, original)
		}
		if again, err := EnsureInstalled(cfg); err != nil || again {
			t.Fatalf("a second install changed the file (%v) or failed (%v)\n%s", again, err, original)
		}
		if _, err := Uninstall(cfg); err != nil {
			t.Fatalf("uninstall: %v\n%s", err, original)
		}
		after, err := ReadSettings(path)
		if err != nil {
			t.Fatalf("the file cannot be read after uninstall: %v\n%s", err, original)
		}
		if comesBackWhole(before) && !reflect.DeepEqual(after, before) {
			got, _ := os.ReadFile(path)
			t.Fatalf("the user's settings did not come back\n--- before ---\n%s\n--- after ---\n%s", original, got)
		}
	})
}

// comesBackWhole reports whether installing and uninstalling must restore
// settings exactly. Three kinds of file legitimately do not come back: one that
// already held our entry, one whose hooks or event is not of the documented
// type, which the installer replaces, and one with an empty hooks object or
// event list, which uninstalling removes.
func comesBackWhole(settings map[string]interface{}) bool {
	value, present := settings["hooks"]
	if !present {
		return true
	}
	hooks, ok := value.(map[string]interface{})
	if !ok || len(hooks) == 0 {
		return false
	}
	for _, event := range []string{eventWithMatcher, eventNoMatcher} {
		if value, present := hooks[event]; present {
			groups, ok := value.([]interface{})
			if !ok || len(groups) == 0 || HasOurHook(hooks, event, httpSentinel) {
				return false
			}
		}
	}
	return true
}
