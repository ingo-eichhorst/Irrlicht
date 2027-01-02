// numbers_only_history_test.go takes the made-up sessions of
// numbers_only_rig_test.go into the usage history of several machines (#2385):
// the daemon's answer by machine, the usage log a relay gets, and the answer of a
// real relay that has this log.
package main

import (
	"bytes"
	"encoding/json"
	"math"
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

// spentBefore gives every session a row in the cost log from an hour ago. The
// history counts what came on top of a session's first row, and every row that the
// daemon writes for the sessions of r.ends has the same cost: without an earlier
// row they are in no answer.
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

// byMachine asks the daemon or the relay at addr for the last day, and returns
// its one machine and the answer as it came.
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
	o.askByMachine(t, "daemon", daemon, sessions)
	o.askByMachine(t, "relay", relayAddr, sessions)
}

// askByMachine reads every chart that is answered by machine, by everything it
// can be stacked by. A search in an answer without the sessions would say nothing:
// stacked by session an answer must have them all, and stacked by anything else it
// must add up to the same.
func (o outputs) askByMachine(t *testing.T, from, addr string, sessions []numbersOnlySession) {
	t.Helper()
	ask := func(query string) (totals map[string]float64, sum float64) {
		m, body := byMachine(t, addr, query)
		o.add(historyOutput+from+" "+query, body)
		for _, v := range m.Totals {
			sum += v
		}
		return m.Totals, sum
	}
	for chart, others := range map[string][]string{
		"cost": {
			"chart=cost&group=project", "chart=cost&group=branch", "chart=cost&group=provider", "chart=cost&group=model",
			"chart=models", "chart=providers",
		},
		"tokens": {
			"chart=tokens&group=project", "chart=tokens&group=branch", "chart=tokens&group=provider", "chart=tokens&group=model",
			"chart=tokens&group=token_type",
		},
		"co2": {
			"chart=co2&group=project", "chart=co2&group=branch", "chart=co2&group=provider", "chart=co2&group=model",
		},
	} {
		bySession, want := ask("chart=" + chart + "&group=session")
		for _, s := range sessions {
			if bySession[s.id] <= 0 {
				t.Errorf("the %s's history has no %s of %s's session %s: %v", from, chart, s.word, s.id, bySession)
			}
		}
		for _, query := range others {
			if totals, sum := ask(query); math.Abs(sum-want) > want*1e-9 {
				t.Errorf("the %s's history for %s adds up to %v, and by session to %v: %v", from, query, sum, want, totals)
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
