package routedkey

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents/claudesettings"
	"irrlicht/core/domain/session"
)

var testProvider = Provider{ID: "example", Package: "exampleaccountapi", Host: "api.example.com"}

func testReader(t *testing.T) *Reader {
	t.Helper()
	r, err := NewReader(testProvider, claudesettings.ReadEnv)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// routeTo writes a settings file with the given env block and returns a route
// observed from it. The route always names the provider's host; the file says
// whatever the test needs.
func routeTo(t *testing.T, env string) *session.RouteObservation {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(p, []byte(`{"env":`+env+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return &session.RouteObservation{Status: session.RouteObserved, Endpoint: "https://api.example.com/anthropic",
		Source: "settings:local", SettingsFile: p}
}

func reasonFor(t *testing.T, err error) string {
	t.Helper()
	var u *UnavailableError
	if !errors.As(err, &u) {
		t.Fatalf("err = %v, want an UnavailableError", err)
	}
	if u.Package != testProvider.Package {
		t.Errorf("error names package %q, want %q", u.Package, testProvider.Package)
	}
	return u.Reason
}

func TestProvider_RoutesOnlyItsExactHost(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://api.example.com/anthropic":            true,
		"https://API.Example.com/anthropic":            true,
		"https://api.example.com:443/anthropic":        true,
		"https://api.example.com.evil.test/x":          false,
		"https://evil.test/api.example.com":            false,
		"https://api.example.com@evil.test/x":          false,
		"https://evil.test/?u=https://api.example.com": false,
		"https://example.com/anthropic":                false,
		"api.example.com/anthropic":                    false,
		"":                                             false,
	} {
		if got := testProvider.Routes(endpoint); got != want {
			t.Errorf("Routes(%q) = %v, want %v", endpoint, got, want)
		}
	}
	for _, endpoint := range []string{"", "/path", "https://api.example.com"} {
		if (Provider{}).Routes(endpoint) {
			t.Errorf("a Provider with no Host matched %q", endpoint)
		}
	}
}

func TestReader_PrefersTheAuthTokenAndSkipsAnEmptyOne(t *testing.T) {
	r := testReader(t)
	for name, tc := range map[string]struct{ env, key string }{
		"token over api key": {`{"ANTHROPIC_BASE_URL":"https://api.example.com","ANTHROPIC_AUTH_TOKEN":"tok","ANTHROPIC_API_KEY":"api"}`, "tok"},
		"empty token":        {`{"ANTHROPIC_BASE_URL":"https://api.example.com","ANTHROPIC_AUTH_TOKEN":"","ANTHROPIC_API_KEY":"api"}`, "api"},
		"empty api key":      {`{"ANTHROPIC_BASE_URL":"https://api.example.com","ANTHROPIC_AUTH_TOKEN":"tok","ANTHROPIC_API_KEY":""}`, "tok"},
	} {
		c, err := r.Read(routeTo(t, tc.env))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if c.Fingerprint != r.Fingerprint(tc.key) {
			t.Errorf("%s: read another key than %q", name, tc.key)
		}
	}
}

func TestReader_ClassifiesWhatItCannotRead(t *testing.T) {
	r := testReader(t)
	gone := routeTo(t, `{}`)
	gone.SettingsFile += ".gone"
	fromEnv := routeTo(t, `{}`)
	fromEnv.SettingsFile, fromEnv.Source = "", "env:ANTHROPIC_BASE_URL"
	// Set in this process only: a key that exists only in an environment must
	// never be the one returned.
	t.Setenv(keyAuthToken, "process-env-key")
	t.Setenv(keyBaseURL, "https://api.example.com")

	for name, tc := range map[string]struct {
		route  *session.RouteObservation
		reason string
	}{
		"no route":                {nil, ReasonRouteNotFromSettings},
		"route from the env":      {fromEnv, ReasonRouteNotFromSettings},
		"file gone":               {gone, ReasonSettingsUnreadable},
		"moved to another host":   {routeTo(t, `{"ANTHROPIC_BASE_URL":"https://api.other.test","ANTHROPIC_AUTH_TOKEN":"k"}`), ReasonMovedPrefix + "example"},
		"lookalike host":          {routeTo(t, `{"ANTHROPIC_BASE_URL":"https://api.example.com.evil.test","ANTHROPIC_AUTH_TOKEN":"k"}`), ReasonMovedPrefix + "example"},
		"no base url in the file": {routeTo(t, `{"ANTHROPIC_AUTH_TOKEN":"k"}`), ReasonMovedPrefix + "example"},
		"no key":                  {routeTo(t, `{"ANTHROPIC_BASE_URL":"https://api.example.com"}`), ReasonNoKey},
	} {
		c, err := r.Read(tc.route)
		if err == nil {
			t.Errorf("%s: read a key, want %s", name, tc.reason)
			continue
		}
		if got := reasonFor(t, err); got != tc.reason {
			t.Errorf("%s: reason = %s, want %s", name, got, tc.reason)
		}
		if !c.Key.IsZero() || c.Fingerprint != "" {
			t.Errorf("%s: a refused read still returned a credential", name)
		}
	}
}

// TestCredential_RefNamesTheKeyWithoutHoldingIt: the ref is published on a
// session, so it must be short, stable for one key, different for two, new for
// a new salt, and taken from the salted fingerprint rather than the key.
func TestCredential_RefNamesTheKeyWithoutHoldingIt(t *testing.T) {
	const key = "sk-0123456789abcdef0123456789abcdef"
	env := func(k string) string {
		return `{"ANTHROPIC_BASE_URL":"https://api.example.com","ANTHROPIC_AUTH_TOKEN":"` + k + `"}`
	}
	r := testReader(t)
	read := func(r *Reader, k string) string {
		c, err := r.Read(routeTo(t, env(k)))
		if err != nil {
			t.Fatal(err)
		}
		return c.Ref()
	}
	ref := read(r, key)
	if len(ref) != refLength {
		t.Fatalf("ref %q has %d characters, want %d", ref, len(ref), refLength)
	}
	if ref != read(r, key) {
		t.Error("one key got two refs from one reader")
	}
	if ref == read(r, key+"x") {
		t.Error("two keys got one ref")
	}
	if ref == read(testReader(t), key) {
		t.Error("two daemons' readers gave one key the same ref: the salt is not per reader")
	}
	if ref != r.Fingerprint(key)[:refLength] {
		t.Errorf("ref = %q, want the start of the salted fingerprint", ref)
	}
}

// TestNoProductionFileSendsOrUnwraps: this package hands out keys, so it must
// not be able to send one or read one back.
func TestNoProductionFileSendsOrUnwraps(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"NewHTTPTransport(", "net/http\"", ".Reveal()"} {
			if strings.Contains(string(src), forbidden) {
				t.Errorf("%s contains %q", name, forbidden)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("vacuity: scanned no production file")
	}
}
