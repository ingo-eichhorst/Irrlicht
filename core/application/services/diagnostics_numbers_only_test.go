package services

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/config"
	"irrlicht/core/domain/session"
)

// prefixFolders covers what is below it, and clears everything else.
type prefixFolders string

func (p prefixFolders) Judge(dir string) string {
	switch {
	case dir == "":
		return session.NumbersOnlyUnknown
	case strings.HasPrefix(dir, string(p)):
		return session.NumbersOnlyFolder
	}
	return ""
}

// diagnosticsWithText is a state directory from before the list: each session
// has its own marker word in its file, its ledger and its process arguments.
func diagnosticsWithText(t *testing.T, folders prefixFolders) *DiagnosticsService {
	t.Helper()
	dir := t.TempDir()
	instances, ledgers := filepath.Join(dir, "instances"), filepath.Join(dir, "sessions")
	obs := &diagFakeObserver{argv: map[int][]string{}, cwd: map[int]string{}, byName: map[string][]int{}}
	sessions := []*session.SessionState{}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	add := func(pid int, id, sessionDir, processDir string) {
		t.Helper()
		ss := &session.SessionState{SessionID: id, Adapter: "claude-code", PID: pid, CWD: sessionDir, State: session.StateReady,
			TranscriptPath: "/t/" + id, Metrics: &session.SessionMetrics{SessionTitle: "word-" + id + "-stored", TotalTokens: 7}}
		sessions = append(sessions, ss)
		data, err := json.Marshal(ss)
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(instances, id+".json"), data)
		write(filepath.Join(ledgers, id+".ledger.json"), []byte(`{"session_title":"word-`+id+`-ledger"}`))
		obs.argv[pid], obs.cwd[pid] = []string{"claude", "word-" + id + "-argument"}, processDir
		obs.byName["claude"] = append(obs.byName["claude"], pid)
	}
	add(100, "listed", "/listed/a", "/listed/a")
	add(200, "open", "/open/a", "/open/a")
	add(300, "moved", "/listed/a", "/open/a")                 // the session is covered, its process sits elsewhere
	obs.argv[400] = []string{"claude", "word-loose-argument"} // a process with no session
	obs.cwd[400] = "/listed/a"
	obs.byName["claude"] = append(obs.byName["claude"], 400)
	write(filepath.Join(ledgers, "stray.ledger.json"), []byte(`{"session_title":"word-stray-ledger"}`))
	write(filepath.Join(instances, "broken.json"), []byte(`{"metrics":{"session_title":"word-broken-stored`))

	deps := DiagnosticsServiceDeps{
		Repo: &diagFakeRepo{sessions}, Obs: obs, IsAlive: func(int) bool { return true },
		Agents: []agent.Agent{{Identity: agent.Identity{Name: "claude-code"},
			Process: agent.Process{Match: agent.ExactName{Name: "claude"}}}},
		DefaultAdapter: "claude-code", Cfg: config.Config{},
		Paths:          DiagnosticsPaths{InstancesDir: instances, LedgerDir: ledgers},
		LedgerFilename: func(transcript string) string { return filepath.Base(transcript) + ".ledger.json" },
	}
	if folders != "" {
		deps.NumbersOnly = NewNumbersOnlyGate(folders, deps.Repo)
	}
	return NewDiagnosticsService(deps)
}

func bundleText(t *testing.T, svc *DiagnosticsService) string {
	t.Helper()
	var buf bytes.Buffer
	if err := svc.WriteBundle(&buf); err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for name, data := range untar(t, buf.Bytes()) {
		all.WriteString("== " + name + "\n" + string(data) + "\n")
	}
	return all.String()
}

func TestWriteBundle_NumbersOnly(t *testing.T) {
	all := bundleText(t, diagnosticsWithText(t, "/listed"))
	for _, hidden := range []string{"listed", "moved", "loose", "stray", "broken"} {
		if strings.Contains(all, "word-"+hidden) {
			t.Errorf("the bundle holds text of %q:\n%s", hidden, all)
		}
	}
	for _, kept := range []string{"word-open-stored", "word-open-ledger", "word-open-argument", `"numbers_only": "folder"`, "instances/listed.json", "broken.json: left out"} {
		if !strings.Contains(all, kept) {
			t.Errorf("the bundle lacks %q:\n%s", kept, all)
		}
	}
}

// With the mode off the bundle copies everything, as before.
func TestWriteBundle_NumbersOnlyOff(t *testing.T) {
	all := bundleText(t, diagnosticsWithText(t, ""))
	for _, id := range []string{"listed-stored", "listed-ledger", "listed-argument", "moved-argument", "loose-argument", "stray-ledger", "broken-stored"} {
		if !strings.Contains(all, "word-"+id) {
			t.Errorf("the bundle lacks %q", id)
		}
	}
}
