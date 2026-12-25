package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// runRelease dispatches the release sub-verbs. There is one:
//
//	of release latest <agent> [--json] [--repo-root .]
//
// `latest` answers "what is the newest stable release of this agent's package?"
// for the nightly's detect step (#2231). It reads the agent's
// meta.release_sources entry (#2228) through decodeReleaseSource, the strict
// reader `of validate` uses, and asks the registry that entry names: the npm
// registry JSON, the PyPI JSON, or the GitHub releases list.
//
// Exit codes:
//
//	0 — the newest stable version is printed;
//	2 — it could not be looked up: usage, an agent with no release source, a
//	    network or parse error that lasted lookupTries tries, a source that lists
//	    no stable release. This is never reported as "nothing newer", which is the
//	    answer a lookup error must not give;
//	3 — the source's kind is "none": the agent declares no machine-readable
//	    source, so there is nothing to look up.
func runRelease(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "latest" {
		fmt.Fprintln(stderr, "usage: of release latest <agent> [--json] [--repo-root .]")
		return exitUsage
	}
	return runReleaseLatest(args[1:], stdout, stderr)
}

const exitNoSource = 3

// The registries' base URLs. Each is read from the environment so a test can
// point it at httptest; the defaults are the real services.
const (
	envNPMRegistry = "IRRLICHT_RELEASE_NPM_URL"
	envPyPIURL     = "IRRLICHT_RELEASE_PYPI_URL"
	envGitHubAPI   = "IRRLICHT_RELEASE_GITHUB_URL"

	defaultNPMRegistry = "https://registry.npmjs.org"
	defaultPyPIURL     = "https://pypi.org"
	defaultGitHubAPI   = "https://api.github.com"
)

type releaseLatestResult struct {
	Agent  string `json:"agent"`
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Major  string `json:"major,omitempty"`
	Latest string `json:"latest,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func runReleaseLatest(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("of release latest")
	asJSON := fs.Bool("json", false, "emit JSON")
	repoRoot := fs.String("repo-root", ".", "repository root")
	positional, err := parseAroundPositionals(fs, args)
	if err != nil {
		writeCommandError(stderr, "of release latest", err)
		return exitUsage
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "usage: of release latest <agent> [--json] [--repo-root .]")
		return exitUsage
	}
	agent := positional[0]
	res, code := latestRelease(absRoot(*repoRoot), agent)
	if code != exitOK && code != exitNoSource {
		fmt.Fprintf(stderr, "of release latest: %s: %s\n", agent, res.Reason)
	}
	if *asJSON {
		if err := writeJSON(stdout, res); err != nil {
			fmt.Fprintf(stderr, "of release latest: encode: %v\n", err)
			return exitUsage
		}
		return code
	}
	if code == exitOK {
		fmt.Fprintln(stdout, res.Latest)
	} else if code == exitNoSource {
		fmt.Fprintf(stderr, "of release latest: %s: release source kind is none\n", agent)
	}
	return code
}

// latestRelease resolves agent's release source and asks its registry.
func latestRelease(repoRoot, agent string) (releaseLatestResult, int) {
	res := releaseLatestResult{Agent: agent}
	src, err := readReleaseSource(repoRoot, agent)
	if err != nil {
		res.Reason = err.Error()
		return res, exitUsage
	}
	res.Kind, res.ID, res.Major = src.Kind, src.ID, src.Major
	if src.Kind == releaseKindNone {
		return res, exitNoSource
	}
	cands, err := listStableVersions(src)
	if err != nil {
		res.Reason = err.Error()
		return res, exitUsage
	}
	best, ok := newestMatching(cands, src.Major)
	if !ok {
		res.Reason = fmt.Sprintf("%s:%s lists no stable release%s (%d stable version(s) seen, none matching)",
			src.Kind, src.ID, majorSuffix(src.Major), len(cands))
		return res, exitUsage
	}
	res.Latest = best
	return res, exitOK
}

func majorSuffix(major string) string {
	if major == "" {
		return ""
	}
	return " in " + major
}

// readReleaseSource returns agent's meta.release_sources entry, decoded
// strictly. An agent with no entry is an error: "no source declared" must not
// read as "nothing newer" (an agent with kind none declares that on purpose).
func readReleaseSource(repoRoot, agent string) (releaseSource, error) {
	cat, err := loadWriteCatalog(repoRoot)
	if err != nil {
		return releaseSource{}, err
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(cat.Meta, &meta); err != nil || meta == nil {
		return releaseSource{}, fmt.Errorf("catalog meta is not a JSON object: %s", cat.Meta)
	}
	var sources map[string]json.RawMessage
	if err := json.Unmarshal(meta[metaReleaseSources], &sources); err != nil || sources == nil {
		return releaseSource{}, fmt.Errorf("meta.%s is missing or not an object keyed by agent", metaReleaseSources)
	}
	raw, ok := sources[agent]
	if !ok {
		return releaseSource{}, fmt.Errorf("%q has no meta.%s entry (set one with `of agent update --release-source`)", agent, metaReleaseSources)
	}
	src, err := decodeReleaseSource(raw)
	if err != nil {
		return releaseSource{}, fmt.Errorf("meta.%s[%q]: %w", metaReleaseSources, agent, err)
	}
	return src, nil
}

// stableVersionRe is a release that is not a prerelease: 2 to 4 numeric parts
// and nothing after. A "-rc.2", a "+build" and a "0.0.0-dev-…" tag are all
// refused by it, whatever the registry's own prerelease flag says.
var stableVersionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+){1,3}$`)

// tagVersionRe pulls the version off the end of a GitHub tag: "v2.1.4",
// "rust-v0.147.0" (codex) and "2.1.4" all end in the version.
var tagVersionRe = regexp.MustCompile(`(?:^|[^0-9.])v?([0-9]+(?:\.[0-9]+){1,3})$`)

var releaseHTTP = &http.Client{Timeout: 30 * time.Second}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return strings.TrimRight(v, "/")
	}
	return def
}

// candidate is one stable release a registry lists. Published is when it was
// released (zero when the registry did not say); Preferred marks the version the
// registry itself names as its latest (npm's dist-tags.latest, PyPI's
// info.version).
type candidate struct {
	Version   string
	Published time.Time
	Preferred bool
}

// listStableVersions returns every stable release the registry lists for src,
// with its publication time where the registry gives one. "Latest" is the most
// recently published release, never the numerically largest version: hermes
// moved from calendar tags (v2026.9.24) to semver (v1.0.8), and the larger
// number is ten weeks older.
func listStableVersions(src releaseSource) ([]candidate, error) {
	switch src.Kind {
	case "npm":
		return npmVersions(src.ID)
	case "pypi":
		return pypiVersions(src.ID)
	case "github":
		return githubVersions(src.ID)
	}
	// check() refused every other kind when the entry was decoded, but a
	// registry added to releaseIDRe without an arm here must fail loudly.
	return nil, fmt.Errorf("no lookup is implemented for kind %q", src.Kind)
}

func parseTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04:05.999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func npmVersions(id string) ([]candidate, error) {
	// A scoped name's "/" is escaped: the registry serves @scope%2Fname. The
	// full document, not the abbreviated install one: only it carries "time".
	u := envOr(envNPMRegistry, defaultNPMRegistry) + "/" + strings.Replace(id, "/", "%2F", 1)
	var doc struct {
		DistTags map[string]string          `json:"dist-tags"`
		Versions map[string]json.RawMessage `json:"versions"`
		Time     map[string]string          `json:"time"`
	}
	if err := getJSON(u, "application/json", &doc); err != nil {
		return nil, err
	}
	var out []candidate
	for v := range doc.Versions {
		if stableVersionRe.MatchString(v) {
			out = append(out, candidate{Version: v, Published: parseTime(doc.Time[v]), Preferred: doc.DistTags["latest"] == v})
		}
	}
	return out, nil
}

func pypiVersions(id string) ([]candidate, error) {
	u := envOr(envPyPIURL, defaultPyPIURL) + "/pypi/" + url.PathEscape(id) + "/json"
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
		Releases map[string][]struct {
			Yanked   bool   `json:"yanked"`
			Uploaded string `json:"upload_time_iso_8601"`
			Legacy   string `json:"upload_time"`
		} `json:"releases"`
	}
	if err := getJSON(u, "application/json", &doc); err != nil {
		return nil, err
	}
	var out []candidate
	for v, files := range doc.Releases {
		if !stableVersionRe.MatchString(v) {
			continue
		}
		// A release whose every file is yanked is withdrawn; one with no files
		// at all was never uploaded. Its time is its earliest live upload.
		live := false
		var when time.Time
		for _, f := range files {
			if f.Yanked {
				continue
			}
			live = true
			t := parseTime(firstNonEmpty(f.Uploaded, f.Legacy))
			if when.IsZero() || (!t.IsZero() && t.Before(when)) {
				when = t
			}
		}
		if live {
			out = append(out, candidate{Version: v, Published: when, Preferred: doc.Info.Version == v})
		}
	}
	return out, nil
}

func githubVersions(id string) ([]candidate, error) {
	u := envOr(envGitHubAPI, defaultGitHubAPI) + "/repos/" + id + "/releases?per_page=100"
	var doc []struct {
		Tag        string `json:"tag_name"`
		Prerelease bool   `json:"prerelease"`
		Draft      bool   `json:"draft"`
		Published  string `json:"published_at"`
	}
	if err := getJSON(u, "application/vnd.github+json", &doc); err != nil {
		return nil, err
	}
	var out []candidate
	for _, r := range doc {
		if r.Prerelease || r.Draft {
			continue
		}
		if m := tagVersionRe.FindStringSubmatch(r.Tag); m != nil && stableVersionRe.MatchString(m[1]) {
			out = append(out, candidate{Version: m[1], Published: parseTime(r.Published)})
		}
	}
	return out, nil
}

// A lookup that failed is tried again: one stream error of a registry ended a
// whole night before it drove anything, and the same lookup worked two minutes
// later (#2233).
const (
	lookupTries = 3
	// envLookupPause overrides the pause between two tries (a Go duration), for
	// tests.
	envLookupPause     = "IRRLICHT_RELEASE_RETRY_PAUSE"
	defaultLookupPause = 20 * time.Second
)

func lookupPause() time.Duration {
	if d, err := time.ParseDuration(os.Getenv(envLookupPause)); err == nil && d >= 0 {
		return d
	}
	return defaultLookupPause
}

// getJSON fetches u and decodes a 200 response into v, in at most lookupTries
// tries. Anything else, a transport error, a non-200, a body that is not the
// expected JSON, is an error, never an empty answer.
func getJSON(u, accept string, v any) error {
	for try := 1; ; try++ {
		err := getJSONOnce(u, accept, v)
		if err == nil {
			return nil
		}
		if try == lookupTries {
			return fmt.Errorf("%w (tried %d times)", err, try)
		}
		time.Sleep(lookupPause())
	}
}

func getJSONOnce(u, accept string, v any) error {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "irrlicht-onboarding-factory")
	resp, err := releaseHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("lookup failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("lookup failed: %s answered %s", req.URL.Host, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(v); err != nil {
		return fmt.Errorf("lookup failed: the response is not the expected JSON: %w", err)
	}
	return nil
}

// newestMatching returns the release to call latest among cands whose first
// part is major's N ("2.x"), or among all when major is "": the version the
// registry itself names as latest when it matches, else the most recently
// published. Releases with no publication time lose to any that has one and
// are ordered numerically among themselves.
func newestMatching(cands []candidate, major string) (string, bool) {
	var best *candidate
	for i := range cands {
		c := &cands[i]
		if major != "" && strings.SplitN(c.Version, ".", 2)[0] != strings.TrimSuffix(major, ".x") {
			continue
		}
		if best == nil || newerRelease(*c, *best) {
			best = c
		}
	}
	if best == nil {
		return "", false
	}
	return best.Version, true
}

func newerRelease(a, b candidate) bool {
	switch {
	case a.Preferred != b.Preferred:
		return a.Preferred
	case !a.Published.Equal(b.Published):
		return a.Published.After(b.Published)
	}
	return compareVersions(a.Version, b.Version) > 0
}

// compareVersions orders two stable versions numerically, part by part; a
// missing part is 0.
func compareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		x, y := versionPart(pa, i), versionPart(pb, i)
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func versionPart(parts []string, i int) int {
	if i >= len(parts) {
		return 0
	}
	n, err := strconv.Atoi(parts[i])
	if err != nil {
		return 0
	}
	return n
}
