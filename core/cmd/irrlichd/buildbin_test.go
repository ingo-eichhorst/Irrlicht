package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"irrlicht/core/adapters/outbound/git/gittest"
)

// TestMain owns the irrlichd, irrlicht-ls and irrlichtrelay binaries the
// subprocess tests share, so they are removed after the run rather than leaked
// into the temp dir. It also primes git before any test runs; see package gittest
// (#2047).
func TestMain(m *testing.M) {
	gittest.PrimeOrExit()
	code := m.Run()
	sharedBin.remove()
	sharedLS.remove()
	sharedRelay.remove()
	os.Exit(code)
}

// sharedBinary is a lazily built program shared by every test that needs a real
// process.
type sharedBinary struct {
	once sync.Once
	dir  string
	path string
	err  error
}

var sharedBin, sharedLS, sharedRelay sharedBinary

func (b *sharedBinary) remove() {
	if b.dir != "" {
		_ = os.RemoveAll(b.dir)
	}
}

// buildIrrlichd compiles the daemon once per test binary and returns its path.
//
// Built lazily rather than eagerly in TestMain so an unrelated `go test -run …`
// does not pay for it, and shared rather than per-test because two tests need a
// real binary — the startup smoke test and the beacon's process-level
// exit-code test — and compiling the same unchanged package twice costs about
// 0.8s of a suite that otherwise finishes in a fraction of a second.
func buildIrrlichd(t *testing.T) string {
	t.Helper()
	return sharedBin.build(t, "irrlichd", ".")
}

// buildIrrlichtLS does the same for the irrlicht-ls command.
func buildIrrlichtLS(t *testing.T) string {
	t.Helper()
	return sharedLS.build(t, "irrlicht-ls", "../irrlicht-ls")
}

// buildIrrlichtRelay does the same for the relay.
func buildIrrlichtRelay(t *testing.T) string {
	t.Helper()
	return sharedRelay.build(t, "irrlichtrelay", "../irrlichtrelay")
}

func (b *sharedBinary) build(t *testing.T, name, pkg string) string {
	t.Helper()
	b.once.Do(func() {
		if b.dir, b.err = os.MkdirTemp("", name+"-build"); b.err != nil {
			return
		}
		b.path = filepath.Join(b.dir, name)
		if out, err := exec.Command("go", "build", "-o", b.path, pkg).CombinedOutput(); err != nil {
			b.err = fmt.Errorf("%w\n%s", err, out)
		}
	})
	if b.err != nil {
		t.Fatalf("build %s: %v", name, b.err)
	}
	return b.path
}
