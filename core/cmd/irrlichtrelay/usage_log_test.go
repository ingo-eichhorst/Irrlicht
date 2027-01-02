package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/gorilla/websocket"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/relay"
	"irrlicht/core/application/services"
	"irrlicht/core/ports/outbound"
)

// historyRelay is a real relay with tokens on.
type historyRelay struct {
	hub        *hub
	store      *authStore
	tokensPath string
	baseURL    string
	wsURL      string
}

func newHistoryRelay(t *testing.T, origins ...string) *historyRelay {
	t.Helper()
	store, ddir, _ := newEnrollAuthStore(t, tokenSeed{label: "seed", workspace: "seed"})
	r := &historyRelay{store: store, tokensPath: filepath.Join(ddir, tokensFilename)}
	r.hub = newHubWithAuth(store, origins, defaultLimits())
	srv := httptest.NewServer(buildMux(r.hub, relayServices{store: store}))
	t.Cleanup(srv.Close)
	r.baseURL = srv.URL
	r.wsURL = "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/sessions/stream"
	return r
}

// token issues a token for a workspace and makes the running relay know it.
func (r *historyRelay) token(t *testing.T, workspace string) (id, plaintext string) {
	t.Helper()
	id, plaintext = mustIssueToken(t, r.tokensPath, "test", workspace)
	if err := r.store.reload(); err != nil {
		t.Fatalf("reload tokens: %v", err)
	}
	return id, plaintext
}

// get asks for the history and returns status, body and headers.
func (r *historyRelay) get(t *testing.T, token, query string, header http.Header) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, r.baseURL+"/api/v1/history?"+query, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET history: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	return resp.StatusCode, string(body), resp.Header
}

// machines asks for the history and returns the answer by machine id.
func (r *historyRelay) machines(t *testing.T, token, query string) (history.ByMachineResponse, map[string]history.Machine) {
	t.Helper()
	code, body, _ := r.get(t, token, query, nil)
	if code != http.StatusOK {
		t.Fatalf("GET history?%s: status %d: %s", query, code, body)
	}
	var resp history.ByMachineResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	byID := map[string]history.Machine{}
	for _, m := range resp.Machines {
		if _, twice := byID[m.DaemonID]; twice {
			t.Fatalf("machine %s is in the answer twice: %s", m.DaemonID, body)
		}
		byID[m.DaemonID] = m
	}
	return resp, byID
}

// waitFor polls until the answer satisfies ok.
func (r *historyRelay) waitFor(t *testing.T, token, query, what string, ok func(map[string]history.Machine) bool) map[string]history.Machine {
	t.Helper()
	const limit = 20 * time.Second
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		_, got := r.machines(t, token, query)
		if ok(got) {
			return got
		}
		if waited := time.Since(start); waited > limit {
			t.Fatalf("after %s the relay still does not say %q: %+v", waited, what, got)
		}
	}
}

func hasState(id, state string) func(map[string]history.Machine) bool {
	return func(m map[string]history.Machine) bool { return m[id].State == state }
}

// startDaemon publishes the cost store in dir to the relay with the daemon's own
// forwarder. stop ends the connection.
func startDaemon(t *testing.T, r *historyRelay, token, id, label, dir string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go relay.NewForwarder(r.wsURL, relay.Identity{DaemonID: id, DaemonLabel: label}, relay.ForwarderDeps{
		Token:         token,
		Push:          services.NewPushService(),
		UsageLog:      filesystem.NewCostTrackerWithDir(dir),
		UsageLogEvery: 10 * time.Millisecond,
	}).Run(ctx)
	return cancel
}

// costRow is one line of a cost file.
type costRow struct {
	TS       int64   `json:"ts"`
	Project  string  `json:"project,omitempty"`
	Branch   string  `json:"branch,omitempty"`
	Provider string  `json:"provider,omitempty"`
	Model    string  `json:"model,omitempty"`
	Session  string  `json:"session"`
	Cost     float64 `json:"cost"`
	CO2      float64 `json:"co2,omitempty"`
	In       int64   `json:"cum_in"`
	Out      int64   `json:"cum_out"`
	Read     int64   `json:"cum_read"`
	Create   int64   `json:"cum_create"`
}

// appendCostRows writes rows to <dir>/<log>.jsonl.
func appendCostRows(t *testing.T, dir, log string, rows ...costRow) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, log+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()
	for _, r := range rows {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
}

// Window of the rows that seedStore writes.
const (
	storeStart = int64(1_790_000_000)
	storeEnd   = storeStart + 40*24*3600
)

// seedStore writes a made-up cost store: several projects, sessions that change
// branch and model, that fall back to lower values or show up in two logs, rows
// without a project, provider or branch, and lines that are not rows.
func seedStore(t *testing.T, rng *rand.Rand, dir string, rows int) {
	t.Helper()
	pick := func(values ...string) string { return values[rng.Intn(len(values))] }
	totals := map[string]*costRow{}
	ts := storeStart - 3*24*3600
	for i := 0; i < rows; i++ {
		ts += rng.Int63n(2 * (storeEnd - storeStart + 4*24*3600) / int64(rows))
		log := pick("alpha", "beta", "gamma-delta", "gamma")
		session := fmt.Sprintf("s%d", rng.Intn(12))
		r := totals[log+session]
		if r == nil {
			r = &costRow{Session: session, Branch: "main", Model: "claude-sonnet-5-6", Provider: "anthropic"}
			totals[log+session] = r
		}
		r.TS, r.Project = ts, pick(log, log, log, "")
		if rng.Intn(10) == 0 {
			r.Branch = pick("main", "feat/a", "")
			r.Model = pick("claude-sonnet-5-6", "gpt-5", "")
			r.Provider = pick("anthropic", "openai", "")
		}
		if rng.Intn(15) == 0 {
			r.Cost, r.In, r.Out = r.Cost/3, r.In/2, 0
		}
		r.Cost += rng.Float64() / 7
		r.CO2 += rng.Float64() * 3
		r.In += rng.Int63n(5000)
		r.Out += rng.Int63n(900)
		r.Read += rng.Int63n(90000)
		r.Create += rng.Int63n(4000)
		appendCostRows(t, dir, log, *r)
		if rng.Intn(20) == 0 {
			writeRaw(t, dir, log, pick("\n", "not a row\n", "{\"ts\":\n"))
		}
	}
}

func writeRaw(t *testing.T, dir, log, text string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, log+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// equalsStore fails unless machine m has exactly the values that the store in
// dir gives for query. It compares bits, not roundings.
func equalsStore(t *testing.T, name, dir string, query outbound.SeriesQuery, m history.Machine) {
	t.Helper()
	series, err := filesystem.NewCostTrackerWithDir(dir).CostSeries(query)
	if err != nil {
		t.Fatalf("%s: the store's own answer: %v", name, err)
	}
	if m.State != history.StateIncluded {
		t.Fatalf("%s: state %q, want included", name, m.State)
	}
	if !reflect.DeepEqual(m.Totals, series.Totals) {
		t.Errorf("%s: totals %v, the store says %v", name, m.Totals, series.Totals)
	}
	if !reflect.DeepEqual(m.TokenSplit, series.TokenSplit) {
		t.Errorf("%s: token split %v, the store says %v", name, m.TokenSplit, series.TokenSplit)
	}
	got := map[string]map[int64]float64{}
	for _, p := range m.Series {
		if got[p.Key] == nil {
			got[p.Key] = map[int64]float64{}
		}
		got[p.Key][p.TS] = p.Value
	}
	want := map[string]map[int64]float64{}
	for key, values := range series.ByKey {
		for i, v := range values {
			if v == 0 {
				continue
			}
			if want[key] == nil {
				want[key] = map[int64]float64{}
			}
			want[key][series.BucketStarts[i]] = v
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the series differs from the store's", name)
	}
}

// storeQueries are the requests to compare, as the client sends them and as the
// store takes them.
func storeQueries() map[string]outbound.SeriesQuery {
	charts := map[string]string{"cost": "cost", "tokens": "tokens", "co2": "co2", "models": "cost", "providers": "cost"}
	pinned := map[string]string{"models": "model", "providers": "provider"}
	spans := map[int64]int64{6 * 3600: 60, 7 * 24 * 3600: 3600, 40 * 24 * 3600: 86400}
	out := map[string]outbound.SeriesQuery{}
	for chart, metric := range charts {
		for _, group := range []string{"project", "branch", "provider", "model", "session", "token_type"} {
			if group == "token_type" && chart != "tokens" {
				continue
			}
			for span, bucket := range spans {
				q := outbound.SeriesQuery{Start: storeEnd - span, End: storeEnd, BucketSeconds: bucket, Group: group, Metric: metric}
				if pinned[chart] != "" {
					q.Group = pinned[chart]
				}
				base := fmt.Sprintf("by_machine=1&chart=%s&group=%s&start=%d&end=%d", chart, group, q.Start, q.End)
				out[base] = q

				scoped := q
				scoped.ScopeField, scoped.ScopeValue = "branch", "feat/a"
				out[base+"&scope="+url.QueryEscape("branch:feat/a")] = scoped

				filtered := q
				if q.Group != "provider" {
					filtered.Providers = []string{"anthropic", "openai"}
				}
				if q.Group != "project" {
					filtered.Projects = []string{"alpha", "gamma"}
				}
				if q.Group != "token_type" {
					filtered.TokenTypes = []string{"output"}
				}
				out[base+"&provider=anthropic,openai&project=alpha,gamma&token_type=output"] = filtered
			}
		}
	}
	return out
}

// TestRelayHistoryEqualsEachStore joins two real cost stores, two real
// forwarders and one real relay: for every chart, group and range the relay's
// values of a machine are the ones its own store gives.
func TestRelayHistoryEqualsEachStore(t *testing.T) {
	for seed := int64(1); seed <= 3; seed++ {
		t.Run(fmt.Sprintf("rows %d", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewSource(seed))
			r := newHistoryRelay(t)
			_, token := r.token(t, "ws")
			dirs := map[string]string{"d-a": filepath.Join(t.TempDir(), "cost"), "d-b": filepath.Join(t.TempDir(), "cost")}
			// More rows than fit in one part, and a store of its own size.
			seedStore(t, rng, dirs["d-a"], 620)
			seedStore(t, rng, dirs["d-b"], 100+rng.Intn(200))
			startDaemon(t, r, token, "d-a", "Machine A", dirs["d-a"])
			startDaemon(t, r, token, "d-b", "Machine B", dirs["d-b"])
			all := fmt.Sprintf("by_machine=1&start=%d&end=%d", storeStart, storeEnd)
			r.waitFor(t, token, all, "both included", func(m map[string]history.Machine) bool {
				return hasState("d-a", history.StateIncluded)(m) && hasState("d-b", history.StateIncluded)(m)
			})

			compared, cache := map[string]float64{}, int64(0)
			for request, query := range storeQueries() {
				resp, got := r.machines(t, token, request)
				if len(got) != 2 {
					t.Fatalf("%s: %d machines, want 2", request, len(got))
				}
				if resp.BucketSeconds != query.BucketSeconds || resp.Start != query.Start || resp.End != query.End || resp.Group != query.Group {
					t.Errorf("%s: answered for %+v", request, resp)
				}
				for id, dir := range dirs {
					equalsStore(t, id+" "+request, dir, query, got[id])
					for _, v := range got[id].Totals {
						compared[query.Metric] += v
					}
					if split := got[id].TokenSplit; split != nil {
						cache += int64(split.Cache)
					}
				}
			}
			if compared["cost"] == 0 || compared["tokens"] == 0 || compared["co2"] == 0 || cache == 0 {
				t.Fatalf("compared only zeros: %v, %d cache tokens", compared, cache)
			}
		})
	}
}

// storeTotal is a request for everything, by session.
var storeTotal = fmt.Sprintf("by_machine=1&group=session&start=%d&end=%d", storeStart, storeEnd)

// TestRelayHistoryCountsLaterRowsOnce adds rows while the log is being sent and
// after it, and asks the whole time. With -race it also covers a part that comes
// in during an answer.
func TestRelayHistoryCountsLaterRowsOnce(t *testing.T) {
	r := newHistoryRelay(t)
	_, token := r.token(t, "ws")
	dir := filepath.Join(t.TempDir(), "cost")
	rng := rand.New(rand.NewSource(11))
	seedStore(t, rng, dir, 1200)
	query := outbound.SeriesQuery{Start: storeStart, End: storeEnd, BucketSeconds: 86400, Group: "session", Metric: "cost"}
	startDaemon(t, r, token, "d1", "Machine", dir)
	r.waitFor(t, token, storeTotal, "connected", func(m map[string]history.Machine) bool { return len(m) == 1 })
	for i := 0; i < 400; i++ {
		appendCostRows(t, dir, "late", costRow{TS: storeStart + int64(i)*60, Session: fmt.Sprintf("late%d", i%5), Cost: float64(i) * 0.3})
		if i%40 == 0 {
			r.machines(t, token, storeTotal)
		}
	}
	want, err := filesystem.NewCostTrackerWithDir(dir).CostSeries(query)
	if err != nil {
		t.Fatalf("the store's own answer: %v", err)
	}
	got := r.waitFor(t, token, storeTotal, "all rows", func(m map[string]history.Machine) bool {
		return reflect.DeepEqual(m["d1"].Totals, want.Totals)
	})
	equalsStore(t, "after the last row", dir, query, got["d1"])
}

// --- connections written by hand ---

// dialUsageDaemon connects as a daemon that announces usageLog in its hello.
func dialUsageDaemon(t *testing.T, r *historyRelay, token, id, label, usageLog string) *websocket.Conn {
	t.Helper()
	c := dial(t, r.wsURL)
	if err := c.WriteJSON(relay.Hello{
		Type: relay.MsgHello, ProtocolVersion: relay.ProtocolVersion, Role: relay.RoleDaemon,
		DaemonID: id, DaemonLabel: label, Token: token, UsageLog: usageLog,
	}); err != nil {
		t.Fatalf("hello: %v", err)
	}
	var ack relay.HelloAck
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := c.ReadJSON(&ack); err != nil || ack.Type != relay.MsgHelloAck {
		t.Fatalf("expected hello_ack: err=%v ack=%+v", err, ack)
	}
	c.SetReadDeadline(time.Time{})
	if !ack.UsageLog {
		t.Fatal("the relay does not say that it takes the usage log")
	}
	return c
}

// usageRows packs n rows of one session into a frame. The session's cost rises
// by 1 with each row after the first.
func usageRows(session string, n int, flags func(*relay.UsageLog)) relay.UsageLog {
	u := relay.UsageLog{Type: relay.MsgUsageLog, Log: "proj", Names: []string{"proj", "", session}}
	for i := 0; i < n; i++ {
		c := &u.Rows
		c.TS = append(c.TS, storeStart+int64(i))
		c.Project = append(c.Project, 0)
		c.Branch = append(c.Branch, 1)
		c.Provider = append(c.Provider, 1)
		c.Model = append(c.Model, 1)
		c.Session = append(c.Session, 2)
		c.Cost = append(c.Cost, float64(i))
		c.CO2Grams = append(c.CO2Grams, 0)
		c.CumIn = append(c.CumIn, 0)
		c.CumOut = append(c.CumOut, 0)
		c.CumRead = append(c.CumRead, 0)
		c.CumCreate = append(c.CumCreate, 0)
	}
	if flags != nil {
		flags(&u)
	}
	return u
}

func whole(u *relay.UsageLog)  { u.Start, u.Complete = true, true }
func opened(u *relay.UsageLog) { u.Start = true }

func sendFrame(t *testing.T, c *websocket.Conn, frame any) {
	t.Helper()
	if err := c.WriteJSON(frame); err != nil {
		t.Fatalf("send %T: %v", frame, err)
	}
}

// empty fails if a machine that is not included comes with values.
func empty(t *testing.T, m history.Machine) {
	t.Helper()
	if len(m.Totals) != 0 || len(m.Series) != 0 || m.TokenSplit != nil {
		t.Errorf("a machine in state %q comes with values: %+v", m.State, m)
	}
}

// TestRelayKeepsADaemonThatSends: a pong waits behind the log in the daemon's
// send buffer, so on a slow line the frames are the only sign of life in time.
func TestRelayKeepsADaemonThatSends(t *testing.T) {
	r := newHistoryRelay(t)
	r.hub.daemonTimeout = 2 * time.Second
	_, token := r.token(t, "ws")
	c := dialUsageDaemon(t, r, token, "d", "Machine", relay.UsageLogShared)
	sendFrame(t, c, usageRows("s", 1, opened))
	for start := time.Now(); time.Since(start) < 3*r.hub.daemonTimeout/2; time.Sleep(20 * time.Millisecond) {
		if err := c.WriteJSON(usageRows("s", 1, nil)); err != nil {
			t.Fatalf("closed %s after the start while frames came: %v", time.Since(start), err)
		}
	}
	sendFrame(t, c, usageRows("s", 1, func(u *relay.UsageLog) { u.Complete = true }))
	r.waitFor(t, token, storeTotal, "included", hasState("d", history.StateIncluded))
	r.waitFor(t, token, storeTotal, "offline once it is silent", hasState("d", history.StateOffline))
}

func TestRelayHistoryNamesMissingMachines(t *testing.T) {
	r := newHistoryRelay(t)
	_, token := r.token(t, "ws")

	dialUsageDaemon(t, r, token, "d-off", "Switch off", relay.UsageLogNotShared)
	dialUsageDaemon(t, r, token, "d-old", "Old daemon", "")
	half := dialUsageDaemon(t, r, token, "d-half", "Half sent", relay.UsageLogShared)
	sendFrame(t, half, usageRows("s", 5, opened))
	gone := dialUsageDaemon(t, r, token, "d-gone", "Gone", relay.UsageLogShared)
	sendFrame(t, gone, usageRows("s", 5, whole))
	r.waitFor(t, token, storeTotal, "d-gone included", hasState("d-gone", history.StateIncluded))
	before := time.Now().Unix()
	gone.Close()
	// Rows from a daemon that said it does not share, or said nothing.
	for _, id := range []string{"d-off", "d-old"} {
		c := dialUsageDaemon(t, r, token, id, id, map[string]string{"d-off": relay.UsageLogNotShared}[id])
		sendFrame(t, c, usageRows("s", 5, whole))
		sendFrame(t, c, relay.DaemonSnapshot{Type: relay.MsgDaemonSnapshot, Agents: []relay.AgentInfo{{Name: "read-" + id}}})
		const limit = 10 * time.Second
		for start := time.Now(); !strings.Contains(string(httpGetAuth(t, r.baseURL+"/api/v1/agents", token)), "read-"+id); time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > limit {
				t.Fatalf("the relay did not read the frames of %s within %s", id, limit)
			}
		}
	}

	got := r.waitFor(t, token, storeTotal, "d-gone offline", hasState("d-gone", history.StateOffline))
	want := map[string]string{
		"d-off": history.StateNotShared, "d-old": history.StateTooOld,
		"d-half": history.StateLoading, "d-gone": history.StateOffline,
	}
	if len(got) != len(want) {
		t.Errorf("%d machines, want %d: %+v", len(got), len(want), got)
	}
	for id, state := range want {
		m := got[id]
		if m.State != state {
			t.Errorf("%s: state %q, want %q", id, m.State, state)
		}
		if m.DaemonLabel == "" {
			t.Errorf("%s has no name", id)
		}
		empty(t, m)
		if (m.LastContact != 0) != (state == history.StateOffline) {
			t.Errorf("%s in state %q: last contact %d", id, state, m.LastContact)
		}
	}
	if c := got["d-gone"].LastContact; c < before || c > time.Now().Unix() {
		t.Errorf("last contact %d, want between %d and now", c, before)
	}

	sendFrame(t, half, usageRows("s", 0, func(u *relay.UsageLog) { u.Complete = true }))
	got = r.waitFor(t, token, storeTotal, "d-half included", hasState("d-half", history.StateIncluded))
	if got["d-half"].Totals["s"] != 4 {
		t.Errorf("totals %v, want 4 for s", got["d-half"].Totals)
	}
}

// TestRelayHistoryOneWorkspaceNeverSeesAnother: both daemons claim the same id,
// and neither the values nor the names of one reach the other.
func TestRelayHistoryOneWorkspaceNeverSeesAnother(t *testing.T) {
	r := newHistoryRelay(t)
	_, tokenA := r.token(t, "ws-a")
	_, tokenB := r.token(t, "ws-b")
	_, tokenC := r.token(t, "ws-c")
	a := dialUsageDaemon(t, r, tokenA, "d1", "label-of-a", relay.UsageLogShared)
	b := dialUsageDaemon(t, r, tokenB, "d1", "label-of-b", relay.UsageLogShared)
	sendFrame(t, a, usageRows("session-of-a", 3, whole))
	sendFrame(t, b, usageRows("session-of-b", 6, whole))
	offline := dialUsageDaemon(t, r, tokenB, "d2", "offline-of-b", relay.UsageLogShared)
	offline.Close()

	gotA := r.waitFor(t, tokenA, storeTotal, "a included", hasState("d1", history.StateIncluded))
	gotB := r.waitFor(t, tokenB, storeTotal, "b included, d2 offline", func(m map[string]history.Machine) bool {
		return hasState("d1", history.StateIncluded)(m) && hasState("d2", history.StateOffline)(m)
	})
	if len(gotA) != 1 || !reflect.DeepEqual(gotA["d1"].Totals, map[string]float64{"session-of-a": 2}) {
		t.Errorf("workspace a sees %+v", gotA)
	}
	if len(gotB) != 2 || !reflect.DeepEqual(gotB["d1"].Totals, map[string]float64{"session-of-b": 5}) {
		t.Errorf("workspace b sees %+v", gotB)
	}
	for who, tc := range map[string]struct {
		token   string
		foreign []string
	}{
		"a": {tokenA, []string{"-of-b", "d2"}},
		"b": {tokenB, []string{"-of-a"}},
		"c": {tokenC, []string{"-of-a", "-of-b", "d1", "d2"}},
	} {
		_, body, _ := r.get(t, tc.token, storeTotal, nil)
		for _, f := range tc.foreign {
			if strings.Contains(body, f) {
				t.Errorf("workspace %s gets %q of another workspace: %s", who, f, body)
			}
		}
	}
}

// storedRows is what the relay holds, over all machines.
func (r *historyRelay) storedRows() int {
	r.hub.usage.mu.Lock()
	defer r.hub.usage.mu.Unlock()
	return r.hub.usage.size
}

func (r *historyRelay) waitForStored(t *testing.T, want int, when string) {
	t.Helper()
	const limit = 10 * time.Second
	for start := time.Now(); r.storedRows() != want; time.Sleep(5 * time.Millisecond) {
		if time.Since(start) > limit {
			t.Fatalf("%s the relay holds %d, want %d", when, r.storedRows(), want)
		}
	}
}

func TestRelayHistorySecondConnectionDoesNotDouble(t *testing.T) {
	r := newHistoryRelay(t)
	_, token := r.token(t, "ws")
	first := dialUsageDaemon(t, r, token, "d1", "Machine", relay.UsageLogShared)
	sendFrame(t, first, usageRows("s", 11, whole))
	r.waitFor(t, token, storeTotal, "included", hasState("d1", history.StateIncluded))
	one := r.storedRows()

	second := dialUsageDaemon(t, r, token, "d1", "Machine", relay.UsageLogShared)
	r.waitFor(t, token, storeTotal, "the new connection starts empty", hasState("d1", history.StateLoading))
	sendFrame(t, second, usageRows("s", 11, whole))
	got := r.waitFor(t, token, storeTotal, "included again", hasState("d1", history.StateIncluded))
	if got["d1"].Totals["s"] != 10 {
		t.Errorf("with two connections: totals %v, want 10 for s", got["d1"].Totals)
	}

	first.Close()
	r.waitForStored(t, one, "after the old connection ended")
	_, got = r.machines(t, token, storeTotal)
	if got["d1"].State != history.StateIncluded || got["d1"].Totals["s"] != 10 {
		t.Errorf("after the old connection ended: %+v, want 10 for s", got["d1"])
	}
}

func TestRelayHistoryDropsRowsWithTheConnection(t *testing.T) {
	r := newHistoryRelay(t)
	_, reader := r.token(t, "ws")
	daemonID, daemonToken := r.token(t, "ws")

	c := dialUsageDaemon(t, r, daemonToken, "d1", "Machine", relay.UsageLogShared)
	sendFrame(t, c, usageRows("s", 11, whole))
	r.waitFor(t, reader, storeTotal, "included", hasState("d1", history.StateIncluded))
	c.Close()
	got := r.waitFor(t, reader, storeTotal, "offline", hasState("d1", history.StateOffline))
	empty(t, got["d1"])
	if n := r.storedRows(); n != 0 {
		t.Errorf("the relay holds %d after the only connection ended, want 0", n)
	}

	// A revoked token counts at once, before the relay closes the connection.
	c = dialUsageDaemon(t, r, daemonToken, "d1", "Machine", relay.UsageLogShared)
	sendFrame(t, c, usageRows("s", 11, whole))
	r.waitFor(t, reader, storeTotal, "included", hasState("d1", history.StateIncluded))
	if ok, err := revokeToken(r.tokensPath, daemonID); err != nil || !ok {
		t.Fatalf("revoke: ok=%v err=%v", ok, err)
	}
	if err := r.store.reload(); err != nil {
		t.Fatalf("reload tokens: %v", err)
	}
	_, got = r.machines(t, reader, storeTotal)
	if got["d1"].State != history.StateOffline {
		t.Errorf("with a revoked token: state %q, want offline", got["d1"].State)
	}
	empty(t, got["d1"])
	sendFrame(t, c, usageRows("s", 1, nil))
	expectClose4401(t, c)
	r.waitForStored(t, 0, "after the relay closed the revoked connection")
	if code, body, _ := r.get(t, daemonToken, storeTotal, nil); code != http.StatusUnauthorized {
		t.Errorf("a revoked token reads the history: %d %s", code, body)
	}
}

// --- limits, without a connection ---

func storeWith(limits usageLimits) (*usageStore, *time.Time) {
	now := time.Unix(storeEnd, 0)
	s := newUsageStore(limits)
	s.now = func() time.Time { return now }
	return s, &now
}

func hello(id string) relay.Hello {
	return relay.Hello{DaemonID: id, DaemonLabel: "label " + id, UsageLog: relay.UsageLogShared}
}

func storeStates(t *testing.T, s *usageStore) map[string]history.Machine {
	t.Helper()
	machines, err := s.answer("ws", outbound.SeriesQuery{
		Start: storeStart, End: storeEnd, BucketSeconds: 86400, Group: "session", Metric: "cost",
	}, func(string) bool { return false })
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	out := map[string]history.Machine{}
	for _, m := range machines {
		out[m.DaemonID] = m
	}
	return out
}

func TestUsageStoreLimits(t *testing.T) {
	t.Run("rows of a machine", func(t *testing.T) {
		s, _ := storeWith(usageLimits{rowsPerMachine: 22, rowsPerRelay: 1000, valuesPerMachine: 1000, remember: time.Hour, remembered: 10})
		big, small := s.connect("ws", "", hello("big")), s.connect("ws", "", hello("small"))
		s.take(small, usageRows("s", 20, whole), nil) // 20 rows and two for the names
		s.take(big, usageRows("s", 10, whole), nil)
		s.take(big, usageRows("s", 11, nil), nil)
		got := storeStates(t, s)
		if got["small"].State != history.StateIncluded || got["small"].Totals["s"] != 19 {
			t.Errorf("at the limit: %+v, want included with 19", got["small"])
		}
		if got["big"].State != history.StateTooMuch {
			t.Errorf("over the limit: state %q, want too_much", got["big"].State)
		}
		empty(t, got["big"])
		s.take(big, usageRows("s", 2, func(u *relay.UsageLog) { u.Complete = true }), nil)
		if got := storeStates(t, s)["big"]; got.State != history.StateTooMuch {
			t.Errorf("a later part turned too_much into %q", got.State)
		}
		if s.size != 22 {
			t.Errorf("the store counts %d, want only the small machine's 22", s.size)
		}
		s.take(big, usageRows("s", 3, whole), nil)
		if got := storeStates(t, s)["big"]; got.State != history.StateIncluded || got.Totals["s"] != 2 {
			t.Errorf("a log opened again: %+v, want included with 2", got)
		}
	})
	t.Run("rows of the relay", func(t *testing.T) {
		s, _ := storeWith(usageLimits{rowsPerMachine: 100, rowsPerRelay: 30, valuesPerMachine: 1000, remember: time.Hour, remembered: 10})
		first, second := s.connect("ws", "", hello("first")), s.connect("other", "", hello("second"))
		s.take(first, usageRows("s", 20, whole), nil)
		s.take(second, usageRows("s", 20, whole), nil)
		if got := storeStates(t, s)["first"]; got.State != history.StateIncluded {
			t.Errorf("the machine that was there first: state %q, want included", got.State)
		}
		if second.state() != history.StateTooMuch {
			t.Errorf("the machine that went over: state %q, want too_much", second.state())
		}
	})
	t.Run("names count by their length", func(t *testing.T) {
		s, _ := storeWith(usageLimits{rowsPerMachine: 100, rowsPerRelay: 1000, valuesPerMachine: 1000, remember: time.Hour, remembered: 10})
		l := s.connect("ws", "", hello("d"))
		s.take(l, usageRows(strings.Repeat("n", 100*usageRowBytes), 1, whole), nil)
		if got := storeStates(t, s)["d"]; got.State != history.StateTooMuch {
			t.Errorf("one row with a name as long as 100 rows: state %q, want too_much", got.State)
		}
	})
	t.Run("values of a calculation", func(t *testing.T) {
		limits := usageLimits{rowsPerMachine: 100, rowsPerRelay: 1000, valuesPerMachine: 20, remember: time.Hour, remembered: 10}
		s, _ := storeWith(limits)
		s.take(s.connect("ws", "", hello("one")), usageRows("s", 5, whole), nil)
		two := s.connect("ws", "", hello("two"))
		s.take(two, usageRows("s", 5, opened), nil)
		s.take(two, usageRows("t", 5, func(u *relay.UsageLog) { u.Complete = true }), nil)
		for buckets, want := range map[int64]string{10: history.StateIncluded, 20: history.StateTooMuch} {
			machines, err := s.answer("ws", outbound.SeriesQuery{
				Start: storeStart, End: storeStart + buckets, BucketSeconds: 1, Group: "session", Metric: "cost",
			}, func(string) bool { return false })
			if err != nil || len(machines) != 2 {
				t.Fatalf("answer: %+v, %v", machines, err)
			}
			if machines[0].State != history.StateIncluded || machines[1].State != want {
				t.Errorf("%d buckets for one and for two names: states %q and %q, want included and %q",
					buckets, machines[0].State, machines[1].State, want)
			}
			if want == history.StateTooMuch {
				empty(t, machines[1])
			}
		}
	})
	t.Run("short names count too", func(t *testing.T) {
		s, _ := storeWith(usageLimits{rowsPerMachine: 100, rowsPerRelay: 1000, valuesPerMachine: 1_000_000, remember: time.Hour, remembered: 10})
		l := s.connect("ws", "", hello("d"))
		u := usageRows("s", 60, whole)
		for i := range 60 {
			for _, column := range [][]int{u.Rows.Project, u.Rows.Branch, u.Rows.Provider, u.Rows.Model, u.Rows.Session} {
				column[i] = len(u.Names)
				u.Names = append(u.Names, fmt.Sprint("n", len(u.Names)))
			}
		}
		s.take(l, u, nil)
		if got := storeStates(t, s)["d"]; got.State != history.StateTooMuch {
			t.Errorf("60 rows with five new names each: state %q, want too_much", got.State)
		}
	})
	t.Run("a row is as big as the limit assumes", func(t *testing.T) {
		if size := unsafe.Sizeof(outbound.UsageRow{}); size != usageRowBytes {
			t.Errorf("outbound.UsageRow has %d bytes, usageRowBytes says %d", size, usageRowBytes)
		}
	})
}

// TestUsageStoreMakesRoomForAReconnect: a daemon that comes back before the relay
// has noticed that its old connection is dead must not stand in its own way.
func TestUsageStoreMakesRoomForAReconnect(t *testing.T) {
	s, _ := storeWith(usageLimits{rowsPerMachine: 100, rowsPerRelay: 30, valuesPerMachine: 1000, remember: time.Hour, remembered: 10})
	old := s.connect("ws", "", hello("d"))
	s.take(old, usageRows("s", 20, whole), nil)
	now := s.connect("ws", "", hello("d"))
	s.take(now, usageRows("s", 20, whole), nil)
	if got := storeStates(t, s)["d"]; got.State != history.StateIncluded || got.Totals["s"] != 19 {
		t.Errorf("connected again: %+v, want included with 19", got)
	}
	s.take(old, usageRows("s", 5, nil), nil)
	s.disconnect(old)
	if got := storeStates(t, s)["d"]; got.State != history.StateIncluded || got.Totals["s"] != 19 {
		t.Errorf("after the old connection ended: %+v, want included with 19", got)
	}
	s.disconnect(now)
	if s.size != 0 {
		t.Errorf("without a connection the store counts %d, want 0", s.size)
	}
}

// TestUsageStoreAnswerIsASnapshot: an answer is calculated without the lock, so
// what comes in meanwhile must not reach the rows it reads.
func TestUsageStoreAnswerIsASnapshot(t *testing.T) {
	s, _ := storeWith(defaultUsageLimits())
	l := s.connect("ws", "", hello("d"))
	s.take(l, usageRows("s", 5, whole), nil)
	found := s.list("ws", func(string) bool { return false })
	s.take(l, usageRows("s", 5, func(u *relay.UsageLog) { u.Log = "another" }), nil)
	s.take(l, usageRows("s", 7, nil), nil)
	if logs := found[0].logs; len(logs) != 1 || len(logs["proj"]) != 5 {
		t.Errorf("the answer reads %d logs and %d rows of the first, want 1 and 5", len(logs), len(logs["proj"]))
	}
}

func TestUsageStoreForgetsMachines(t *testing.T) {
	s, now := storeWith(usageLimits{rowsPerMachine: 100, rowsPerRelay: 1000, valuesPerMachine: 1000, remember: 30 * 24 * time.Hour, remembered: 2})
	s.disconnect(s.connect("ws", "", hello("a")))
	left := now.Unix()
	*now = now.Add(30 * 24 * time.Hour)
	if got := storeStates(t, s)["a"]; got.State != history.StateOffline || got.LastContact != left {
		t.Errorf("after 30 days: %+v, want offline since %d", got, left)
	}
	*now = now.Add(time.Second)
	if got := storeStates(t, s); len(got) != 0 {
		t.Errorf("after more than 30 days: %+v, want nothing", got)
	}
	if len(s.workspaces) != 0 {
		t.Errorf("%d workspaces are left, want 0", len(s.workspaces))
	}

	s.connect("ws", "", hello("here"))
	for _, id := range []string{"1st", "2nd", "3rd"} {
		*now = now.Add(time.Second)
		s.disconnect(s.connect("ws", "", hello(id)))
	}
	got := storeStates(t, s)
	if len(got) != 3 || got["1st"].State != "" || got["here"].State != history.StateLoading {
		t.Errorf("with at most 2 remembered: %+v, want here, 2nd and 3rd", got)
	}

	*now = now.Add(time.Second)
	for i := range 5 {
		s.disconnect(s.connect("other", "", hello(fmt.Sprint("o", i))))
	}
	if got := storeStates(t, s); len(got) != 3 {
		t.Errorf("after machines left another workspace: %+v, want the same three", got)
	}
}

// TestUsageStoreRemembersLittle: what a daemon calls itself does not decide how
// much the relay keeps of it once it is gone.
func TestUsageStoreRemembersLittle(t *testing.T) {
	s, _ := storeWith(defaultUsageLimits())
	long := strings.Repeat("ä", 5000)
	h := hello("d")
	h.DaemonLabel = long
	s.disconnect(s.connect("ws", "", h))
	s.disconnect(s.connect("ws", "", hello(long)))
	got := storeStates(t, s)
	if len(got) != 1 || len(got["d"].DaemonLabel) > 300 || !strings.HasPrefix(long, got["d"].DaemonLabel) {
		t.Errorf("remembered %d machines, d with a label of %d bytes: want only d, with the beginning of its label",
			len(got), len(got["d"].DaemonLabel))
	}
}

// TestUsageStoreOpensALogAgain: a daemon that could not read its log on sends it
// again from the start.
func TestUsageStoreOpensALogAgain(t *testing.T) {
	s, _ := storeWith(defaultUsageLimits())
	l := s.connect("ws", "", hello("d"))
	s.take(l, usageRows("old", 5, whole), nil)
	s.take(l, relay.UsageLog{Start: true}, nil)
	got := storeStates(t, s)["d"]
	if got.State != history.StateLoading {
		t.Errorf("opened again and still empty: state %q, want loading", got.State)
	}
	empty(t, got)
	s.take(l, usageRows("new", 5, func(u *relay.UsageLog) { u.Complete = true }), nil)
	if got := storeStates(t, s)["d"]; len(got.Totals) != 1 || got.Totals["new"] != 4 {
		t.Errorf("opened again: %+v, want included with 4 for new only", got)
	}
}

func TestUsageStoreRefusesDamagedParts(t *testing.T) {
	damaged := map[string]func(*relay.UsageLog){
		"a short column":          func(u *relay.UsageLog) { u.Rows.Cost = u.Rows.Cost[:1] },
		"a name it does not list": func(u *relay.UsageLog) { u.Rows.Session[1] = 3 },
		"a negative name":         func(u *relay.UsageLog) { u.Rows.Project[1] = -1 },
		// Added up, such values are infinite, and JSON has no infinity.
		"a cost beyond measure": func(u *relay.UsageLog) { u.Rows.Cost[0], u.Rows.Cost[1] = -1.5e308, 1.5e308 },
		"a CO2 beyond measure":  func(u *relay.UsageLog) { u.Rows.CO2Grams[1] = 1.5e308 },
	}
	for name, damage := range damaged {
		t.Run(name, func(t *testing.T) {
			s, _ := storeWith(defaultUsageLimits())
			l := s.connect("ws", "", hello("d"))
			s.take(l, usageRows("s", 5, whole), nil)
			s.take(l, usageRows("s", 5, damage), nil)
			s.take(l, usageRows("s", 5, func(u *relay.UsageLog) { u.Complete = true }), nil)
			got := storeStates(t, s)["d"]
			if got.State != history.StateLoading {
				t.Errorf("state %q, want loading: rows are missing", got.State)
			}
			empty(t, got)
			s.take(l, usageRows("s", 5, whole), nil)
			if got := storeStates(t, s)["d"]; got.State != history.StateIncluded || got.Totals["s"] != 4 {
				t.Errorf("after the log was opened again: %+v, want included with 4", got)
			}
		})
	}
	t.Run("not JSON of this form", func(t *testing.T) {
		r := newHistoryRelay(t)
		_, token := r.token(t, "ws")
		c := dialUsageDaemon(t, r, token, "d", "Machine", relay.UsageLogShared)
		sendFrame(t, c, usageRows("s", 5, whole))
		r.waitFor(t, token, storeTotal, "included", hasState("d", history.StateIncluded))
		sendFrame(t, c, map[string]any{"type": relay.MsgUsageLog, "rows": map[string]any{"ts": "soon"}})
		r.waitFor(t, token, storeTotal, "loading", hasState("d", history.StateLoading))
	})
	t.Run("the daemon does not decide how long the log line is", func(t *testing.T) {
		var lines strings.Builder
		log.SetOutput(&lines)
		defer log.SetOutput(os.Stderr)
		s, _ := storeWith(defaultUsageLimits())
		var u relay.UsageLog
		err := json.Unmarshal([]byte(`{"rows":{"ts":[`+strings.Repeat("9", 100_000)+`]}}`), &u)
		s.take(s.connect("ws", "", hello("d")), u, err)
		if n := lines.Len(); n == 0 || n > 500 {
			t.Errorf("a number of 100,000 digits made a log line of %d bytes, want one of at most 500", n)
		}
	})
}

// --- the route ---

func TestRelayHistoryRoute(t *testing.T) {
	r := newHistoryRelay(t, "dash.example:8443")
	_, token := r.token(t, "ws")
	query := "by_machine=1&range=day"

	for name, tc := range map[string]struct {
		token, query string
		code         int
		names        string
	}{
		"a token":                  {token, query, http.StatusOK, `"machines":[]`},
		"the token in the address": {"", query + "&token=" + token, http.StatusOK, `"machines":[]`},
		"no token":                 {"", query, http.StatusUnauthorized, "unauthorized"},
		"a wrong token":            {token + "x", query, http.StatusUnauthorized, "unauthorized"},
		"not by machine":           {token, "range=day", http.StatusBadRequest, "by_machine=1"},
		"agents":                   {token, query + "&chart=agents", http.StatusBadRequest, "cannot be added up over machines"},
		"state":                    {token, query + "&chart=state", http.StatusBadRequest, "cannot be added up over machines"},
		"yield":                    {token, query + "&chart=yield", http.StatusBadRequest, "cannot be added up over machines"},
		"dora":                     {token, query + "&chart=dora&project=p", http.StatusBadRequest, "cannot be added up over machines"},
		"autonomy_projects":        {token, query + "&chart=autonomy_projects", http.StatusBadRequest, "cannot be added up over machines"},
		"autonomy_duration":        {token, query + "&chart=autonomy_duration", http.StatusBadRequest, "cannot be added up over machines"},
		"a chart that is not one":  {token, query + "&chart=nope", http.StatusBadRequest, "cannot be added up over machines"},
		"the plan basis":           {token, query + "&cost_basis=plan", http.StatusBadRequest, "cost_basis"},
		"an unknown group":         {token, query + "&group=planet", http.StatusBadRequest, "unknown group: planet"},
		"cost by token type":       {token, query + "&group=token_type", http.StatusBadRequest, "requires chart=tokens"},
		"an unknown token type":    {token, query + "&token_type=free", http.StatusBadRequest, "invalid token_type"},
		"an unknown range":         {token, "by_machine=1&range=decade", http.StatusBadRequest, "invalid range"},
		"a span too long for a number": {token, "by_machine=1&start=-9223372036854775807&end=9223372036854775807",
			http.StatusBadRequest, "invalid range"},
		"the longest span": {token, "by_machine=1&start=0&end=9223372036854775807&bucket=9223372036854775807",
			http.StatusOK, `"bucket_starts":[0]`},
	} {
		t.Run(name, func(t *testing.T) {
			code, body, header := r.get(t, tc.token, tc.query, nil)
			if code != tc.code || !strings.Contains(body, tc.names) {
				t.Errorf("status %d body %q, want %d naming %q", code, body, tc.code, tc.names)
			}
			if got := header.Get("Cache-Control"); code == http.StatusOK && got != "no-store" {
				t.Errorf("Cache-Control %q: a client may keep the names of every machine on its disk", got)
			}
		})
	}
}

func TestRelayHistoryOrigins(t *testing.T) {
	for name, tc := range map[string]struct {
		allowed []string
		origin  string
		ok      bool
	}{
		"loopback by default":            {nil, "http://127.0.0.1:7837", true},
		"another site by default":        {nil, "https://evil.example", false},
		"a listed address":               {[]string{"dash.example:8443"}, "https://dash.example:8443", true},
		"another port than listed":       {[]string{"dash.example:8443"}, "https://dash.example", false},
		"loopback when a list is set":    {[]string{"dash.example:8443"}, "http://127.0.0.1:7837", false},
		"a page without an address":      {nil, "null", false},
		"a name that begins like a good": {nil, "http://127.0.0.1.evil.example", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newHistoryRelay(t, tc.allowed...)
			_, token := r.token(t, "ws")
			code, body, header := r.get(t, token, "by_machine=1", http.Header{"Origin": {tc.origin}})
			allowed := header.Get("Access-Control-Allow-Origin")
			if tc.ok && (code != http.StatusOK || allowed != tc.origin) {
				t.Errorf("status %d, allowed origin %q, want 200 for %q", code, allowed, tc.origin)
			}
			if !tc.ok && (code != http.StatusForbidden || allowed != "" || strings.Contains(body, "machines")) {
				t.Errorf("status %d, allowed origin %q, body %q, want 403 without one", code, allowed, body)
			}
			if header.Get("Vary") != "Origin" {
				t.Errorf("Vary %q, want Origin: a cache must not hand one page's answer to another", header.Get("Vary"))
			}

			// What a browser asks before it sends the token.
			req, err := http.NewRequest(http.MethodOptions, r.baseURL+"/api/v1/history?by_machine=1", nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Access-Control-Request-Method", "GET")
			req.Header.Set("Access-Control-Request-Headers", "authorization")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("OPTIONS: %v", err)
			}
			resp.Body.Close()
			granted := resp.StatusCode == http.StatusNoContent &&
				resp.Header.Get("Access-Control-Allow-Origin") == tc.origin &&
				resp.Header.Get("Access-Control-Allow-Headers") == "Authorization" &&
				resp.Header.Get("Access-Control-Allow-Credentials") == ""
			if granted != tc.ok {
				t.Errorf("OPTIONS: status %d headers %v, want granted=%v", resp.StatusCode, resp.Header, tc.ok)
			}
		})
	}
	t.Run("a refused token can be read", func(t *testing.T) {
		r := newHistoryRelay(t)
		code, _, header := r.get(t, "wrong", "by_machine=1", http.Header{"Origin": {"http://localhost:7837"}})
		if code != http.StatusUnauthorized || header.Get("Access-Control-Allow-Origin") != "http://localhost:7837" {
			t.Errorf("status %d headers %v: the page cannot tell a wrong token from a relay that is down", code, header)
		}
	})
	t.Run("no Origin", func(t *testing.T) {
		r := newHistoryRelay(t)
		_, token := r.token(t, "ws")
		code, _, header := r.get(t, token, "by_machine=1", nil)
		if code != http.StatusOK || header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("status %d headers %v, want 200 without a grant", code, header)
		}
	})
}

// TestRelayHistoryIsNeverOnDisk runs the real relay. It answers with a project
// name that no file in its data folder contains.
func TestRelayHistoryIsNeverOnDisk(t *testing.T) {
	const marker = "marker-project-7f3a"
	data := t.TempDir()
	_, token := mustIssueToken(t, filepath.Join(data, tokensFilename), "test", "")
	addr, logged := bootRelay(t, "--data-dir", data, "--auth", "tokens-file")
	r := &historyRelay{baseURL: "http://" + addr, wsURL: "ws://" + addr + "/api/v1/sessions/stream"}

	dir := filepath.Join(t.TempDir(), "cost")
	appendCostRows(t, dir, marker,
		costRow{TS: storeStart, Project: marker, Session: "s", Cost: 1},
		costRow{TS: storeStart + 60, Project: marker, Session: "s", Cost: 3})
	stop := startDaemon(t, r, token, "d1", "Machine", dir)
	query := fmt.Sprintf("by_machine=1&start=%d&end=%d", storeStart, storeEnd)
	r.waitFor(t, token, query, "the marker", func(m map[string]history.Machine) bool { return m["d1"].Totals[marker] == 2 })
	search := func(when string) {
		files := 0
		if err := filepath.WalkDir(data, func(path string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			files++
			content, err := os.ReadFile(path)
			if strings.Contains(path+string(content), marker) {
				t.Errorf("%s: %s contains the project name", when, path)
			}
			return err
		}); err != nil {
			t.Fatalf("search the data folder: %v", err)
		}
		if files == 0 {
			t.Fatal("the relay's data folder has no file, so this looked at the wrong one")
		}
	}
	search("while the daemon is connected")
	stop()
	r.waitFor(t, token, query, "offline", hasState("d1", history.StateOffline))
	search("after it left")
	if strings.Contains(logged.String(), marker) {
		t.Errorf("the relay's log contains the project name:\n%s", logged)
	}
}
