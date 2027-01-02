package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The herdr plugin package (#2061), platforms/herdr/irrlicht-usage, run the
// way herdr runs it — its manifest's command under `sh`, with the environment
// herdr gives a plugin action — against a real irrlicht-ls build. herdr
// itself is not needed: what herdr contributes is the command line and the
// variables, and those are exactly what this drives.

var pluginDir = filepath.Join("..", "..", "..", "platforms", "herdr", "irrlicht-usage")

// manifestField returns the raw TOML value of `key = …` in the manifest. The
// manifest is flat enough that a line match is exact; a key it cannot find
// fails the test rather than reading as empty.
func manifestField(t *testing.T, manifest, key string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(key) + ` = (.+)$`).FindStringSubmatch(manifest)
	if m == nil {
		t.Fatalf("herdr-plugin.toml has no %s line", key)
	}
	return m[1]
}

// manifestTables returns the manifest's part before its actions, and the table of
// each action by its id.
func manifestTables(t *testing.T) (plugin string, actions map[string]string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(pluginDir, "herdr-plugin.toml"))
	if err != nil {
		t.Fatal(err)
	}
	tables := strings.Split(string(raw), "[[actions]]")
	actions = map[string]string{}
	for _, table := range tables[1:] {
		actions[strings.Trim(manifestField(t, table, "id"), `"`)] = table
	}
	if len(actions) != len(tables)-1 {
		t.Fatalf("herdr-plugin.toml has %d actions with %d ids", len(tables)-1, len(actions))
	}
	return tables[0], actions
}

// TestHerdrPlugin_ManifestDeclaresItsActions pins the parts of the manifest
// Factory and herdr depend on: the action ids Factory looks for, each in a pane
// context, the herdr floor the socket contract was verified on, and the one
// platform irrlicht-ls ships for.
func TestHerdrPlugin_ManifestDeclaresItsActions(t *testing.T) {
	plugin, actions := manifestTables(t)
	if len(actions) != 3 {
		t.Errorf("%d actions, want usage, access and access-names", len(actions))
	}
	for _, c := range []struct{ section, key, want string }{
		{actions["usage"], "contexts", `["pane"]`},
		{actions["access"], "contexts", `["pane"]`},
		{actions["access-names"], "contexts", `["pane"]`},
		{plugin, "min_herdr_version", `"0.8.0"`},
		{plugin, "platforms", `["macos"]`},
	} {
		if got := manifestField(t, c.section, c.key); got != c.want {
			t.Errorf("%s = %s, want %s", c.key, got, c.want)
		}
	}
}

// pluginCommand reads an action's command array from the manifest.
func pluginCommand(t *testing.T, action string) []string {
	t.Helper()
	_, actions := manifestTables(t)
	var argv []string
	// A TOML array of basic strings is valid JSON.
	if err := json.Unmarshal([]byte(manifestField(t, actions[action], "command")), &argv); err != nil || len(argv) == 0 {
		t.Fatalf("command of %s is not a string array: %v", action, err)
	}
	return argv
}

func buildIrrlichtLs(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "irrlicht-ls")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go build irrlicht-ls: %v\n%s", err, out)
	}
	return bin
}

// runPlugin runs the usage action's command with herdr's plugin-action variables
// plus extra, and nothing else from this process's environment.
func runPlugin(t *testing.T, extra ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runPluginAction(t, "usage", extra...)
}

func runPluginAction(t *testing.T, action string, extra ...string) (code int, stdout, stderr string) {
	t.Helper()
	root, err := filepath.Abs(pluginDir)
	if err != nil {
		t.Fatal(err)
	}
	argv := pluginCommand(t, action)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append([]string{
		"HOME=" + t.TempDir(),
		"HERDR_PLUGIN_ROOT=" + root,
		"HERDR_PLUGIN_ID=irrlicht-usage",
		"HERDR_PLUGIN_ACTION_ID=" + action,
		"HERDR_PANE_ID=w1:p1",
	}, extra...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	code = 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run %v: %v", argv, err)
	}
	return code, out.String(), errb.String()
}

// pluginRun is one run of the manifest's command.
type pluginRun struct {
	code           int
	stdout, stderr string
}

// failedWithOneLine reports a run that exited with code, wrote nothing to
// stdout, and wrote exactly one stderr line, containing want.
func (r pluginRun) failedWithOneLine(code int, want string) bool {
	return r.code == code && r.stdout == "" && strings.Count(r.stderr, "\n") == 1 && strings.Contains(r.stderr, want)
}

// sampledAt matches a document's sample time, the one field a golden taken at
// a fixed clock cannot share with a run on the real one.
var sampledAt = regexp.MustCompile(`"sampled_at": "[^"]+"`)

func withoutSampledAt(doc string) string {
	return sampledAt.ReplaceAllString(doc, `"sampled_at": "X"`)
}

// completeGolden reads testdata/herdr-usage/complete/want.json.
func completeGolden(t *testing.T) []byte {
	t.Helper()
	want, err := os.ReadFile(filepath.Join("testdata", "herdr-usage", "complete", "want.json"))
	if err != nil {
		t.Fatal(err)
	}
	return want
}

func TestHerdrPlugin_RunsIrrlichtLsForThePane(t *testing.T) {
	bin := buildIrrlichtLs(t)
	srv := serveFixture(t, filepath.Join("testdata", "herdr-usage", "complete", "sessions.json"))
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runPlugin(t, "IRRLICHT_LS="+bin, "IRRLICHT_BIND_ADDR="+u.Host, "PATH=/usr/bin:/bin")
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	want := completeGolden(t)
	// The golden was taken at a fixed clock; this run used the real one.
	if got, wantS := withoutSampledAt(stdout), withoutSampledAt(string(want)); got != wantS {
		t.Errorf("plugin output differs from complete/want.json\n--- got ---\n%s", stdout)
	}

	// The daemon gone — the demo's daemon-stop step: non-zero, one line.
	srv.Close()
	code, stdout, stderr = runPlugin(t, "IRRLICHT_LS="+bin, "IRRLICHT_BIND_ADDR="+u.Host, "PATH=/usr/bin:/bin")
	if !(pluginRun{code, stdout, stderr}).failedWithOneLine(1, "daemon unreachable") {
		t.Errorf("daemon gone: exit %d, stdout %q, stderr %q; want 1, nothing, one 'daemon unreachable' line", code, stdout, stderr)
	}
}

// TestHerdrPlugin_FindsIrrlichtLs pins usage.sh's lookup order: an explicit
// IRRLICHT_LS that is not executable is an error, never a cue to run another
// binary; without it, irrlicht-ls on PATH runs, with the action's mode.
func TestHerdrPlugin_FindsIrrlichtLs(t *testing.T) {
	code, stdout, stderr := runPlugin(t, "IRRLICHT_LS=/nonexistent/irrlicht-ls", "PATH=/usr/bin:/bin")
	if !(pluginRun{code, stdout, stderr}).failedWithOneLine(127, "IRRLICHT_LS=/nonexistent/irrlicht-ls") {
		t.Errorf("bad IRRLICHT_LS: exit %d, stdout %q, stderr %q; want 127, nothing, one line naming it", code, stdout, stderr)
	}

	stubDir := t.TempDir()
	stub := "#!/bin/sh\necho \"stub $*\"\nexit 3\n"
	if err := os.WriteFile(filepath.Join(stubDir, "irrlicht-ls"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	for action, mode := range map[string]string{"usage": "--herdr-usage", "access": "--herdr-access", "access-names": "--herdr-access-names"} {
		code, stdout, _ = runPluginAction(t, action, "PATH="+stubDir+":/usr/bin:/bin")
		if want := "stub " + mode + "\n"; code != 3 || stdout != want {
			t.Errorf("%s with irrlicht-ls on PATH: exit %d, stdout %q; want the stub's 3 and %q", action, code, stdout, want)
		}
	}
}
