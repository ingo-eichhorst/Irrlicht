package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// versionMetaRepo is validRepo with its catalog's meta replaced: two matrix
// columns, claudecode and opencode, and extraMeta beside min_versions.
// extraMeta is a JSON object body without its braces, or "".
func versionMetaRepo(t *testing.T, extraMeta string) string {
	t.Helper()
	root := validRepo(t)
	path := filepath.Join(root, "replaydata", "agents", "scenarios.json")
	meta := `"min_versions": {"claudecode": "2.0.0", "opencode": "1.0.0"}`
	if extraMeta != "" {
		meta += ", " + extraMeta
	}
	var catalog map[string]any
	mustReadJSON(t, path, &catalog)
	catalog["meta"] = json.RawMessage("{" + meta + "}")
	writeJSONFixture(t, path, catalog)
	return root
}

// TestVersionMetaRepoIsClean is the vacuity guard for the cases below: every
// one of them starts from this tree, so a fixture that was already red would
// make each of them pass for the wrong reason. It is also the "never
// verified" rule: opencode has a release source and no verified version, and
// that absence is valid.
func TestVersionMetaRepoIsClean(t *testing.T) {
	root := versionMetaRepo(t, `
    "release_sources": {
      "claudecode": {"kind": "github", "id": "anthropics/claude-code"},
      "opencode": {"kind": "npm", "id": "@opencode/cli", "major": "2.x"}
    },
    "verified_versions": {"claudecode": "2.1.260"}`)
	if msgs := validateFindings(t, root); len(msgs) != 0 {
		t.Fatalf("a well-formed release_sources/verified_versions pair must validate, got:\n  %v", msgs)
	}
}

// TestValidateRejectsMalformedVersionMeta is #2228's `of validate` half. Before
// it, validate read nothing in meta but min_versions, so every case below
// validated clean.
func TestValidateRejectsMalformedVersionMeta(t *testing.T) {
	cases := []struct {
		name  string
		meta  string
		wants []string
	}{
		{"a verified version that is not a version",
			`"verified_versions": {"opencode": "opencode"}`,
			[]string{`meta.verified_versions["opencode"]`, `"opencode" is not a version`}},
		{"a release source of an unknown kind",
			`"release_sources": {"opencode": {"kind": "ftp", "id": "x"}}`,
			[]string{`meta.release_sources["opencode"]`, `unknown kind "ftp"`}},
		{"a verified version for a key that is not a matrix column",
			`"verified_versions": {"ghost": "1.0.0"}`,
			[]string{`meta.verified_versions["ghost"]`, "not a matrix column"}},
		{"a release source for a key that is not a matrix column",
			`"release_sources": {"ghost": {"kind": "none"}}`,
			[]string{`meta.release_sources["ghost"]`, "not a matrix column"}},
		{"a misspelt field in a release source",
			`"release_sources": {"opencode": {"kind": "npm", "id": "@opencode/cli", "majr": "2.x"}}`,
			[]string{`meta.release_sources["opencode"]`, `unknown field "majr"`}},
		{"a field name in another case",
			`"release_sources": {"opencode": {"kind": "npm", "id": "opencode-ai", "Major": "1.x"}}`,
			[]string{`meta.release_sources["opencode"]`, `unknown field "Major"`}},
		{"a release source that is not an object",
			`"release_sources": {"opencode": "npm:@opencode/cli"}`,
			[]string{`meta.release_sources["opencode"]`, "not an object"}},
		{"release_sources that is null",
			`"release_sources": null`,
			[]string{"meta.release_sources is not an object keyed by agent"}},
		{"a misspelt map name",
			`"verified_version": {"opencode": "opencode"}`,
			[]string{`meta has unexpected key "verified_version"`}},
		{"release_sources that is not a map",
			`"release_sources": ["npm"]`,
			[]string{"meta.release_sources", "not an object"}},
		{"verified_versions that is not a map of strings",
			`"verified_versions": {"opencode": 1.14}`,
			[]string{`meta.verified_versions["opencode"]`, "not a string"}},
		{"a package kind with no id",
			`"release_sources": {"opencode": {"kind": "npm"}}`,
			[]string{`meta.release_sources["opencode"]`, `kind "npm" needs an id`}},
		{"kind none with an id",
			`"release_sources": {"opencode": {"kind": "none", "id": "x"}}`,
			[]string{`meta.release_sources["opencode"]`, "kind none takes no id or major"}},
		{"a major constraint that is not <N>.x",
			`"release_sources": {"opencode": {"kind": "npm", "id": "@opencode/cli", "major": "2"}}`,
			[]string{`meta.release_sources["opencode"]`, `major "2" is not <N>.x`}},
		{"a github id that is not owner/repo",
			`"release_sources": {"opencode": {"kind": "github", "id": "opencode"}}`,
			[]string{`meta.release_sources["opencode"]`, `id "opencode" is not a github package id`}},
		{"a brew formula with a trailing @",
			`"release_sources": {"opencode": {"kind": "brew", "id": "pkg@"}}`,
			[]string{`meta.release_sources["opencode"]`, `id "pkg@" is not a brew package id`}},
		{"a brew formula with a doubled @",
			`"release_sources": {"opencode": {"kind": "brew", "id": "pkg@@"}}`,
			[]string{`meta.release_sources["opencode"]`, `id "pkg@@" is not a brew package id`}},
		{"an id holding a major constraint, which has its own field",
			`"release_sources": {"opencode": {"kind": "npm", "id": "opencode-ai@1.x"}}`,
			[]string{`meta.release_sources["opencode"]`, `(a major constraint goes in the "major" field, as <N>.x)`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := versionMetaRepo(t, tc.meta)
			assertFindingContains(t, validateFindings(t, root), tc.wants...)
		})
	}
}

func TestParseReleaseSource(t *testing.T) {
	good := []struct {
		in   string
		want releaseSource
	}{
		{"npm:@opencode/cli@2.x", releaseSource{Kind: "npm", ID: "@opencode/cli", Major: "2.x"}},
		{"npm:@deepseek-ai/dsh", releaseSource{Kind: "npm", ID: "@deepseek-ai/dsh"}},
		{"npm:opencode-ai@1.x", releaseSource{Kind: "npm", ID: "opencode-ai", Major: "1.x"}},
		{"pypi:mistral-vibe@3.x", releaseSource{Kind: "pypi", ID: "mistral-vibe", Major: "3.x"}},
		{"github:openai/codex", releaseSource{Kind: "github", ID: "openai/codex"}},
		{"brew:node@20@20.x", releaseSource{Kind: "brew", ID: "node@20", Major: "20.x"}},
		{"brew:node@20", releaseSource{Kind: "brew", ID: "node@20"}},
		{"brew:python@3.12", releaseSource{Kind: "brew", ID: "python@3.12"}},
		{"brew:owner/tap/node@20", releaseSource{Kind: "brew", ID: "owner/tap/node@20"}},
		{"none", releaseSource{Kind: "none"}},
	}
	for _, tc := range good {
		got, err := parseReleaseSource(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("parseReleaseSource(%q) = %+v, %v; want %+v", tc.in, got, err, tc.want)
		}
	}
	bad := []struct{ in, want string }{
		{"ftp:x", `unknown kind "ftp"`},
		{"npm", "is not kind:id[@major] or the bare word none"},
		{"npm:", `kind "npm" needs an id`},
		{"none:x", "is not kind:id[@major] or the bare word none"},
		{"none:", "is not kind:id[@major] or the bare word none"},
		{"npm:opencode-ai@2", `id "opencode-ai@2" is not a npm package id (a major constraint is written @<N>.x)`},
		{"npm:opencode-ai@", `id "opencode-ai@" is not a npm package id`},
		{"pypi:mistral-vibe@3.X", `id "mistral-vibe@3.X" is not a pypi package id`},
		{"github:codex", `id "codex" is not a github package id`},
		// An "@" in a brew id opens a versioned-formula suffix (node@20), so it
		// must be followed by one (#2228 review).
		{"brew:pkg@", `id "pkg@" is not a brew package id`},
		{"brew:pkg@@", `id "pkg@@" is not a brew package id`},
		{"brew:node@20@", `id "node@20@" is not a brew package id`},
		{"brew:pkg@@20.x", `id "pkg@" is not a brew package id`},
	}
	for _, tc := range bad {
		if _, err := parseReleaseSource(tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("parseReleaseSource(%q) err = %v; want one containing %q", tc.in, err, tc.want)
		}
	}
}

// catalogMeta reads the fixture catalog's meta back as JSON values.
func catalogMeta(t *testing.T, root string) map[string]any {
	t.Helper()
	var doc struct {
		Meta map[string]any `json:"meta"`
	}
	mustReadJSON(t, filepath.Join(root, "replaydata", "agents", "scenarios.json"), &doc)
	return doc.Meta
}

// TestAgentUpdateWritesReleaseSourceAndVerifiedVersion is the writer half: both
// maps are written through `of`, each flag alone is a mutation (not "nothing to
// do"), the rest of meta survives, and the result validates.
func TestAgentUpdateWritesReleaseSourceAndVerifiedVersion(t *testing.T) {
	root := versionMetaRepo(t, "")
	if code, _, errs := runOf("agent", "update", "--repo-root", root, "--id", "opencode",
		"--release-source", "npm:@opencode/cli@2.x"); code != exitOK {
		t.Fatalf("--release-source alone: exit=%d stderr=%s", code, errs)
	}
	if code, _, errs := runOf("agent", "update", "--repo-root", root, "--id", "opencode",
		"--verified-version", "2.1.4"); code != exitOK {
		t.Fatalf("--verified-version alone: exit=%d stderr=%s", code, errs)
	}
	if code, _, errs := runOf("agent", "update", "--repo-root", root, "--id", "claudecode",
		"--release-source", "github:anthropics/claude-code", "--verified-version", "2.1.260"); code != exitOK {
		t.Fatalf("both flags: exit=%d stderr=%s", code, errs)
	}
	meta := catalogMeta(t, root)
	wantSources := map[string]any{
		"opencode":   map[string]any{"kind": "npm", "id": "@opencode/cli", "major": "2.x"},
		"claudecode": map[string]any{"kind": "github", "id": "anthropics/claude-code"},
	}
	if got := meta["release_sources"]; !reflect.DeepEqual(got, wantSources) {
		t.Errorf("release_sources = %v; want %v", got, wantSources)
	}
	wantVerified := map[string]any{"opencode": "2.1.4", "claudecode": "2.1.260"}
	if got := meta["verified_versions"]; !reflect.DeepEqual(got, wantVerified) {
		t.Errorf("verified_versions = %v; want %v", got, wantVerified)
	}
	wantMin := map[string]any{"claudecode": "2.0.0", "opencode": "1.0.0"}
	if got := meta["min_versions"]; !reflect.DeepEqual(got, wantMin) {
		t.Errorf("min_versions = %v; want it untouched (%v)", got, wantMin)
	}
	if msgs := validateFindings(t, root); len(msgs) != 0 {
		t.Fatalf("what `of agent update` writes must validate, got:\n  %v", msgs)
	}
}

// TestAgentUpdateRefusesBadVersionMeta checks that the writer refuses what `of
// validate` would reject, and writes nothing when it does: not the catalog,
// and not the other files the same call names.
func TestAgentUpdateRefusesBadVersionMeta(t *testing.T) {
	cases := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"a verified version that is not a version",
			[]string{"--id", "opencode", "--verified-version", "opencode"}, exitFail, `"opencode" is not a version`},
		{"a release source of an unknown kind",
			[]string{"--id", "opencode", "--release-source", "ftp:x"}, exitFail, `unknown kind "ftp"`},
		{"a column that is not registered",
			[]string{"--id", "ghost", "--verified-version", "1.0.0"}, exitFail, `"ghost" is not an onboarded column`},
		{"one bad value among other writes",
			[]string{"--id", "opencode", "--maturity", "alpha", "--min-version", "1.2.0",
				"--release-source", "npm:@opencode/cli@2.x", "--verified-version", "v2.1.4"}, exitFail, `"v2.1.4" is not a version`},
		{"a bad maturity beside good version values",
			[]string{"--id", "opencode", "--min-version", "1.2.0", "--verified-version", "2.1.4", "--maturity", "bogus"},
			exitUsage, `maturity "bogus" is not one of`},
		{"an unknown trait beside good version values",
			[]string{"--id", "opencode", "--release-source", "npm:@opencode/cli@2.x", "--capability", "nosuchtrait=absent"},
			exitUsage, `"nosuchtrait" is not a known trait`},
		{"an unknown pinned trait beside good version values",
			[]string{"--id", "opencode", "--verified-version", "2.1.4", "--pin-traced", "nosuchtrait"},
			exitUsage, `"nosuchtrait" is not a known trait`},
		{"a brew formula with a trailing @",
			[]string{"--id", "opencode", "--release-source", "brew:pkg@"}, exitFail, `id "pkg@" is not a brew package id`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := versionMetaRepo(t, "")
			catalog := filepath.Join(root, "replaydata", "agents", "scenarios.json")
			before, err := os.ReadFile(catalog)
			if err != nil {
				t.Fatal(err)
			}
			code, _, errs := runOf(append([]string{"agent", "update", "--repo-root", root}, tc.args...)...)
			if code != tc.code || !strings.Contains(errs, tc.want) {
				t.Fatalf("exit=%d stderr=%q; want exit %d naming %q", code, errs, tc.code, tc.want)
			}
			if after, _ := os.ReadFile(catalog); !bytes.Equal(before, after) {
				t.Errorf("a refused update rewrote the catalog:\n%s", after)
			}
			if fileExists(filepath.Join(root, capModelRelPath)) {
				t.Errorf("a refused update wrote %s", capModelRelPath)
			}
		})
	}
}

// TestVersionPatternMatchesTheShellResolver keeps `of validate`'s version
// pattern and the rig resolver's equal: the rig refuses a token as a version
// by one, and `of` refuses a verified_versions value by the other, so a drift
// would let one accept what the other refuses.
func TestVersionPatternMatchesTheShellResolver(t *testing.T) {
	path := filepath.Join("..", "..", "scripts", "lib", "cli-version.sh")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the resolver: %v", err)
	}
	m := regexp.MustCompile(`(?m)^CLI_VERSION_RE='([^']*)'$`).FindAllStringSubmatch(string(b), -1)
	if len(m) != 1 {
		t.Fatalf("%s: want exactly one CLI_VERSION_RE='...' line, found %d", path, len(m))
	}
	if m[0][1] != versionPattern {
		t.Fatalf("the shell resolver's CLI_VERSION_RE is %q, `of validate`'s versionPattern is %q", m[0][1], versionPattern)
	}
}

// TestAgentUpdateRefusesAnUnreadableMap: a release_sources or verified_versions
// map that is not an object is refused, not replaced, and never panics. A JSON
// null decodes to a nil Go map without an error, so writing into it used to
// panic (#2228 simplify review).
func TestAgentUpdateRefusesAnUnreadableMap(t *testing.T) {
	for _, tc := range []struct{ meta, flag, value string }{
		{`"release_sources": null`, "--release-source", "npm:opencode-ai@1.x"},
		{`"verified_versions": null`, "--verified-version", "1.14.50"},
		{`"verified_versions": ["1.14.50"]`, "--verified-version", "1.14.50"},
	} {
		t.Run(tc.meta, func(t *testing.T) {
			root := versionMetaRepo(t, tc.meta)
			catalog := filepath.Join(root, "replaydata", "agents", "scenarios.json")
			before, err := os.ReadFile(catalog)
			if err != nil {
				t.Fatal(err)
			}
			code, _, errs := runOf("agent", "update", "--repo-root", root, "--id", "opencode", tc.flag, tc.value)
			if code != exitFail || !strings.Contains(errs, "is not an object keyed by agent") {
				t.Fatalf("exit=%d stderr=%q; want exit %d naming the unreadable map", code, errs, exitFail)
			}
			if after, _ := os.ReadFile(catalog); !bytes.Equal(before, after) {
				t.Errorf("a refused update rewrote the catalog:\n%s", after)
			}
		})
	}
}

// TestReleaseSourceHintFitsTheSpelling: the hint on a refused id says how a
// major constraint is spelt where the value came from. On --release-source it
// is "@<N>.x", and it is given only when no major was split off: with one
// split off, the id is wrong on its own. In a meta.release_sources entry the
// constraint has its own field. Before the #2228 review both places gave the
// flag's hint, so the last three cases below were wrong; the first was right
// and stays so.
func TestReleaseSourceHintFitsTheSpelling(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"npm:opencode-ai@2", `release source "npm:opencode-ai@2": id "opencode-ai@2" is not a npm package id (a major constraint is written @<N>.x)`},
		{"npm:a@b@1.x", `release source "npm:a@b@1.x": id "a@b" is not a npm package id`},
	} {
		if _, err := parseReleaseSource(tc.in); err == nil || err.Error() != tc.want {
			t.Errorf("parseReleaseSource(%q) err = %v\n  want %s", tc.in, err, tc.want)
		}
	}
	for _, tc := range []struct{ raw, want string }{
		{`{"kind": "npm", "id": "opencode-ai@1.x"}`, `id "opencode-ai@1.x" is not a npm package id (a major constraint goes in the "major" field, as <N>.x)`},
		{`{"kind": "npm", "id": "a@b", "major": "1.x"}`, `id "a@b" is not a npm package id`},
	} {
		if _, err := decodeReleaseSource(json.RawMessage(tc.raw)); err == nil || err.Error() != tc.want {
			t.Errorf("decodeReleaseSource(%s) err = %v\n  want %s", tc.raw, err, tc.want)
		}
	}
}

// TestAgentUpdateReadsTheCapabilityModelBeforeWriting: a capability-model flag
// beside a catalog flag, with adapters.json unreadable, is refused before the
// catalog is written. Before the #2228 review adapters.json was first read
// after writeVersionMeta and registerAgentColumn had already rewritten
// scenarios.json, so the refusal left half the update behind.
func TestAgentUpdateReadsTheCapabilityModelBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"--verified-version and --maturity", []string{"--verified-version", "1.14.51", "--maturity", "beta"}},
		{"--min-version and --maturity", []string{"--min-version", "1.2.0", "--maturity", "beta"}},
		{"--release-source and --capability", []string{"--release-source", "npm:opencode-ai@1.x", "--capability", "interrupt=absent"}},
		{"--verified-version and --pin-traced", []string{"--verified-version", "1.14.51", "--pin-traced", "subscription_signal"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := versionMetaRepo(t, "")
			catalog := filepath.Join(root, "replaydata", "agents", "scenarios.json")
			capModel := filepath.Join(root, capModelRelPath)
			write(t, capModel, `{"schema_version": 1, "adapters": {`)
			before, err := os.ReadFile(catalog)
			if err != nil {
				t.Fatal(err)
			}
			code, _, errs := runOf(append([]string{"agent", "update", "--repo-root", root, "--id", "opencode"}, tc.args...)...)
			if code != exitUsage || !strings.Contains(errs, "capability model: ") || !strings.Contains(errs, "adapters.json") {
				t.Fatalf("exit=%d stderr=%q; want exit %d naming the unreadable adapters.json", code, errs, exitUsage)
			}
			if after, _ := os.ReadFile(catalog); !bytes.Equal(before, after) {
				t.Errorf("a refused update rewrote the catalog:\n%s", after)
			}
			if after, _ := os.ReadFile(capModel); string(after) != `{"schema_version": 1, "adapters": {` {
				t.Errorf("a refused update rewrote adapters.json:\n%s", after)
			}
		})
	}
}

// TestValidateCatalogMetaNullAndAbsent locks the two edges of
// validateCatalogMeta: a "meta": null is a finding (it would otherwise decode
// to a nil map with no error and check nothing), and an absent meta is left
// alone, as before #2228. These pass by construction; their evidence is the
// two rows in tools/lib/cli-version-mutations_test.sh that delete each branch
// and watch this go red.
func TestValidateCatalogMetaNullAndAbsent(t *testing.T) {
	const notAnObject = "meta is not a JSON object"
	setMeta := func(t *testing.T, present bool) string {
		t.Helper()
		root := validRepo(t)
		path := filepath.Join(root, "replaydata", "agents", "scenarios.json")
		var catalog map[string]any
		mustReadJSON(t, path, &catalog)
		delete(catalog, "meta")
		if present {
			catalog["meta"] = nil
		}
		writeJSONFixture(t, path, catalog)
		return root
	}
	t.Run("null", func(t *testing.T) {
		assertFindingContains(t, validateFindings(t, setMeta(t, true)), notAnObject+": null")
	})
	t.Run("absent", func(t *testing.T) {
		root := setMeta(t, false)
		var catalog map[string]json.RawMessage
		mustReadJSON(t, filepath.Join(root, "replaydata", "agents", "scenarios.json"), &catalog)
		if _, ok := catalog["meta"]; ok {
			t.Fatal("fixture: the catalog still has a meta key, so this case checks nothing")
		}
		for _, m := range validateFindings(t, root) {
			if strings.Contains(m, notAnObject) {
				t.Errorf("an absent meta is a finding: %s", m)
			}
		}
	})
}
