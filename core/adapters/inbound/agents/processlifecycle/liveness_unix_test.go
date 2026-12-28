//go:build darwin || linux

package processlifecycle

import (
	"os"
	"os/exec"
	"testing"
)

// TestIsGone: only the kernel's "no such process" counts. Process 1 answers a
// signal with EPERM to anyone but root, and is as alive as can be.
func TestIsGone(t *testing.T) {
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		pid  int
		want bool
	}{
		{"an ended process", ended.Process.Pid, true},
		{"this process", os.Getpid(), false},
		{"another user's process", 1, false},
		{"no process id", 0, false},
		{"a process group", -ended.Process.Pid, false},
	} {
		if got := IsGone(tc.pid); got != tc.want {
			t.Errorf("%s: IsGone(%d) = %v, want %v", tc.name, tc.pid, got, tc.want)
		}
	}
}
