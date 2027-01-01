package antigravityusage

import (
	"context"
	"strings"
	"testing"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/permission"
)

// TestPermission_TextNamesWhatTheCodeTouches takes every name the text must state
// from the code that acts on it.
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
		t.Error("grant-all must never give the user's word on their account, nor run agy for them")
	}
	text := p.Title + " " + p.FeatureUnlocked + " " + p.Touches + " " + p.Detail
	for _, s := range []string{"`agy " + strings.Join(usageArgs, " ") + "`", "~/" + installerFolder, "never from PATH",
		"in your home folder", "Google", AttributionEvidence, "desktop app", "No prompt is sent", "Google may object"} {
		if !strings.Contains(text, s) {
			t.Errorf("the permission text does not name %q", s)
		}
	}
}

// TestNoCredential: the source has none to read.
func TestNoCredential(t *testing.T) {
	cred, err := NoCredential{}.Resolve(context.Background())
	if err != nil || !cred.IsZero() {
		t.Errorf("Resolve = %v, %v, want the zero Credential", cred, err)
	}
}
