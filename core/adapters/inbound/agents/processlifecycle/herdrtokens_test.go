package processlifecycle

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/internal/fakeherdr"
)

// herdrHome makes an empty ~/.config/herdr and returns the sockets of its
// default session and of one named "factory".
func herdrHome(t *testing.T) (defaultSocket, namedSocket string) {
	t.Helper()
	root := shortTempDir(t)
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(filepath.Join(sessions, "factory"), 0o755); err != nil {
		t.Fatal(err)
	}
	useSessionsDir(t, sessions)
	return filepath.Join(root, herdrSocketName), filepath.Join(sessions, "factory", herdrSocketName)
}

func TestHerdrPaneTokens(t *testing.T) {
	defaultSocket, namedSocket := herdrHome(t)
	for _, socket := range []string{defaultSocket, namedSocket} {
		server := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{"w1:p1": {}, "w1:p2": {}}}
		server.SetTokens("w1:p1", map[string]string{"owner_agent": "builder"})
		server.Listen(t, socket)
		got, ok := HerdrPaneTokens(context.Background(), socket)
		if !ok || len(got) != 2 || !maps.Equal(got["w1:p1"], map[string]string{"owner_agent": "builder"}) {
			t.Errorf("%s: %v, %t; want both panes and the token of the first", socket, got, ok)
		}
		server.Refuse("internal_error")
		if _, ok := HerdrPaneTokens(context.Background(), socket); ok {
			t.Errorf("%s: a refusal counts as an answer", socket)
		}
	}
}

func TestReportHerdrPaneTokens(t *testing.T) {
	socket, _ := herdrHome(t)
	server := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{"w1:p1": {}}}
	server.Listen(t, socket)
	report := func(pane string, tokens map[string]string) error {
		return ReportHerdrPaneTokens(context.Background(), socket, pane, tokens, time.Minute)
	}

	if err := report("w1:p1", map[string]string{"irr_state": "working", "irr_reason": "other"}); err != nil {
		t.Fatal(err)
	}
	if err := report("w1:p1", map[string]string{"irr_state": "ready", "irr_reason": ""}); err != nil {
		t.Fatal(err)
	}
	if got := server.Tokens("w1:p1"); !maps.Equal(got, map[string]string{"irr_state": "ready"}) {
		t.Errorf("the pane holds %v, want only the state", got)
	}
	if r := server.Reports()[0]; r.Source != HerdrTokenSource || r.TTL != time.Minute {
		t.Errorf("first report = %+v, want source %s for a minute", r, HerdrTokenSource)
	}

	if err := report("w9:p9", nil); err == nil || err.Error() != "refused: pane_not_found" {
		t.Errorf("unknown pane: %v, want herdr's own code", err)
	}
	full := map[string]string{}
	for i := range 32 {
		full[fmt.Sprintf("other_%02d", i)] = "x"
	}
	server.SetTokens("w1:p1", full)
	if err := report("w1:p1", map[string]string{"irr_cost_usd": "1"}); err == nil || err.Error() != "refused: metadata_token_limit" {
		t.Errorf("full pane: %v, want herdr's own code", err)
	}
}

// The socket path comes from the environment of an agent's process. Irrlicht
// must neither connect to nor write to a socket that is not herdr's.
func TestHerdrTokensOnlyInHerdrsDirectory(t *testing.T) {
	defaultSocket, namedSocket := herdrHome(t)
	elsewhere := filepath.Join(shortTempDir(t), herdrSocketName)
	server := &fakeherdr.Server{Panes: map[string]fakeherdr.Pane{"w1:p1": {}}}
	server.Listen(t, elsewhere)
	if err := os.Symlink(elsewhere, namedSocket); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(defaultSocket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if HerdrDetected() {
		t.Error("a link and a plain file count as a herdr server")
	}
	for _, socket := range []string{elsewhere, namedSocket, defaultSocket, "", "herdr.sock"} {
		if _, ok := HerdrPaneTokens(context.Background(), socket); ok {
			t.Errorf("read the panes on %q", socket)
		}
		if err := ReportHerdrPaneTokens(context.Background(), socket, "w1:p1", map[string]string{"irr_state": "x"}, time.Second); err == nil {
			t.Errorf("wrote to %q", socket)
		}
	}
	if n := server.Calls("pane.list") + server.Calls("pane.report_metadata"); n != 0 {
		t.Errorf("the other server had %d requests, want none", n)
	}
}
