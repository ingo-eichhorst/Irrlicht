package openrouteraccountapi

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents/claudesettings"
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

// The target of O9 in tools/lib/openrouter-balance-mutations_test.sh.
func TestKeyProvider_RoutesOnlyOpenRoutersHost(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://openrouter.ai/api":                    true,
		"https://OPENROUTER.AI:443/api":                true,
		"https://openrouter.ai.example.com/api":        false,
		"https://api.openrouter.ai/api":                false,
		"https://notopenrouter.ai/api":                 false,
		"https://gateway.example.com/openrouter.ai/v1": false,
		"https://openrouter.ai@example.com/api":        false,
		"https://api.deepseek.com/anthropic":           false,
		"":                                             false,
	} {
		if got := KeyProvider.Routes(endpoint); got != want {
			t.Errorf("Routes(%q) = %v, want %v", endpoint, got, want)
		}
	}
}

// Once the file that set the route names another host, the key in it may be
// another provider's, and sending it to OpenRouter would disclose it.
func TestKey_UsedOnlyWhileTheFileRoutesToOpenRouter(t *testing.T) {
	r, err := routedkey.NewReader(KeyProvider, claudesettings.ReadEnv)
	if err != nil {
		t.Fatal(err)
	}
	for base, wantReason := range map[string]string{
		"https://openrouter.ai/api":             "",
		"https://api.deepseek.com/anthropic":    "settings-file-no-longer-routes-to-openrouter",
		"https://openrouter.ai.example.com/api": "settings-file-no-longer-routes-to-openrouter",
	} {
		file := filepath.Join(t.TempDir(), "settings.json")
		// ANTHROPIC_API_KEY is empty, as OpenRouter's Claude Code guide
		// prescribes.
		if err := os.WriteFile(file, []byte(`{"env":{"ANTHROPIC_BASE_URL":"`+base+`","ANTHROPIC_AUTH_TOKEN":"k","ANTHROPIC_API_KEY":""}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		cred, err := r.Read(&session.RouteObservation{Status: session.RouteObserved,
			Endpoint: "https://openrouter.ai/api", SettingsFile: file})
		if wantReason == "" {
			if err != nil || cred.Key.Reveal() != "k" {
				t.Errorf("%s: %v, want the key", base, err)
			}
			continue
		}
		var unavailable *routedkey.UnavailableError
		if !errors.As(err, &unavailable) || unavailable.Reason != wantReason || !cred.Key.IsZero() {
			t.Errorf("file now names %s: err = %v, want %s and no key", base, err, wantReason)
		}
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
	wants := []string{
		"env.ANTHROPIC_AUTH_TOKEN, else env.ANTHROPIC_API_KEY",
		"settings file that set that route",
		"settings.json in CLAUDE_CONFIG_DIR",
		"exists only in the process environment is not read",
		"(BYOK) shows no balance",
		"opaque reference",
		"new at every daemon start",
		"once a minute",
	}
	for _, dest := range Destinations() {
		wants = append(wants, dest.Method+" "+dest.URL)
	}
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("the consent text does not say %q", want)
		}
	}
}

func TestDestinations_HaveTheReviewedRequestShape(t *testing.T) {
	want := map[string]string{
		"openrouter-account-api-key":     "https://openrouter.ai/api/v1/key",
		"openrouter-account-api-credits": "https://openrouter.ai/api/v1/credits",
	}
	got := Destinations()
	if len(got) != len(want) {
		t.Fatalf("%d destinations, want %d", len(got), len(want))
	}
	for _, d := range got {
		if d.URL != want[d.Key] || d.Method != "GET" || d.Body != nil {
			t.Errorf("destination = %+v, want a GET of %q", d, want[d.Key])
		}
	}
	if a := Auth(); a.Header != "Authorization" || a.Prefix != "Bearer " {
		t.Errorf("Auth = %+v", a)
	}
}

// TestOpenRouterDestinations_NeverDialInTheOrdinarySuite: no production file
// in this package constructs a transport, and the one file that does carries
// the live_probe build tag on its first line, so a tagless `go test` never
// compiles a call that could reach openrouter.ai.
func TestOpenRouterDestinations_NeverDialInTheOrdinarySuite(t *testing.T) {
	const liveProbeFile = "openrouteraccountapi_live_probe_test.go"
	data, err := os.ReadFile(liveProbeFile)
	if err != nil {
		t.Fatal(err)
	}
	if first := strings.SplitN(string(data), "\n", 2)[0]; first != "//go:build live_probe" {
		t.Fatalf("%s's first line is %q, want \"//go:build live_probe\"", liveProbeFile, first)
	}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, name := range sources {
		if name == liveProbeFile || name == "routing_test.go" { // this file names what it looks for
			continue
		}
		scanned++
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "NewHTTPTransport(") || strings.Contains(string(src), "net/http") {
			t.Errorf("%s builds or imports a transport — only the live_probe file may", name)
		}
	}
	if scanned < 4 {
		t.Fatalf("scanned %d files; the package was not read", scanned)
	}
}
