package kiroide

import (
	"os"
	"os/exec"
	"testing"

	"irrlicht/core/adapters/inbound/agents/kirov3test"
)

// TestIsLiveKiroProcess exercises the real predicate DiscoverPID trusts a lease
// PID through: alive AND a Kiro IDE argv. A lease left by a crash can name a
// PID the OS has since given to an unrelated process.
func TestIsLiveKiroProcess(t *testing.T) {
	if pid := kirov3test.StartFakeHelper(t); !isLiveKiroProcess(pid) {
		t.Errorf("a live process with a Kiro IDE argv (pid %d): isLiveKiroProcess = false", pid)
	}
	if isLiveKiroProcess(os.Getpid()) {
		t.Error("the test binary itself (alive, no Kiro argv): isLiveKiroProcess = true")
	}
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	if isLiveKiroProcess(dead.Process.Pid) {
		t.Errorf("an exited process (pid %d): isLiveKiroProcess = true", dead.Process.Pid)
	}
}
