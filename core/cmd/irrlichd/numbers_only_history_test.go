// numbers_only_history_test.go takes the made-up sessions of
// numbers_only_rig_test.go into the usage history of several machines (#2385):
// the daemon's answer by machine, the usage log a relay gets, and the answer of a
// real relay that has this log.
package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/adapters/outbound/relay"
)

// historyOutput starts the name of every output of the history by machine.
const historyOutput = "history "

// byMachineQueries asks for every chart that is answered by machine, by
// everything it can be stacked by.
func byMachineQueries() []string {
	queries := []string{"chart=models", "chart=providers", "chart=tokens&group=token_type", "chart=cost&group=session&scope=project:app"}
	for _, chart := range []string{"cost", "tokens", "co2"} {
		for _, group := range []string{"project", "branch", "provider", "model", "session"} {
			queries = append(queries, "chart="+chart+"&group="+group)
		}
	}
	return queries
}

// spentBefore gives every session a row in the cost log from an hour ago. The
// history counts what came on top of a session's first row, and for the sessions
// of r.ends the daemon writes only one while the test runs: without an earlier row
// they are in no answer.
func (r *numbersOnlyRig) spentBefore(t *testing.T) {
	t.Helper()
	anHourAgo := time.Now().Add(-time.Hour).Unix()
	for _, s := range append(r.all(), r.ends[:]...) {
		project := filepath.Base(s.cwd)
		seedCostRows(t, filepath.Join(r.stateDir, "cost"), project, []map[string]any{
			{"ts": anHourAgo, "project": project, "session": s.id, "cost": 0},
		})
	}
}

// startRelay runs a real relay on a free port until the test ends, and returns
// its address.
func startRelay(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	logged := &syncBuffer{}
	cmd := exec.Command(buildIrrlichtRelay(t), "serve", "--addr", addr, "--data-dir", t.TempDir())
	cmd.Env = sanitizedChildEnv(t.TempDir(), t.TempDir())
	cmd.Stderr = logged
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if !pollUntil(t, 15*time.Second, 20*time.Millisecond, func() bool {
		resp, err := http.Get("http://" + addr + "/api/v1/version")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return true
	}) {
		t.Fatalf("the relay did not answer within 15 s:\n%s", logged.bytes())
	}
	return addr
}

// byMachine asks the daemon or the relay at addr, and returns its one machine and
// the answer as it came.
func byMachine(t *testing.T, addr, query string) (history.Machine, []byte) {
	t.Helper()
	body := httpGetBody(t, "http://"+addr+"/api/v1/history?by_machine=1&range=day&"+query)
	var resp history.ByMachineResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("%s: %v\n%s", query, err, body)
	}
	if len(resp.Machines) != 1 {
		return history.Machine{}, body
	}
	return resp.Machines[0], body
}

// collectHistory publishes to a relay and reads the history of the sessions from
// it and from the daemon. got holds what another relay got from the daemon.
func (o outputs) collectHistory(t *testing.T, daemon string, got []byte, sessions []numbersOnlySession) {
	t.Helper()
	for _, frame := range bytes.Split(got, []byte("\n")) {
		if relay.FrameType(frame) == relay.MsgUsageLog {
			o.add(historyOutput+"sent", frame)
		}
	}
	relayAddr := startRelay(t)
	publishTo(t, daemon, "ws://"+relayAddr)
	if !pollUntil(t, 20*time.Second, 50*time.Millisecond, func() bool {
		m, _ := byMachine(t, relayAddr, "")
		return m.State == history.StateIncluded
	}) {
		_, body := byMachine(t, relayAddr, "")
		t.Fatalf("the relay did not get the whole usage log within 20 s: %s", body)
	}
	for from, addr := range map[string]string{"daemon": daemon, "relay": relayAddr} {
		for _, query := range byMachineQueries() {
			m, body := byMachine(t, addr, query)
			o.add(historyOutput+from+" "+query, body)
			if len(m.Totals) == 0 {
				t.Errorf("the %s's history for %s is empty, so the search in it says nothing: %s", from, query, body)
			}
			if query != "chart=cost&group=session" {
				continue
			}
			for _, s := range sessions {
				if m.Totals[s.id] <= 0 {
					t.Errorf("the %s's history has no cost of %s's session %s: %v", from, s.word, s.id, m.Totals)
				}
			}
		}
	}
}

// requireNoTextInHistory: the history has names, ids and figures, and no text of
// any conversation. So the open folder's words are not in it either, and cannot
// be the control that they are in the other outputs: the mutations N1 and N2 of
// tools/lib/relay-history-mutations_test.sh show that the search finds a text.
func requireNoTextInHistory(t *testing.T, out outputs) {
	t.Helper()
	for name, words := range out.words(openWord) {
		if strings.HasPrefix(name, historyOutput) {
			t.Errorf("text of the open folder in %s: %v", name, words)
		}
	}
}
