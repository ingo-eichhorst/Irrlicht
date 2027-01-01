package kimiaccountapi

import (
	"os"
	"strings"
	"testing"

	"irrlicht/core/adapters/outbound/accountquota"
	"irrlicht/core/domain/agent"
)

// Target of K3 in tools/lib/kimi-plan-quota-mutations_test.sh. How a host is read from
// a route is pinned in routedkey/regions_test.go.
func TestKeyProvider_RoutesOnlyThePlansTwoHosts(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://api.kimi.ai/coding/":              true,
		"https://api.kimi.com/coding/":             true,
		"https://api.moonshot.ai/anthropic":        false,
		"https://api.moonshot.cn/anthropic":        false,
		"https://api.kimi.com.example.com/coding/": false,
		"": false,
	} {
		if got := KeyProvider.Routes(endpoint); got != want {
			t.Errorf("Routes(%q) = %v, want %v", endpoint, got, want)
		}
	}
}

func TestDestinations_OnePerHost(t *testing.T) {
	if _, err := accountquota.NewHTTPTransport(Destinations()); err != nil {
		t.Fatalf("the transport refuses the destinations: %v", err)
	}
	urls := map[string]string{}
	for _, d := range Destinations() {
		// Accept alone: no X-Msh-* header and no User-Agent of another client.
		if d.Method != "GET" || d.Body != nil || d.Headers["Accept"] != "application/json" || len(d.Headers) != 1 {
			t.Errorf("destination = %+v, want a plain GET", d)
		}
		urls[d.Key] = d.URL
	}
	for host, want := range map[string]string{
		"api.kimi.com":    "https://api.kimi.com/coding/v1/usages",
		"api.kimi.ai":     "https://api.kimi.ai/coding/v1/usages",
		"api.moonshot.ai": "",
		"":                "",
	} {
		if got := urls[DestinationKeyFor(host)]; got != want {
			t.Errorf("a key for %q goes to %q, want %q", host, got, want)
		}
	}
	if len(urls) != 2 {
		t.Errorf("destinations = %v, want two", urls)
	}
	if hosts := KeyProvider.Hosts(); len(hosts) != 2 || hosts[0] != Host || hosts[1] != HostGlobal {
		t.Errorf("hosts = %v, want %s and %s", hosts, Host, HostGlobal)
	}
	if a := Auth(); a.Header != "Authorization" || a.Prefix != "Bearer " {
		t.Errorf("Auth = %+v", a)
	}
}

// The consent text is held to the constants the code runs on.
func TestPermissionDeclaration_NamesWhatItCovers(t *testing.T) {
	d := PermissionDeclaration(func() error { return nil }, func() error { return nil })
	if d.Identity.Name != Name || len(d.Permissions) != 1 {
		t.Fatalf("declaration = %+v", d.Identity)
	}
	p := d.Permissions[0]
	if p.Key != agent.AccountAPIPermissionKey || p.Apply == nil || p.Remove == nil {
		t.Errorf("permission = %s, want %s with both effects", p.Key, agent.AccountAPIPermissionKey)
	}
	text := p.Touches + " " + p.Detail
	for _, want := range []string{
		"env.ANTHROPIC_AUTH_TOKEN, else env.ANTHROPIC_API_KEY",
		"GET " + UsagesURL + " or",
		"GET " + UsagesURLGlobal,
		"routed to " + HostGlobal,
		"never to the other one",
		"settings file that set the route",
		".claude/settings.local.json, .claude/settings.json",
		// claudesettings.userSource: the variable moves the user file.
		"settings.json in CLAUDE_CONFIG_DIR",
		"process environment is not read",
		"once a minute",
		"that agent's documentation does not name it",
		`"Kimi Code subscriptions are for interactive use only"`,
		"may block this read or act against your account",
		"has not been tried with a real plan yet",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the consent text does not say %q", want)
		}
	}
	for _, host := range KeyProvider.Hosts() {
		if !strings.Contains(p.FeatureUnlocked, host) {
			t.Errorf("the feature text does not name %s", host)
		}
	}
}

// TestKimiDestinations_NeverDialInTheOrdinarySuite: no production file in this package
// constructs a transport, and the one file that sends through one carries the
// live_probe build tag on its first line, so a tagless `go test` never compiles a call
// that could reach Kimi. (This file builds a transport to check the destinations and
// sends nothing through it.)
func TestKimiDestinations_NeverDialInTheOrdinarySuite(t *testing.T) {
	const liveProbeFile = "live_probe_test.go"
	data, err := os.ReadFile(liveProbeFile)
	if err != nil {
		t.Fatalf("reading %s: %v", liveProbeFile, err)
	}
	if first := strings.SplitN(string(data), "\n", 2)[0]; first != "//go:build live_probe" {
		t.Fatalf("%s's first line is %q, want \"//go:build live_probe\"", liveProbeFile, first)
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || name == liveProbeFile {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("ReadFile %s: %v", name, err)
		}
		// Split, so this file does not name what it looks for.
		forbidden := []string{"net/" + "http\"", ".Fet" + "ch("}
		if !strings.HasSuffix(name, "_test.go") {
			scanned++
			forbidden = append(forbidden, "NewHTTP"+"Transport(")
		}
		for _, f := range forbidden {
			if strings.Contains(string(src), f) {
				t.Errorf("%s contains %q: only the live_probe file may send anything", name, f)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("vacuity: scanned zero production .go files")
	}
}
