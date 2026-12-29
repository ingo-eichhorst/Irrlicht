package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// releaseRepo is validRepo with release_sources for the columns in sources.
func releaseRepo(t *testing.T, sources map[string]any) string {
	t.Helper()
	root := validRepo(t)
	path := filepath.Join(root, "replaydata", "agents", "scenarios.json")
	var catalog map[string]any
	mustReadJSON(t, path, &catalog)
	minVersions := map[string]string{}
	for a := range sources {
		minVersions[a] = "1.0.0"
	}
	meta, _ := json.Marshal(map[string]any{"min_versions": minVersions, "release_sources": sources})
	catalog["meta"] = json.RawMessage(meta)
	writeJSONFixture(t, path, catalog)
	return root
}

// registry serves the three registries' JSON shapes from one fake. Each path
// answers with its canned body; anything else is a 404.
func registry(t *testing.T, bodies map[string]string) *httptest.Server {
	t.Helper()
	t.Setenv(envLookupPause, "0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.EscapedPath()]
		switch {
		case !ok:
			http.NotFound(w, r)
		case body == "500":
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func releaseLatest(t *testing.T, root, agent string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run([]string{"release", "latest", agent, "--repo-root", root}, &out, &errb)
	return strings.TrimSpace(out.String()), errb.String(), code
}

const (
	npmDoc  = `{"versions": {"1.9.0": {}, "2.0.0": {}, "2.1.4": {}, "2.2.0-rc.1": {}, "2.10.0": {}, "2.11.0-rc.1": {}, "3.0.0": {}, "0.0.0-dev-20260101": {}}}`
	pypiDoc = `{"releases": {"2.19.1": [{"yanked": false}], "2.20.0": [{"yanked": true}], "2.21.0rc1": [{"yanked": false}],
		"3.1.5": [{"yanked": false}], "3.2.0": [], "2.19.0": [{"yanked": true}, {"yanked": false}]}}`
	ghDoc = `[{"tag_name": "rust-v0.180.0-alpha.2", "prerelease": true}, {"tag_name": "rust-v0.179.0"},
		{"tag_name": "rust-v0.181.0", "draft": true}, {"tag_name": "v0.178.0"}, {"tag_name": "0.0.0-dev-1"}, {"tag_name": "nightly"}]`
)

// TestReleaseLatest is the detect step: per source kind, the major filter and
// the prerelease exclusion, and the two exit codes that are not a version.
func TestReleaseLatest(t *testing.T) {
	srv := registry(t, map[string]string{
		"/@opencode%2Fcli":             npmDoc,
		"/pypi/mistral-vibe/json":      pypiDoc,
		"/repos/openai/codex/releases": ghDoc,
		"/broken":                      "500",
		"/@opencode%2Fnotjson":         "not json",
		"/@opencode%2Fprereleaseonly":  `{"versions": {"1.0.0-rc.1": {}}}`,
	})
	t.Setenv(envNPMRegistry, srv.URL)
	t.Setenv(envPyPIURL, srv.URL)
	t.Setenv(envGitHubAPI, srv.URL)
	root := releaseRepo(t, map[string]any{
		"npm2":       map[string]any{"kind": "npm", "id": "@opencode/cli", "major": "2.x"},
		"npmany":     map[string]any{"kind": "npm", "id": "@opencode/cli"},
		"vibe2":      map[string]any{"kind": "pypi", "id": "mistral-vibe", "major": "2.x"},
		"vibe3":      map[string]any{"kind": "pypi", "id": "mistral-vibe", "major": "3.x"},
		"codex":      map[string]any{"kind": "github", "id": "openai/codex"},
		"none":       map[string]any{"kind": "none"},
		"broken":     map[string]any{"kind": "npm", "id": "broken"},
		"notjson":    map[string]any{"kind": "npm", "id": "@opencode/notjson"},
		"prerelonly": map[string]any{"kind": "npm", "id": "@opencode/prereleaseonly"},
		"nomajor":    map[string]any{"kind": "npm", "id": "@opencode/cli", "major": "9.x"},
	})
	for _, tc := range []struct {
		name, agent string
		wantCode    int
		wantOut     string
		wantErr     string
	}{
		{"npm: the highest stable, numerically (2.10.0 beats 2.2.0-rc.1 and 2.1.4)", "npm2", exitOK, "2.10.0", ""},
		{"npm: with no major the highest of all", "npmany", exitOK, "3.0.0", ""},
		{"pypi: yanked and release-candidate versions are skipped", "vibe2", exitOK, "2.19.1", ""},
		{"pypi: the 3.x column", "vibe3", exitOK, "3.1.5", ""},
		{"github: prereleases, drafts and non-version tags are skipped, rust- prefix read", "codex", exitOK, "0.179.0", ""},
		{"kind none exits 3", "none", exitNoSource, "", "release source kind is none"},
		{"a registry error exits 2, not 'nothing newer'", "broken", exitUsage, "", "answered 500"},
		{"a body that is not JSON exits 2", "notjson", exitUsage, "", "not the expected JSON"},
		{"a source with only prereleases exits 2", "prerelonly", exitUsage, "", "lists no stable release"},
		{"a major with no release exits 2", "nomajor", exitUsage, "", "lists no stable release in 9.x"},
		{"an agent with no release source exits 2", "stranger", exitUsage, "", "has no meta.release_sources entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, errText, code := releaseLatest(t, root, tc.agent)
			if code != tc.wantCode || out != tc.wantOut || !strings.Contains(errText, tc.wantErr) {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d, stdout %q, stderr containing %q", code, out, errText, tc.wantCode, tc.wantOut, tc.wantErr)
			}
		})
	}
}

// TestReleaseLatestRegistryErrors: a 500 and a refused connection are both
// exit 2. They are the lookups that must never read as "up to date".
func TestReleaseLatestRegistryErrors(t *testing.T) {
	root := releaseRepo(t, map[string]any{"broken": map[string]any{"kind": "npm", "id": "broken"}})
	srv := registry(t, map[string]string{"/broken": "500"})
	t.Setenv(envNPMRegistry, srv.URL)
	if _, errText, code := releaseLatest(t, root, "broken"); code != exitUsage || !strings.Contains(errText, "500") {
		t.Fatalf("a 500 gave exit %d, stderr %q; want exit 2 naming the status", code, errText)
	}
	srv.Close()
	if _, errText, code := releaseLatest(t, root, "broken"); code != exitUsage || !strings.Contains(errText, "lookup failed") {
		t.Fatalf("a refused connection gave exit %d, stderr %q; want exit 2", code, errText)
	}
}

func TestReleaseLatestJSONAndUsage(t *testing.T) {
	srv := registry(t, map[string]string{"/pypi/mistral-vibe/json": pypiDoc})
	t.Setenv(envPyPIURL, srv.URL)
	root := releaseRepo(t, map[string]any{"vibe3": map[string]any{"kind": "pypi", "id": "mistral-vibe", "major": "3.x"}})
	var out, errb bytes.Buffer
	if code := run([]string{"release", "latest", "vibe3", "--json", "--repo-root", root}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	var res releaseLatestResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Latest != "3.1.5" || res.Kind != "pypi" || res.Major != "3.x" {
		t.Fatalf("json %s (%v)", out.String(), err)
	}
	for _, args := range [][]string{{"release"}, {"release", "oldest", "x"}, {"release", "latest"}, {"release", "latest", "a", "b"}} {
		if code := run(args, &out, &errb); code != exitUsage {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{{"2.10.0", "2.9.9", 1}, {"1.0", "1.0.0", 0}, {"0.1.5", "0.1.10", -1}, {"3.0.0", "2.99.99", 1}} {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("compareVersions(%s, %s) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// TestReleaseLatestIsTheNewestPublishedNotTheLargestNumber is the hermes shape
// (#2231 QA): NousResearch/hermes-agent moved from calendar tags to semver, so
// v2026.9.24 is numerically larger than v1.0.8 and ten weeks older. The latest
// release is the one most recently published, per registry.
func TestReleaseLatestIsTheNewestPublishedNotTheLargestNumber(t *testing.T) {
	srv := registry(t, map[string]string{
		"/repos/NousResearch/hermes-agent/releases": `[
			{"tag_name": "v1.0.8", "published_at": "2026-12-20T10:00:00Z"},
			{"tag_name": "v1.0.7", "published_at": "2026-12-01T10:00:00Z"},
			{"tag_name": "v2026.9.24", "published_at": "2026-09-24T10:00:00Z"},
			{"tag_name": "v2026.9.2", "published_at": "2026-09-02T10:00:00Z"}]`,
		// npm: dist-tags.latest wins when stable and matching; otherwise the newest by time.
		"/hermesnpm": `{"dist-tags": {"latest": "1.0.8"}, "versions": {"1.0.8": {}, "2026.9.24": {}},
			"time": {"1.0.8": "2026-12-20T10:00:00Z", "2026-09-24": "x", "2026.9.24": "2026-09-24T10:00:00Z"}}`,
		"/hermesnpmtag": `{"dist-tags": {"latest": "2.0.0-rc.1"}, "versions": {"1.0.8": {}, "2026.9.24": {}},
			"time": {"1.0.8": "2026-12-20T10:00:00Z", "2026.9.24": "2026-09-24T10:00:00Z"}}`,
		"/pypi/hermes/json": `{"info": {"version": "1.0.8"}, "releases": {
			"1.0.8": [{"yanked": false, "upload_time_iso_8601": "2026-12-20T10:00:00Z"}],
			"2026.9.24": [{"yanked": false, "upload_time_iso_8601": "2026-09-24T10:00:00Z"}]}}`,
		"/pypi/hermesold/json": `{"info": {"version": "2.0.0rc1"}, "releases": {
			"1.0.8": [{"yanked": false, "upload_time_iso_8601": "2026-12-20T10:00:00Z"}],
			"2026.9.24": [{"yanked": false, "upload_time_iso_8601": "2026-09-24T10:00:00Z"}]}}`,
	})
	t.Setenv(envNPMRegistry, srv.URL)
	t.Setenv(envPyPIURL, srv.URL)
	t.Setenv(envGitHubAPI, srv.URL)
	root := releaseRepo(t, map[string]any{
		"gh":      map[string]any{"kind": "github", "id": "NousResearch/hermes-agent"},
		"ghmajor": map[string]any{"kind": "github", "id": "NousResearch/hermes-agent", "major": "2026.x"},
		"npm":     map[string]any{"kind": "npm", "id": "hermesnpm"},
		"npmtag":  map[string]any{"kind": "npm", "id": "hermesnpmtag"},
		"pypi":    map[string]any{"kind": "pypi", "id": "hermes"},
		"pypiold": map[string]any{"kind": "pypi", "id": "hermesold"},
	})
	for agent, want := range map[string]string{"gh": "1.0.8", "npm": "1.0.8", "npmtag": "1.0.8", "pypi": "1.0.8", "pypiold": "1.0.8"} {
		if out, errText, code := releaseLatest(t, root, agent); code != exitOK || out != want {
			t.Errorf("%s: exit %d, stdout %q (stderr %q); want %q, the newest published", agent, code, out, errText, want)
		}
	}
	// The major filter still narrows: the newest published release inside 2026.x.
	if out, _, code := releaseLatest(t, root, "ghmajor"); code != exitOK || out != "2026.9.24" {
		t.Errorf("ghmajor: exit %d, stdout %q; want 2026.9.24", code, out)
	}
}

// flakyRegistry fails the first n requests, each in another way, then serves
// body. It returns the server and the number of requests so far.
func flakyRegistry(t *testing.T, n int32, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	t.Setenv(envLookupPause, "0")
	asked := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch k := asked.Add(1); {
		case k > n:
			_, _ = w.Write([]byte(body))
		case k%2 == 1: // the answer breaks off, as in the stream error of #2233
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(`{"versions"`))
		default:
			http.Error(w, "boom", http.StatusBadGateway)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, asked
}

// TestReleaseLatestTriesAgain: `of release latest`, which nightly.sh asks, and
// `of nightly due` survive two failed lookups and give up after the third.
func TestReleaseLatestTriesAgain(t *testing.T) {
	const body = `{"dist-tags": {"latest": "0.182.0"}, "versions": {"0.182.0": {}}}`
	root := dueRepo(t, "0.147.0")
	for _, tc := range []struct {
		name  string
		fails int32
		want  string // of nightly due's decision
		code  int    // of release latest's exit code
		asked int32
	}{
		{"one failure", 1, dueCore, exitOK, 2},
		{"two failures", 2, dueCore, exitOK, 3},
		{"three failures", 3, dueBlocked, exitUsage, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, asked := flakyRegistry(t, tc.fails, body)
			t.Setenv(envNPMRegistry, srv.URL)
			out, errText, code := releaseLatest(t, root, "codex")
			if code != tc.code || asked.Load() != tc.asked || (code == exitOK) != (out == "0.182.0") {
				t.Errorf("release latest: exit %d, %q, %q after %d requests; want exit %d after %d", code, out, errText, asked.Load(), tc.code, tc.asked)
			}
			srv, asked = flakyRegistry(t, tc.fails, body)
			t.Setenv(envNPMRegistry, srv.URL)
			got, _ := dueJSON(t, root, t.TempDir(), "--agents", "codex")
			if len(got) != 1 || got[0].Decision != tc.want || asked.Load() != tc.asked {
				t.Errorf("nightly due: %+v after %d requests; want %s after %d", got, asked.Load(), tc.want, tc.asked)
			}
		})
	}
	t.Setenv(envLookupPause, "soon")
	if got := lookupPause(); got != defaultLookupPause {
		t.Errorf("a pause that does not parse gives %s, want the default", got)
	}
}
