package routedkey

import (
	"testing"

	"irrlicht/core/adapters/inbound/agents/claudesettings"
	"irrlicht/core/domain/session"
)

// regionProvider is testProvider with a second region and a key prefix.
var regionProvider = Provider{ID: "example", Package: "exampleaccountapi", Host: "api.example.com",
	RegionHosts: []string{"api.example.cn"}, KeyPrefix: "plan-"}

func routeOn(t *testing.T, endpoint, env string) *session.RouteObservation {
	t.Helper()
	r := routeTo(t, env)
	r.Endpoint = endpoint
	return r
}

func TestProvider_RegionHostsAreExactToo(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://api.example.com/anthropic":    true,
		"https://api.example.cn/anthropic":     true,
		"https://API.example.CN:443/anthropic": true,
		"https://api.example.cn.evil.test/x":   false,
		"https://evil.test/api.example.cn":     false,
		"https://api.example.cn@evil.test/x":   false,
		"https://api-us.example.com/anthropic": false,
		"https://example.cn/anthropic":         false,
		"https://evil.test/?u=api.example.cn":  false,
	} {
		if got := regionProvider.Routes(endpoint); got != want {
			t.Errorf("Routes(%q) = %v, want %v", endpoint, got, want)
		}
	}
	if (Provider{RegionHosts: []string{"api.example.cn"}}).Routes("https://api.example.cn/") {
		t.Error("a Provider with no Host matched a region")
	}
}

// A key goes with the region the route AND its settings file both name.
func TestReader_KeyBelongsToOneRegion(t *testing.T) {
	r, err := NewReader(regionProvider, claudesettings.ReadEnv)
	if err != nil {
		t.Fatal(err)
	}
	const com, cn = "https://api.example.com/anthropic", "https://API.example.cn/anthropic"
	for name, tc := range map[string]struct{ route, file, host, reason string }{
		"first region":             {com, com, "api.example.com", ""},
		"second region":            {cn, cn, "api.example.cn", ""},
		"route first, file second": {com, cn, "", ReasonOtherRegion},
		"route second, file first": {cn, com, "", ReasonOtherRegion},
		"file elsewhere":           {cn, "https://api-us.example.com", "", ReasonMovedPrefix + "example"},
	} {
		c, err := r.Read(routeOn(t, tc.route, `{"ANTHROPIC_BASE_URL":"`+tc.file+`","ANTHROPIC_AUTH_TOKEN":"plan-k"}`))
		if tc.reason == "" {
			if err != nil || c.Host != tc.host || c.Key.IsZero() {
				t.Errorf("%s: host %q, %v, want a key for %s", name, c.Host, err, tc.host)
			}
			continue
		}
		if err == nil || !c.Key.IsZero() {
			t.Errorf("%s: read a key for %q, want %s", name, c.Host, tc.reason)
			continue
		}
		if got := reasonFor(t, err); got != tc.reason {
			t.Errorf("%s: reason = %s, want %s", name, got, tc.reason)
		}
	}
}

func TestReader_RefusesAKeyWithoutThePrefix(t *testing.T) {
	r, err := NewReader(regionProvider, claudesettings.ReadEnv)
	if err != nil {
		t.Fatal(err)
	}
	const base = `{"ANTHROPIC_BASE_URL":"https://api.example.com",`
	for name, env := range map[string]string{
		"another product's key":  `"ANTHROPIC_AUTH_TOKEN":"api-k"}`,
		"prefix inside":          `"ANTHROPIC_AUTH_TOKEN":"x-plan-k"}`,
		"other case":             `"ANTHROPIC_AUTH_TOKEN":"PLAN-k"}`,
		"in the api key":         `"ANTHROPIC_API_KEY":"api-k"}`,
		"plan key is the second": `"ANTHROPIC_AUTH_TOKEN":"api-k","ANTHROPIC_API_KEY":"plan-k"}`,
	} {
		c, err := r.Read(routeTo(t, base+env))
		if err == nil || !c.Key.IsZero() || c.Fingerprint != "" {
			t.Errorf("%s: read a key, want %s", name, ReasonNotAPlanKey)
			continue
		}
		if got := reasonFor(t, err); got != ReasonNotAPlanKey {
			t.Errorf("%s: reason = %s, want %s", name, got, ReasonNotAPlanKey)
		}
	}
	if _, err := r.Read(routeTo(t, base+`"ANTHROPIC_API_KEY":"plan-k"}`)); err != nil {
		t.Errorf("a plan key in ANTHROPIC_API_KEY: %v", err)
	}
	if _, err := testReader(t).Read(routeTo(t, base+`"ANTHROPIC_AUTH_TOKEN":"api-k"}`)); err != nil {
		t.Errorf("a provider without a prefix refused a key: %v", err)
	}
}
