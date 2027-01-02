package services_test

import (
	"context"
	"maps"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

const labelSocket = "/cfg/herdr/herdr.sock"

// labelRig is a sweeper over a real detector and a real cost log. The servers'
// panes are a map, which fails to answer while it is nil.
type labelRig struct {
	t       *testing.T
	repo    *mockRepo
	costs   *filesystem.CostTracker
	det     *services.SessionDetector
	sweeper *services.PaneLabelSweeper
	log     *mockLogger
	push    *mockBroadcaster
	granted bool
	panes   map[string]map[string]string
	asked   int
}

func newLabelRig(t *testing.T) *labelRig {
	r := &labelRig{t: t, repo: newMockRepo(), costs: filesystem.NewCostTrackerWithDir(t.TempDir()), log: &mockLogger{}, push: &mockBroadcaster{}, granted: true}
	r.det = services.NewSessionDetector(nil, services.SessionDetectorDeps{Repo: r.repo, Log: r.log, Broadcaster: r.push, Version: "test"})
	r.det.SetCostTracker(r.costs)
	r.restart()
	return r
}

// restart makes a new sweeper, as a new daemon has.
func (r *labelRig) restart() {
	r.sweeper = services.NewPaneLabelSweeper(services.PaneLabelSweeperDeps{
		Sessions: r.repo, Writer: r.det, Log: r.log, Prefixes: session.DefaultRefPrefixes(),
		Granted: func() bool { return r.granted },
		Read: func(_ context.Context, socket string) (map[string]map[string]string, bool) {
			r.asked++
			if socket != labelSocket {
				r.t.Errorf("asked %q", socket)
			}
			return r.panes, r.panes != nil
		},
	})
}

func (r *labelRig) add(id, parent, pane string) *session.SessionState {
	st := &session.SessionState{SessionID: id, ParentSessionID: parent, ProjectName: "demo", State: session.StateWorking, UpdatedAt: 7,
		Metrics: &session.SessionMetrics{}}
	if pane != "" {
		st.Launcher = &session.Launcher{HerdrPaneID: pane, HerdrSocketPath: labelSocket}
	}
	r.repo.states[id] = st
	return st
}

// spend sets what the session has cost so far and records it as the detector
// does after a pass over the transcript.
func (r *labelRig) spend(id string, usd float64) {
	r.t.Helper()
	st, _ := r.repo.Load(id)
	st.Metrics.EstimatedCostUSD = usd
	_ = r.repo.Save(st)
	if err := r.costs.RecordSnapshot(st); err != nil {
		r.t.Fatal(err)
	}
}

func (r *labelRig) sweep() { r.sweeper.RunOnce(context.Background()) }

func (r *labelRig) want(when, id string, labels map[string]string) {
	r.t.Helper()
	got := map[string]string{}
	for name, ref := range r.repo.states[id].Refs {
		got[name] = ref.Value
	}
	if !maps.Equal(got, labels) {
		r.t.Errorf("%s: %s has the labels %v, want %v", when, id, got, labels)
	}
}

// spentUnder is today's cost of the project under filter, from both readers:
// the trailing window and the time series.
func (r *labelRig) spentUnder(filter session.RefFilter) float64 {
	r.t.Helper()
	windows := map[string]int64{"day": 86400}
	costs, err := r.costs.RefCostsInWindows(windows, filter)
	if filter == nil {
		costs, err = r.costs.CostsInWindows(windows)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	series, err := r.costs.CostSeries(outbound.SeriesQuery{Start: 0, End: 1 << 40, BucketSeconds: 1 << 30, Group: "project", Refs: filter})
	if err != nil {
		r.t.Fatal(err)
	}
	if a, b := costs.ByProject["day"]["demo"], series.Totals["demo"]; math.Abs(a-b) > 1e-9 {
		r.t.Errorf("under %v the window says %v and the series %v", filter, a, b)
	}
	return series.Totals["demo"]
}

func (r *labelRig) wantSpent(filter session.RefFilter, usd float64) {
	r.t.Helper()
	if got := r.spentUnder(filter); math.Abs(got-usd) > 1e-9 {
		r.t.Errorf("under %v: %v USD, want %v", filter, got, usd)
	}
}

// A permanent agent does one run after the other in one session. What each has
// cost must not depend on when the last cost row happened to be written: rows
// are at least a minute apart, and everything here happens within a second.
func TestPaneLabelSweep_TwoRunsInOneSessionSplitTheCost(t *testing.T) {
	r := newLabelRig(t)
	r.add("s", "", "p1")
	r.spend("s", 0)
	r.spend("s", 0.25) // no row of its own: too soon
	r.panes = map[string]map[string]string{"p1": {"owner_agent": "builder", "owner_run": "one"}}
	r.sweep()
	r.want("first reading", "s", map[string]string{"owner_agent": "builder", "owner_run": "one"})
	r.spend("s", 2)
	r.panes["p1"] = map[string]string{"owner_agent": "builder", "owner_run": "two"}
	r.sweep()
	r.spend("s", 7)
	r.panes["p1"] = nil
	r.sweep()
	r.want("labels taken off", "s", nil)
	r.spend("s", 17)
	st, _ := r.repo.Load("s")
	if err := r.costs.FlushSnapshot(st); err != nil {
		t.Fatal(err)
	}

	// The 0.25 before the first reading belongs to the first run.
	r.wantSpent(session.RefFilter{"owner_run": "one"}, 2)
	r.wantSpent(session.RefFilter{"owner_run": "two"}, 5)
	r.wantSpent(session.RefFilter{"owner_agent": "builder"}, 7)
	r.wantSpent(session.RefFilter{"owner_agent": "builder", "owner_run": "two"}, 5)
	r.wantSpent(session.RefFilter{"owner_agent": "planner"}, 0)
	// Lock: without a filter nothing changes.
	r.wantSpent(nil, 17)
}

// A session that was read without labels and gets some later was nobody's until
// then. So was one that had labels before the daemon started again.
func TestPaneLabelSweep_LaterLabelsDoNotTakeEarlierCost(t *testing.T) {
	r := newLabelRig(t)
	r.add("s", "", "p1")
	r.spend("s", 0)
	r.panes = map[string]map[string]string{"p1": {}}
	r.sweep()
	r.spend("s", 3)
	r.panes["p1"] = map[string]string{"owner_run": "one"}
	r.sweep()
	r.spend("s", 4)
	r.restart()
	r.panes["p1"] = map[string]string{"owner_run": "two"}
	r.sweep()
	r.wantSpent(session.RefFilter{"owner_run": "one"}, 1)
	r.wantSpent(nil, 4)
}

func TestPaneLabelSweep_WhatKeepsAndWhatRemovesLabels(t *testing.T) {
	r := newLabelRig(t)
	builder := map[string]string{"owner_agent": "builder"}
	r.add("s", "", "p1")
	r.panes = map[string]map[string]string{"p1": {"owner_agent": "builder", "irr_state": "working"}}
	r.sweep()
	r.want("read", "s", builder)
	if got := r.repo.states["s"].UpdatedAt; got != 7 {
		t.Errorf("a label moved UpdatedAt to %d: it is no activity of the session", got)
	}
	saves, sent := r.repo.saves, len(r.push.msgs)
	r.sweep()
	if r.repo.saves != saves || len(r.push.msgs) != sent || sent != 1 {
		t.Errorf("the same labels again: %d saves and %d messages, want %d and 1", r.repo.saves, len(r.push.msgs), saves)
	}

	pane := r.panes
	r.panes = nil
	r.sweep()
	r.sweep()
	r.want("herdr does not answer", "s", builder)
	if len(r.log.errors) != 1 {
		t.Errorf("two unanswered sweeps logged %q, want one line", r.log.errors)
	}
	r.panes = map[string]map[string]string{"p2": {"owner_agent": "other"}}
	r.sweep()
	r.want("the pane is not in the list", "s", builder)

	r.panes = pane
	r.repo.states["s"].Launcher = nil
	r.sweep()
	r.want("where it runs is not known", "s", builder)
	r.repo.states["s"].Launcher = &session.Launcher{TermProgram: "ghostty"}
	r.sweep()
	r.want("it runs in another terminal now", "s", nil)

	r.repo.states["s"].Launcher = &session.Launcher{HerdrPaneID: "p1", HerdrSocketPath: labelSocket + "/"}
	r.sweep()
	r.want("back in the pane", "s", builder)
	asked := r.asked
	r.granted = false
	r.sweep()
	r.want("permission withdrawn", "s", nil)
	if r.asked != asked {
		t.Error("asked herdr without the permission")
	}
}

func TestPaneLabelSweep_SubagentsHaveTheLabelsOfTheirParent(t *testing.T) {
	r := newLabelRig(t)
	r.add("parent", "", "p1")
	r.add("child", "parent", "")
	r.add("grandchild", "child", "p2")
	r.add("loop-a", "loop-b", "")
	r.add("loop-b", "loop-a", "")
	r.panes = map[string]map[string]string{"p1": {"owner_agent": "builder"}, "p2": {"owner_agent": "other"}}
	r.sweep()
	r.want("read", "child", map[string]string{"owner_agent": "builder"})
	r.want("read", "grandchild", map[string]string{"owner_agent": "builder"})
	if r.asked != 1 {
		t.Errorf("asked %d times for one server, want once", r.asked)
	}
	r.panes["p1"] = map[string]string{"owner_agent": "planner"}
	r.sweep()
	r.want("the parent's changed", "grandchild", map[string]string{"owner_agent": "planner"})
	// A subagent has a launcher of its own. What its pane says once the parent
	// is gone is about the session that runs there next.
	r.repo.states["child"].Launcher = &session.Launcher{HerdrPaneID: "p1", HerdrSocketPath: labelSocket}
	r.sweep()
	r.spend("child", 2)
	delete(r.repo.states, "parent")
	r.panes["p1"] = map[string]string{"owner_agent": "builder"}
	r.sweep()
	child, _ := r.repo.Load("child")
	child.Metrics.EstimatedCostUSD = 7
	if err := r.costs.FlushSnapshot(child); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"child", "grandchild"} {
		r.want("the parent is gone", id, map[string]string{"owner_agent": "planner"})
	}
	r.wantSpent(session.RefFilter{"owner_agent": "planner"}, 7)
	r.wantSpent(session.RefFilter{"owner_agent": "builder"}, 0)
	r.granted = false
	r.sweep()
	r.want("the permission is withdrawn", "child", map[string]string{})
}

// A session's provider is often known only some rows in. Its cost belongs to
// that provider with a filter, as it does without one.
func TestRefCostsGoToTheProviderTheSessionHasNow(t *testing.T) {
	r := newLabelRig(t)
	provider := ""
	r.costs.SetProviderResolver(func(*session.SessionState) string { return provider })
	r.add("s", "", "p1")
	r.panes = map[string]map[string]string{"p1": {"owner_run": "one"}}
	r.spend("s", 1)
	r.sweep()
	st, _ := r.repo.Load("s")
	for _, row := range []struct {
		usd      float64
		provider string
	}{{4, ""}, {5, "anthropic"}} {
		st.Metrics.EstimatedCostUSD, provider = row.usd, row.provider
		if err := r.costs.FlushSnapshot(st); err != nil {
			t.Fatal(err)
		}
	}
	windows := map[string]int64{"day": 86400}
	all, err := r.costs.CostsInWindows(windows)
	if err != nil {
		t.Fatal(err)
	}
	labelled, err := r.costs.RefCostsInWindows(windows, session.RefFilter{"owner_run": "one"})
	if err != nil {
		t.Fatal(err)
	}
	if want, got := all.ByProvider["day"], labelled.ByProvider["day"]; len(want) != 1 || !maps.Equal(want, got) {
		t.Errorf("by provider: %v under a label that every row has, %v without", got, want)
	}
}

// A subagent can be over before the next sweep, and its cost rows must name the
// owner all the same.
func TestNewSubagentStartsWithTheLabelsOfItsParent(t *testing.T) {
	repo := newMockRepo()
	refs := session.Refs{"owner_run": {Value: "one", Source: session.RefSourceHerdrPaneToken}}
	repo.states["parent"] = &session.SessionState{SessionID: "parent", State: session.StateWorking, UpdatedAt: time.Now().Unix(), Refs: refs}
	tw := newMockAgentWatcher()
	det := services.NewSessionDetector([]inbound.Watcher{tw}, services.SessionDetectorDeps{
		PW: newMockProcessWatcher(), Repo: repo, Log: &mockLogger{}, Git: &mockGit{}, Metrics: &mockMetrics{}, Version: "test",
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- det.Run(ctx) }()
	path := filepath.Join(t.TempDir(), "child.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tw.ch <- agent.Event{Type: agent.EventNewSession, SessionID: "child", ParentSessionID: "parent", TranscriptPath: path}
	waitForCondition(func() bool { child, _ := repo.Load("child"); return child != nil }, 5*time.Second)
	cancel()
	<-done
	child, _ := repo.Load("child")
	if child == nil || !maps.Equal(child.Refs, refs) {
		t.Errorf("the new subagent is %+v, want it with the labels %v", child, refs)
	}
}
