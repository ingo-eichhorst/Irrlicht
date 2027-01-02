package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// helloRelay takes connections as a relay that accepts the usage log. It hands
// over each hello, and the first usage_log frame of each connection, as it came.
// frames holds every later message of the daemon, one to a line.
type helloRelay struct {
	url    string
	hellos chan relay.Hello
	logs   chan []byte
	frames syncBuffer
}

func newHelloRelay(t *testing.T) *helloRelay {
	t.Helper()
	r := &helloRelay{hellos: make(chan relay.Hello, 16), logs: make(chan []byte, 16)}
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c, err := up.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		defer c.Close()
		var h relay.Hello
		if c.ReadJSON(&h) != nil {
			return
		}
		r.hellos <- h
		if c.WriteJSON(relay.HelloAck{Type: relay.MsgHelloAck, AcceptedVersion: relay.ProtocolVersion, UsageLog: true}) != nil {
			return
		}
		sent := false
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			_, _ = r.frames.Write(append(data[:len(data):len(data)], '\n'))
			if relay.FrameType(data) == relay.MsgUsageLog && !sent {
				sent = true
				r.logs <- data
			}
		}
	}))
	t.Cleanup(srv.Close)
	r.url = "ws" + strings.TrimPrefix(srv.URL, "http")
	return r
}

// says fails unless the next connection announces want.
func (r *helloRelay) says(t *testing.T, when, want string) {
	t.Helper()
	select {
	case h := <-r.hellos:
		if h.UsageLog != want {
			t.Errorf("%s: the daemon says %q, want %q", when, h.UsageLog, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: no new connection within 10 s", when)
	}
}

// startRelaySetup runs the daemon's own relay wiring on the home in
// IRRLICHT_HOME, as a start of the daemon does.
func startRelaySetup(t *testing.T, tracker outbound.CostTracker) *relaySetup {
	t.Helper()
	rel := setupRelay(e2eLog{}, services.NewPushService(), emptySessions{}, nil, tracker)
	t.Cleanup(rel.cancel)
	return rel
}

// emptySessions is a session store without sessions.
type emptySessions struct{ outbound.SessionRepository }

func (emptySessions) ListAll() ([]*session.SessionState, error) { return nil, nil }

func relayHome(t *testing.T) (tracker *filesystem.CostTracker) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("IRRLICHT_HOME", home)
	t.Setenv("IRRLICHT_RELAY_URL", "")
	t.Setenv("IRRLICHT_RELAY_TOKEN", "")
	t.Setenv("IRRLICHT_RELAY_HISTORY", "")
	dir := filepath.Join(home, "cost")
	seedCostRows(t, dir, "proj", []map[string]any{
		{"ts": 1000, "project": "proj", "session": "s", "cost": 1.0},
		{"ts": 2000, "project": "proj", "session": "s", "cost": 3.0},
	})
	return filesystem.NewCostTrackerWithDir(dir)
}

func putPublish(t *testing.T, c *relay.PublishController, body string) (answer map[string]any) {
	t.Helper()
	rr := httptest.NewRecorder()
	handlePutPublishStatus(c)(rr, httptest.NewRequest(http.MethodPut, "/api/v1/relay/publish", strings.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT %s: status %d: %s", body, rr.Code, rr.Body)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s: %v", rr.Body, err)
	}
	return answer
}

// TestRelayHistoryWithNothingSet: a daemon that publishes sends its log along.
func TestRelayHistoryWithNothingSet(t *testing.T) {
	tracker := relayHome(t)
	r := newHelloRelay(t)
	t.Setenv("IRRLICHT_RELAY_URL", r.url)
	startRelaySetup(t, tracker)
	r.says(t, "nothing set", relay.UsageLogShared)
	select {
	case frame := <-r.logs:
		var u relay.UsageLog
		if err := json.Unmarshal(frame, &u); err != nil {
			t.Fatalf("%s: %v", frame, err)
		}
		part, err := u.Part()
		if err != nil || !u.Start || len(part.Rows) != 2 || part.Rows[1].Cost != 3 {
			t.Errorf("the first part is %+v (%v), want the two rows of the log", u, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no usage log within 10 s")
	}
}

// TestRelayHistoryNeverNamesTheAccount: the cost log knows which subscription
// account paid for a row (#2369). Nothing of that is in the history it sends.
func TestRelayHistoryNeverNamesTheAccount(t *testing.T) {
	tracker := relayHome(t)
	seedCostRows(t, filepath.Join(os.Getenv("IRRLICHT_HOME"), "cost"), "paid", []map[string]any{
		{"ts": 1000, "project": "paid", "session": "s", "provider": "anthropic", "cost": 1.0},
		{"ts": 2000, "project": "paid", "session": "s", "provider": "anthropic", "cost": 3.0,
			"account": "anthropic/acct-secret", "share": 0.8125, "uncovered": 0.4375},
	})
	// The daemon sends the logs one after the other, so "paid" alone is the first.
	if err := os.Remove(filepath.Join(os.Getenv("IRRLICHT_HOME"), "cost", "proj.jsonl")); err != nil {
		t.Fatal(err)
	}
	r := newHelloRelay(t)
	t.Setenv("IRRLICHT_RELAY_URL", r.url)
	startRelaySetup(t, tracker)
	select {
	case frame := <-r.logs:
		if !strings.Contains(string(frame), `"paid"`) || !strings.Contains(string(frame), "anthropic") {
			t.Fatalf("the frame does not hold the rows of the account: %s", frame)
		}
		for _, private := range []string{"acct-secret", "0.8125", "0.4375", "account", "share", "uncovered"} {
			if strings.Contains(string(frame), private) {
				t.Errorf("the frame has %q, which must stay on the machine: %s", private, frame)
			}
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no usage log within 10 s")
	}
}

func TestRelayHistoryEnvironment(t *testing.T) {
	for env, want := range map[string]string{
		"0": relay.UsageLogNotShared, "no thanks": relay.UsageLogNotShared, "1": relay.UsageLogShared,
	} {
		tracker := relayHome(t)
		r := newHelloRelay(t)
		t.Setenv("IRRLICHT_RELAY_URL", r.url)
		t.Setenv("IRRLICHT_RELAY_HISTORY", env)
		startRelaySetup(t, tracker)
		r.says(t, fmt.Sprintf("IRRLICHT_RELAY_HISTORY=%q", env), want)
	}
}

// TestRelayHistoryWithoutCostTracker: a daemon whose cost log could not be
// opened has nothing to share, and must not say that it does.
func TestRelayHistoryWithoutCostTracker(t *testing.T) {
	relayHome(t)
	r := newHelloRelay(t)
	t.Setenv("IRRLICHT_RELAY_URL", r.url)
	startRelaySetup(t, nil)
	r.says(t, "no cost tracker", relay.UsageLogNotShared)
}

// TestPutPublishHistorySwitch walks through an app that turns sharing off, an
// older app that does not know the switch, and a restart of the daemon.
func TestPutPublishHistorySwitch(t *testing.T) {
	tracker := relayHome(t)
	r := newHelloRelay(t)
	older := fmt.Sprintf(`{"enabled":true,"url":%q,"token":""}`, r.url)
	with := func(history string) string {
		return fmt.Sprintf(`{"enabled":true,"url":%q,"token":"","history":%s}`, r.url, history)
	}
	c := startRelaySetup(t, tracker).publishController

	if a := putPublish(t, c, older); a["history"] != true {
		t.Errorf("an app without the switch on a new daemon: %v, want history shared", a)
	}
	r.says(t, "an app without the switch", relay.UsageLogShared)

	if a := putPublish(t, c, with("false")); a["history"] != false {
		t.Errorf("turned off: %v", a)
	}
	r.says(t, "turned off", relay.UsageLogNotShared)

	// The URL changes, so that there is a new connection to look at.
	if a := putPublish(t, c, strings.Replace(older, r.url, r.url+"/", 1)); a["history"] != false {
		t.Errorf("an app without the switch turned sharing on again: %v", a)
	}
	putPublish(t, c, `{"enabled":false}`)
	if a := putPublish(t, c, older); a["history"] != false {
		t.Errorf("an app without the switch turned sharing on again after publishing was off: %v", a)
	}
	r.says(t, "an app without the switch, later", relay.UsageLogNotShared)

	again := startRelaySetup(t, tracker).publishController
	if a := putPublish(t, again, older); a["history"] != false {
		t.Errorf("after a restart of the daemon sharing is on again: %v", a)
	}
	for _, value := range []string{`"true"`, "1", "null", "{}"} {
		putPublish(t, again, with("true"))
		if a := putPublish(t, again, with(value)); a["history"] != false {
			t.Errorf("the value %s: %v, want history off", value, a)
		}
	}
	if a := putPublish(t, again, with("true")); a["history"] != true {
		t.Errorf("turned on: %v", a)
	}
	if a := putPublish(t, again, `{"enabled":false,"history":true}`); !reflect.DeepEqual(a, map[string]any{"enabled": false}) {
		t.Errorf("publishing is off: the answer is %v, want only enabled", a)
	}
}

// --- this daemon's own answer by machine ---

func TestHistoryByMachineIsTheDaemonsOwnAnswer(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cost")
	seedCostRows(t, dir, "proj-a", []map[string]any{
		{"ts": 1000, "project": "proj-a", "session": "s1", "provider": "anthropic", "cost": 1.0, "cum_in": 10},
		{"ts": 5000, "project": "proj-a", "session": "s1", "provider": "anthropic", "cost": 9.5, "cum_in": 90},
		{"ts": 9000, "project": "proj-a", "session": "s1", "cost": 9.6, "cum_in": 95},
	})
	seedCostRows(t, dir, "proj-b", []map[string]any{
		{"ts": 4000, "project": "proj-b", "session": "s2", "provider": "openai", "cost": 0.2},
		{"ts": 6000, "project": "proj-b", "session": "s2", "provider": "openai", "cost": 0.7},
	})
	tracker := filesystem.NewCostTrackerWithDir(dir)
	plain := handleGetHistory(tracker, nil, nil, nil, nil)
	h := historyByMachine(tracker, relay.Identity{DaemonID: "d1", DaemonLabel: "This one"}, plain)
	get := func(handler http.HandlerFunc, query string) (int, string) {
		rr := httptest.NewRecorder()
		handler(rr, httptest.NewRequest(http.MethodGet, "/api/v1/history?"+query, nil))
		return rr.Code, rr.Body.String()
	}

	for _, query := range []string{
		"start=0&end=10000", "start=0&end=10000&chart=tokens", "start=0&end=10000&chart=providers", "chart=nope",
		"start=0&end=10000&by_machine=0", "chart=agents&start=0&end=10000", "start=0&end=10000&cost_basis=plan",
	} {
		wantCode, want := get(plain, query)
		if code, body := get(h, query); code != wantCode || body != want {
			t.Errorf("%s: without by_machine=1 the answer changed: %d %s, want %d %s", query, code, body, wantCode, want)
		}
	}

	for _, chart := range []string{"cost", "tokens", "models"} {
		query := "start=0&end=10000&bucket=3600&chart=" + chart
		_, body := get(plain, query)
		var own historyResponse
		if err := json.Unmarshal([]byte(body), &own); err != nil {
			t.Fatal(err)
		}
		code, body := get(h, query+"&by_machine=1")
		var byMachine history.ByMachineResponse
		if err := json.Unmarshal([]byte(body), &byMachine); err != nil || code != http.StatusOK || len(byMachine.Machines) != 1 {
			t.Fatalf("%s: %d %s (%v)", chart, code, body, err)
		}
		m := byMachine.Machines[0]
		if m.DaemonID != "d1" || m.DaemonLabel != "This one" || !m.Self || m.State != history.StateIncluded {
			t.Errorf("%s: machine %+v", chart, m)
		}
		if !reflect.DeepEqual(byMachine.BucketStarts, own.BucketStarts) || byMachine.Group != own.Group || byMachine.Range != own.Range {
			t.Errorf("%s: %+v does not match the plain answer %+v", chart, byMachine, own)
		}
		sum := 0.0
		for _, v := range m.Totals {
			sum += v
		}
		if sum != own.Total || sum == 0 {
			t.Errorf("%s: the values add up to %v, the plain answer says %v", chart, sum, own.Total)
		}
	}

	// A share below 10% is dropped from the plain answer. Here it has to stay:
	// only the sum over all machines says whether it is that small.
	_, body := get(h, "start=0&end=10000&chart=providers&by_machine=1")
	var providers history.ByMachineResponse
	if err := json.Unmarshal([]byte(body), &providers); err != nil {
		t.Fatal(err)
	}
	if got := providers.Machines[0].Totals[""]; got < 0.09 || got > 0.11 {
		t.Errorf("rows without a provider: %v, want 0.1", got)
	}

	if code, body := get(h, "chart=agents&by_machine=1"); code != http.StatusBadRequest || !strings.Contains(body, "cannot be added up") {
		t.Errorf("agents by machine: %d %s, want 400 with the reason", code, body)
	}
	if code, body := get(h, "by_machine=1&cost_basis=plan"); code != http.StatusBadRequest || !strings.Contains(body, "cost_basis") {
		t.Errorf("the plan basis by machine: %d %s, want 400 naming cost_basis: these values are at the API token price", code, body)
	}
	without := historyByMachine(nil, relay.Identity{DaemonID: "d1"}, plain)
	if code, _ := get(without, "by_machine=1"); code != http.StatusInternalServerError {
		t.Errorf("without a cost tracker: status %d, want 500: the machine is not included", code)
	}
}

// TestHistoryByMachineRoute asks the daemon's own mux, so that the route and the
// identity in it are the ones a client meets.
func TestHistoryByMachineRoute(t *testing.T) {
	tracker := relayHome(t)
	rel := startRelaySetup(t, tracker)
	mux := http.NewServeMux()
	registerSessionRoutes(mux, registerSessionRoutesDeps{
		CachedRepo: emptySessions{}, CostTracker: tracker, Push: services.NewPushService(), Logger: e2eLog{},
		SockPath: filepath.Join(t.TempDir(), "sock"), RelayIdentity: rel.publishController.Identity(),
	})
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/history?by_machine=1&start=0&end=3000", nil))
	var got history.ByMachineResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || len(got.Machines) != 1 {
		t.Fatalf("%d %s (%v)", rr.Code, rr.Body, err)
	}
	kept, err := os.ReadFile(filepath.Join(os.Getenv("IRRLICHT_HOME"), "relay-identity.json"))
	if err != nil {
		t.Fatalf("the daemon's identity: %v", err)
	}
	if id := got.Machines[0].DaemonID; id == "" || !strings.Contains(string(kept), id) {
		t.Errorf("the answer names machine %q, the relay knows this daemon as %s", id, kept)
	}
	if got.Machines[0].Totals["proj"] != 2 {
		t.Errorf("totals %v, want 2 for proj", got.Machines[0].Totals)
	}
}
