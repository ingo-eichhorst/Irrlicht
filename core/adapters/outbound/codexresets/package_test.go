package codexresets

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
		t.Error("grant-all must never run codex with the user's login")
	}
	text := p.Title + " " + p.FeatureUnlocked + " " + p.Touches + " " + p.Detail
	for _, s := range []string{"`codex " + strings.Join(appServerArgs, " ") + "`", "~/" + installerFolder, "never from PATH",
		"in your home folder", homeVariable, "OpenAI", "cannot use a reset", "four fixed messages", "at most once an hour", "every 12 hours",
		"may renew its login", "status, title and expiry date", "No prompt is sent", "OpenAI may object", "another account is refused", "up to 24 hours"} {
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
