package minimaxaccountapi

import (
	"os"
	"strings"
	"testing"

	"irrlicht/core/adapters/outbound/accountquota"
	"irrlicht/core/domain/agent"
)

// Target of K5 in tools/lib/minimax-coding-plan-mutations_test.sh.
func TestKeyProvider_RoutesOnlyThePlansTwoHosts(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://api.minimax.io/anthropic":              true,
		"https://api.minimax.cn/anthropic":              true,
		"https://API.MiniMax.CN:443/anthropic":          true,
		"https://api-us.minimax.io/anthropic":           false,
		"https://api.minimax.io.example.com/anthropic":  false,
		"https://gateway.example.com/api.minimax.cn/v1": false,
		"https://platform.minimax.io/docs":              false,
		"https://minimax.io/anthropic":                  false,
		"":                                              false,
	} {
		if got := KeyProvider.Routes(endpoint); got != want {
			t.Errorf("Routes(%q) = %v, want %v", endpoint, got, want)
		}
	}
}

func TestDestinations_OnePerRegion(t *testing.T) {
	if _, err := accountquota.NewHTTPTransport(Destinations()); err != nil {
		t.Fatalf("the transport refuses the destinations: %v", err)
	}
	urls := map[string]string{}
	for _, d := range Destinations() {
		if d.Method != "GET" || d.Body != nil || d.Headers["Accept"] != "application/json" || len(d.Headers) != 1 {
			t.Errorf("destination = %+v, want a plain GET", d)
		}
		urls[d.Key] = d.URL
	}
	for host, want := range map[string]string{
		"api.minimax.io":    "https://api.minimax.io/backend/account/token_plan/remains_percent",
		"api.minimax.cn":    "https://api.minimax.cn/backend/account/token_plan/remains_percent",
		"api-us.minimax.io": "",
		"api.minimaxi.com":  "",
		"":                  "",
	} {
		if got := urls[DestinationKeyFor(host)]; got != want {
			t.Errorf("a key for %q goes to %q, want %q", host, got, want)
		}
	}
	if len(urls) != 2 {
		t.Errorf("destinations = %v, want two", urls)
	}
	if hosts := KeyProvider.Hosts(); len(hosts) != 2 || hosts[0] != Host || hosts[1] != HostChina {
		t.Errorf("hosts = %v, want %s and %s", hosts, Host, HostChina)
	}
	if a := Auth(); a.Header != "Authorization" || a.Prefix != "Bearer " {
		t.Errorf("Auth = %+v", a)
	}
}

// TestPermissionDeclaration_NamesWhatItCovers holds the consent text to the
// constants the code runs on.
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
		"GET " + QuotaURL,
		"GET " + QuotaURLChina,
		"routed to " + HostChina,
		"never to the other one",
		"settings file that set the route",
		".claude/settings.local.json, .claude/settings.json",
		// claudesettings.userSource: the variable moves the user file.
		"settings.json in CLAUDE_CONFIG_DIR",
		"does not begin with " + PlanKeyPrefix,
		"process environment is not read",
		"once a minute",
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

// TestMinimaxDestinations_NeverDialInTheOrdinarySuite: no production file in
// this package constructs a transport, and the one file that sends through one
// carries the live_probe build tag on its first line, so a tagless `go test`
// never compiles a call that could reach MiniMax. (This file builds a
// transport to check the destinations and sends nothing through it.)
func TestMinimaxDestinations_NeverDialInTheOrdinarySuite(t *testing.T) {
	const liveProbeFile = "minimaxaccountapi_live_probe_test.go"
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
