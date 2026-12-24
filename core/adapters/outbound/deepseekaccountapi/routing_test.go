package deepseekaccountapi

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

// TestKeyProvider_RoutesOnlyDeepSeeksHost is the target of D4 in
// tools/lib/deepseek-balance-sweep-mutations_test.sh.
func TestKeyProvider_RoutesOnlyDeepSeeksHost(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://api.deepseek.com/anthropic":              true,
		"https://API.DEEPSEEK.COM:443/anthropic":          true,
		"https://api.deepseek.com.example.com/anthropic":  false,
		"https://gateway.example.com/api.deepseek.com/v1": false,
		"https://api-docs.deepseek.com/":                  false,
		"https://deepseek.com/anthropic":                  false,
		"https://openrouter.ai/api":                       false,
		"":                                                false,
	} {
		if got := KeyProvider.Routes(endpoint); got != want {
			t.Errorf("Routes(%q) = %v, want %v", endpoint, got, want)
		}
	}
}

// TestKey_UsedOnlyWhileTheFileRoutesToDeepSeek is the target of D5: once the
// file that set the route names another host, the key in it may be another
// provider's, and sending it to DeepSeek would disclose it.
func TestKey_UsedOnlyWhileTheFileRoutesToDeepSeek(t *testing.T) {
	r, err := routedkey.NewReader(KeyProvider, claudesettings.ReadEnv)
	if err != nil {
		t.Fatal(err)
	}
	for base, wantReason := range map[string]string{
		"https://api.deepseek.com/anthropic":             "",
		"https://openrouter.ai/api":                      "settings-file-no-longer-routes-to-deepseek",
		"https://api.deepseek.com.example.com/anthropic": "settings-file-no-longer-routes-to-deepseek",
	} {
		file := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(file, []byte(`{"env":{"ANTHROPIC_BASE_URL":"`+base+`","ANTHROPIC_AUTH_TOKEN":"k"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		cred, err := r.Read(&session.RouteObservation{Status: session.RouteObserved,
			Endpoint: "https://api.deepseek.com/anthropic", SettingsFile: file})
		if wantReason == "" {
			if err != nil || cred.Key.IsZero() {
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
	for _, want := range []string{
		"env.ANTHROPIC_AUTH_TOKEN, else env.ANTHROPIC_API_KEY",
		"GET " + BalanceURL,
		"settings file that set that route",
		// claudesettings.userSource: the variable moves the user file.
		"settings.json in CLAUDE_CONFIG_DIR",
		"process environment is not read",
		"opaque reference",
		"new at every daemon start",
		"once a minute",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the consent text does not say %q", want)
		}
	}
}
