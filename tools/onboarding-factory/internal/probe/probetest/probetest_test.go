package probetest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWriteScriptRunsNothingOfTheScript: the first exec stops at the guard, so
// what the script does happens only when the test itself runs it.
func TestWriteScriptRunsNothingOfTheScript(t *testing.T) {
	dir := t.TempDir()
	script, ran := filepath.Join(dir, "agent.sh"), filepath.Join(dir, "ran")
	WriteScript(t, script, "#!/bin/sh\necho x >> '"+ran+"'\nexit 3\n")
	if b, err := os.ReadFile(ran); err == nil {
		t.Fatalf("the first run reached the script's body: %q", b)
	}
	err := exec.Command(script).Run() // #nosec G204 -- the script written above
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 3 {
		t.Fatalf("running the script returned %v; want its own exit 3", err)
	}
	if b, _ := os.ReadFile(ran); string(b) != "x\n" {
		t.Fatalf("the script's body wrote %q; want one line, from the one real run", b)
	}
}

// TestFirstRunRefusesAScriptWithoutTheGuard: a script that ran for real, or
// one that never ends, must fail the test that asked for it, and not read as
// one that is ready.
func TestFirstRunRefusesAScriptWithoutTheGuard(t *testing.T) {
	for name, body := range map[string]string{
		"it exits by itself": "exit 3\n",
		"it never ends":      "exec sleep 30\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bare.sh")
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil { // #nosec G306 -- a test script that must be executable
				t.Fatal(err)
			}
			if err := firstRun(path, 300*time.Millisecond); err == nil || !strings.Contains(err.Error(), guard) {
				t.Fatalf("firstRun returned %v; want an error naming the guard", err)
			}
		})
	}
}

// TestLinkScriptsHandsOutNoNewFile: a copy is a new file, whose first exec
// falls inside the probe's window again. Only a link to the file that was
// already run avoids it, and a script run through one still finds its own
// directory.
func TestLinkScriptsHandsOutNoNewFile(t *testing.T) {
	src, dir := t.TempDir(), t.TempDir()
	WriteScript(t, filepath.Join(src, "where.sh"), "#!/bin/sh\ndirname \"$0\"\n")
	LinkScripts(t, src, dir)
	link := filepath.Join(dir, "where.sh")
	got, err := os.Stat(link)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(filepath.Join(src, "where.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(got, want) {
		t.Error("the script in dir is a new file, not the one in src")
	}
	out, err := exec.Command(link).Output() // #nosec G204 -- the script written above
	if err != nil || strings.TrimSpace(string(out)) != dir {
		t.Errorf("run through the link, the script found itself in %q (err %v); want %q", out, err, dir)
	}
}
