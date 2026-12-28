package opencode

import (
	"reflect"
	"strings"
	"testing"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// TestComputeMetrics_V2Store is #2106's red-first metrics test: on an opencode
// 2.x store ComputeMetrics reads the session's totals from session_v2, its
// model and context from the assistant rows, its open tools from content[]'s
// tool state, and its turn end and failure from the idle row. On main it
// returned nil for every 2.x store.
func TestComputeMetrics_V2Store(t *testing.T) {
	t.Run("completed_turn_totals_come_from_session_v2", func(t *testing.T) {
		w, db := newV2Store(t)
		loadV2Fixture(t, db, v2StoreRows)
		// The fixture's local model bills nothing; a cost written here proves
		// the column is what ComputeMetrics reports.
		execAll(t, db, `UPDATE session_v2 SET cost = 0.0421 WHERE id = '`+sesToolTurn+`'`)

		m := v2MetricsFor(t, w, sesToolTurn)
		checkV2SessionTotals(t, m)
		checkV2ReportedCostProvenance(t, m)
	})

	t.Run("tokens_with_no_reported_cost_are_unpriced_not_free", func(t *testing.T) {
		w, db := newV2Store(t)
		loadV2Fixture(t, db, v2StoreRows) // the fixture's local model: session_v2.cost 0
		m := v2MetricsFor(t, w, sesToolTurn)
		checkV2ZeroCostIsUnpriced(t, m)
		checkV2LatestStep(t, m)
	})

	t.Run("tool_held_on_a_permission_is_open", func(t *testing.T) {
		w, db := newV2Store(t)
		loadV2Fixture(t, db, v2StoreRows)
		holdBackAfter(t, db, sesPermission, 4)
		setToRunningTool(t, db, sesPermission)

		m := v2MetricsFor(t, w, sesPermission)
		checkV2HeldShellCall(t, m)
	})

	t.Run("failed_outcome_reports_the_idle_rows_error", func(t *testing.T) {
		w, db := newV2Store(t)
		loadV2Fixture(t, db, v2StoreRows)

		m := v2MetricsFor(t, w, sesFailed)
		checkV2NoRouteFailure(t, m)
	})

	t.Run("interrupted_outcome_ends_the_turn_without_an_error", func(t *testing.T) {
		w, db := newV2Store(t)
		loadV2Fixture(t, db, v2StoreRows)

		m := v2MetricsFor(t, w, sesInterrupted)
		if m.LastEventType != "turn_done" || m.SessionError != nil {
			t.Errorf("LastEventType %q, SessionError %+v; want turn_done and no error (an interrupt is not a failure)",
				m.LastEventType, m.SessionError)
		}
	})

	t.Run("unknown_session_reads_nothing", func(t *testing.T) {
		w, db := newV2Store(t)
		loadV2Fixture(t, db, v2StoreRows)
		if m, err := ComputeMetrics(w.transcriptPathFor("ses_not_in_the_store"), ""); m != nil || err != nil {
			t.Errorf("ComputeMetrics(unknown) = %+v, %v; want nil, nil", m, err)
		}
	})
}

// v2MetricsFor reads one session's metrics from the 2.x store, failing the
// test when there are none.
func v2MetricsFor(t *testing.T, w *Watcher, id string) *session.SessionMetrics {
	t.Helper()
	m, err := ComputeMetrics(w.transcriptPathFor(id), "")
	if err != nil {
		t.Fatalf("ComputeMetrics(%s): %v", id, err)
	}
	if m == nil {
		t.Fatalf("ComputeMetrics(%s) = nil, want the session's metrics", id)
	}
	return m
}

// checkV2SessionTotals: the totals and the cost of sesToolTurn are the ones its
// session_v2 row carries.
func checkV2SessionTotals(t *testing.T, m *session.SessionMetrics) {
	t.Helper()
	// session_v2 row: tokens_input 2254, tokens_output 370,
	// tokens_cache_read 23040 — the session's own totals, which include
	// the title call the assistant rows do not carry (the three rows sum
	// to 2219 input).
	if m.CumInputTokens != 2254 || m.CumOutputTokens != 370 || m.CumCacheReadTokens != 23040 {
		t.Errorf("cumulative tokens = in %d / out %d / cache-read %d, want 2254 / 370 / 23040",
			m.CumInputTokens, m.CumOutputTokens, m.CumCacheReadTokens)
	}
	if m.EstimatedCostUSD != 0.0421 {
		t.Errorf("EstimatedCostUSD = %v, want session_v2.cost 0.0421", m.EstimatedCostUSD)
	}
}

// checkV2LatestStep: the model, the context, the text and the turn end of
// sesToolTurn are those of its last assistant row and its idle row.
func checkV2LatestStep(t *testing.T, m *session.SessionMetrics) {
	t.Helper()
	if want := tailer.NormalizeModelName("qwen3.8-27b-splash"); m.ModelName != want {
		t.Errorf("ModelName = %q, want %q (the assistant row's data.model.id)", m.ModelName, want)
	}
	// The last assistant row's tokens: input 2024 + output 232 +
	// reasoning 389 + cache.read 7616 + cache.write 0.
	if m.TotalTokens != 10261 {
		t.Errorf("TotalTokens = %d, want 10261 (the latest step's context)", m.TotalTokens)
	}
	if m.LastEventType != "turn_done" || m.HasOpenToolCall || m.SessionError != nil {
		t.Errorf("LastEventType %q, HasOpenToolCall %t, SessionError %+v; want turn_done, false, nil",
			m.LastEventType, m.HasOpenToolCall, m.SessionError)
	}
	if !strings.Contains(m.LastAssistantText, "couldn't run `date` directly") {
		t.Errorf("LastAssistantText = %q, want the last step's text", m.LastAssistantText)
	}
	if m.LastCWD != fixtureDir {
		t.Errorf("LastCWD = %q, want %q", m.LastCWD, fixtureDir)
	}
}

// checkV2HeldShellCall: a shell call held on a permission is one open tool, and
// its step has not ended.
func checkV2HeldShellCall(t *testing.T, m *session.SessionMetrics) {
	t.Helper()
	if !m.HasOpenToolCall || m.OpenToolCallCount != 1 || len(m.LastOpenToolNames) != 1 || m.LastOpenToolNames[0] != "shell" {
		t.Errorf("open tools = %t / %d / %v, want true / 1 / [shell]",
			m.HasOpenToolCall, m.OpenToolCallCount, m.LastOpenToolNames)
	}
	if m.LastEventType != "assistant_message" {
		t.Errorf("LastEventType = %q mid-step, want assistant_message", m.LastEventType)
	}
}

// checkV2NoRouteFailure: sesFailed ended its turn with the error on its idle
// row.
func checkV2NoRouteFailure(t *testing.T, m *session.SessionMetrics) {
	t.Helper()
	if m.LastEventType != "turn_done" {
		t.Errorf("LastEventType = %q, want turn_done", m.LastEventType)
	}
	se := m.SessionError
	if se == nil || se.Class != "provider.no-route" ||
		se.Message != "Model unavailable: local-splash/fleet-2106-no-such-model" ||
		se.Phase != session.ErrorPhaseTerminal {
		t.Errorf("SessionError = %+v, want the idle row's provider.no-route error, terminal", se)
	}
	// No assistant row exists; the model is the session row's.
	if want := tailer.NormalizeModelName("fleet-2106-no-such-model"); m.ModelName != want {
		t.Errorf("ModelName = %q, want %q (session_v2.model)", m.ModelName, want)
	}
}

// checkV2ReportedCostProvenance (#2061): the cost is opencode's own, and this
// path declares all four token columns it reads.
func checkV2ReportedCostProvenance(t *testing.T, m *session.SessionMetrics) {
	t.Helper()
	providerReported := m.PricingSource == session.PricingSourceProviderReported && len(m.UnpricedModels) == 0 && !m.TokensUnobserved
	if !providerReported {
		t.Errorf("provenance = (%q, %q, %t), want (provider-reported, none, false)",
			m.PricingSource, m.UnpricedModels, m.TokensUnobserved)
	}
	c := m.UsageCoverage
	declaresAllNotExclusion := c != nil && c.ObservesAll() && !c.ExcludesSubagents
	if !declaresAllNotExclusion {
		t.Errorf("UsageCoverage = %+v, want all four token types, subagent exclusion undeclared", m.UsageCoverage)
	}
}

// checkV2ZeroCostIsUnpriced (#2061): a zero cost beside counted tokens cannot
// say "free"; the row does not tell a model that costs nothing from one
// opencode had no price for.
func checkV2ZeroCostIsUnpriced(t *testing.T, m *session.SessionMetrics) {
	t.Helper()
	if m.EstimatedCostUSD != 0 {
		t.Fatalf("lock: EstimatedCostUSD = %v, want session_v2.cost 0", m.EstimatedCostUSD)
	}
	if want := []string{tailer.NormalizeModelName("qwen3.8-27b-splash")}; m.PricingSource != "" || !reflect.DeepEqual(m.UnpricedModels, want) {
		t.Errorf("provenance = (%q, %q), want (\"\", %q)", m.PricingSource, m.UnpricedModels, want)
	}
}

// TestComputeMetrics_V2CountsUserTurns pins SessionMetrics.UserTurns on the
// 2.x store fold (#2109 P5-0). The detector compares it across the hook's pass
// and the store pass that follows, so it must count user rows only — not the
// assistant rows a step rewrites in place, not the idle row — and it must be a
// re-fold: two reads of the same rows give the same count.
func TestComputeMetrics_V2CountsUserTurns(t *testing.T) {
	w, db := newV2Store(t)
	loadV2Fixture(t, db, v2StoreRows)
	userTurns := func(when string) int {
		t.Helper()
		m, err := ComputeMetrics(w.transcriptPathFor(sesToolTurn), "")
		if err != nil || m == nil {
			t.Fatalf("%s: ComputeMetrics = %v, %v; want the session's metrics", when, m, err)
		}
		return m.UserTurns
	}

	// One user row (seq 4), three assistant rows, one idle row.
	if got := userTurns("the fixture turn"); got != 1 {
		t.Fatalf("UserTurns = %d after one user row, three assistant rows and an idle row, want 1", got)
	}
	// An assistant row rewritten in place is the same turn.
	execAll(t, db, `UPDATE session_message SET time_updated = time_updated + 1 WHERE session_id = '`+sesToolTurn+`' AND seq = 27`)
	if got := userTurns("after an assistant rewrite"); got != 1 {
		t.Fatalf("UserTurns = %d after an assistant row was rewritten, want 1", got)
	}
	// A second prompt is a second user turn, and reading again does not add.
	execAll(t, db, `INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data)
		SELECT 'msg_second_prompt', session_id, type, 40, time_created + 200000, time_updated + 200000, data
		FROM session_message WHERE session_id = '`+sesToolTurn+`' AND seq = 4`)
	if got := userTurns("after a second user row"); got != 2 {
		t.Fatalf("UserTurns = %d after a second user row, want 2", got)
	}
	if got := userTurns("on a second read"); got != 2 {
		t.Fatalf("UserTurns = %d on a second read of the same rows, want 2 — the fold must start over each pass", got)
	}
}
