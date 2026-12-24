package kirocli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestKiroCLICallsAskForTheirProductionLimits pins what the longer limit of
// substituteKiroCLI would otherwise hide: in production a write gets 5s and
// the version read 2s, because both run while a user watches the consent
// grant, and nothing stretches them.
func TestKiroCLICallsAskForTheirProductionLimits(t *testing.T) {
	const write, version = 5 * time.Second, 2 * time.Second
	for _, d := range []time.Duration{write, version} {
		if got := kiroCLILimit(d); got != d {
			t.Errorf("kiroCLILimit(%s) = %s outside a substitution; production must run under the limit it names", d, got)
		}
	}

	kiroInstallerHome(t)
	var asked []time.Duration
	substituted := kiroCLILimit
	kiroCLILimit = func(production time.Duration) time.Duration {
		asked = append(asked, production)
		return substituted(production)
	}
	t.Cleanup(func() { kiroCLILimit = substituted })

	ctx := context.Background()
	for _, call := range []struct {
		name string
		run  func() error
		want time.Duration
	}{
		{"--version", func() error { _, err := kiroCLIVersion(ctx); return err }, version},
		{"agent create", func() error {
			return kiroAgentCreateFromDefault(ctx, irrlichtAgentName, kiroBuiltinDefaultAgent)
		}, write},
		{"agent set-default", func() error { return kiroAgentSetDefault(ctx, irrlichtAgentName) }, write},
	} {
		asked = nil
		if err := call.run(); err != nil {
			t.Errorf("%s: %v", call.name, err)
		}
		if !slices.Equal(asked, []time.Duration{call.want}) {
			t.Errorf("%s asked for limits %v; want exactly [%s]", call.name, asked, call.want)
		}
	}
}

// TestAHungKiroCLILosesToItsLimit: the limit kiroCLILimit returns is the one
// that ends the call. The script would exit 0 after 30s, so a call that
// ignored the limit returns no error.
func TestAHungKiroCLILosesToItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kiro-cli")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatalf("write hung kiro-cli: %v", err)
	}
	substituteKiroCLI(t, path)
	kiroCLILimit = func(time.Duration) time.Duration { return 100 * time.Millisecond }

	err := kiroAgentSetDefault(context.Background(), irrlichtAgentName)
	if err == nil || !strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("a kiro-cli that hangs returned err=%v; want it killed at its limit", err)
	}
}
