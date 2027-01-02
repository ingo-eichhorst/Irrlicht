package agentcli

import (
	"context"
	"testing"
)

// What Find, Environment and Command promise is tested with the programs they run, in
// antigravityusage and codexresets.

// TestNoCredential: the source has none to read.
func TestNoCredential(t *testing.T) {
	cred, err := NoCredential{}.Resolve(context.Background())
	if err != nil || !cred.IsZero() {
		t.Errorf("Resolve = %v, %v, want the zero Credential", cred, err)
	}
}
