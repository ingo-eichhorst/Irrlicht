package copilotaccountapi

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/adapters/outbound/accountquota"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
	"irrlicht/core/ports/outbound"
)

// TestPackage_NeverBuildsATransport: no .go file here, tests included, imports
// net/http or builds an accountquota transport, so nothing in this package can
// reach api.github.com. This file is left out of its own scan because it names
// what it forbids, and checks the destination with the constructor alone.
func TestPackage_NeverBuildsATransport(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, name := range files {
		if name == "package_test.go" {
			continue
		}
		scanned++
		for _, forbidden := range []string{"NewHTTPTransport(", `"net/http"`, `"net"`} {
			if strings.Contains(string(readFile(t, name)), forbidden) {
				t.Errorf("%s contains %s: nothing in this package may dial", name, forbidden)
			}
		}
	}
	if scanned < 6 {
		t.Fatalf("vacuity: scanned only %d files", scanned)
	}
}

// TestDestination_IsTheOneReviewedRequest pins it, and that the transport
// accepts it. Nothing is sent.
func TestDestination_IsTheOneReviewedRequest(t *testing.T) {
	d := Destination()
	if d.URL != "https://api.github.com/copilot_internal/user" || d.Method != "GET" || d.Key != DestinationKey {
		t.Errorf("destination = %+v", d)
	}
	if a := Auth(); a.Header != "Authorization" || a.Prefix != "Bearer " {
		t.Errorf("auth = %+v", a)
	}
	if _, err := accountquota.NewHTTPTransport([]outbound.FixedDestination{d}); err != nil {
		t.Errorf("the transport refuses the destination: %v", err)
	}
}

// TestPermission_TextNamesWhatTheCodeTouches takes every name the text must
// state from the code that acts on it.
func TestPermission_TextNamesWhatTheCodeTouches(t *testing.T) {
	nop := func() error { return nil }
	a := PermissionDeclaration(nop, nop)
	if a.Identity.Name != Name || len(a.Permissions) != 1 {
		t.Fatalf("declaration = %+v, want one permission on %s", a, Name)
	}
	p := a.Permissions[0]
	if p.Key != agent.AccountAPIPermissionKey || p.Kind != permission.KindObserve || p.Apply == nil || p.Remove == nil {
		t.Errorf("permission = %+v", p)
	}
	if !p.RequiresExplicitGrant {
		t.Error("grant-all must never assert the user's account link, nor run gh for their login")
	}
	u, err := url.Parse(UserURL)
	if err != nil {
		t.Fatal(err)
	}
	must := append([]string{"gh " + strings.Join(loginArgs, " "), "GET " + UserURL, u.Host, AttributionEvidence,
		"never from PATH", "same GitHub account", "not document", "organization or enterprise", "own model key"}, tokenVariables...)
	text := p.Title + " " + p.FeatureUnlocked + " " + p.Touches + " " + p.Detail
	for _, s := range must {
		if !strings.Contains(text, s) {
			t.Errorf("the permission text does not name %q", s)
		}
	}
}

// TestPackage_NeverUnwrapsTheLogin: this package makes a Credential and never
// opens one.
func TestPackage_NeverUnwrapsTheLogin(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), ".Reveal(") {
			t.Errorf("%s unwraps the login", name)
		}
	}
	if scanned < 5 {
		t.Fatalf("vacuity: scanned only %d production files", scanned)
	}
}
