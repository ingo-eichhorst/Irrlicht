package session

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"irrlicht/core/internal/stringfields"
)

// keptStrings lists the string fields that stay in a numbers-only session, and
// with them the reason a new field has to be added here or dropped in DropText:
// each is an id, a fixed word, a path, or a name that does not come from the
// conversation.
var keptStrings = []string{
	"AccountBinding.Ref",
	"Adapter",
	"CWD",
	"Confidence",
	"DaemonVersion",
	"GitBranch",
	"HeadCommit",
	"LastEvent",
	"LastMatcher",
	"Launcher.HerdrPaneID",
	"Launcher.HerdrSocketPath",
	"Launcher.HostBundleID",
	"Launcher.ITermSessionID",
	"Launcher.KittyListenOn",
	"Launcher.KittyWindowID",
	"Launcher.TTY",
	"Launcher.TermProgram",
	"Launcher.TermSessionID",
	"Launcher.TmuxPane",
	"Launcher.TmuxSocket",
	"Metrics.AgentVersion",
	"Metrics.AppliedTaskDeltas.ID",
	"Metrics.AppliedTaskDeltas.Op",
	"Metrics.AppliedTaskDeltas.Status",
	"Metrics.BackgroundProcessOutputs",
	"Metrics.BackgroundProcessPIDs",
	"Metrics.BillingArrangement",
	"Metrics.CO2Tier",
	"Metrics.CacheBloatExplanation",
	"Metrics.CacheBloatTooltip",
	"Metrics.ExecutionConfidenceTooltip",
	"Metrics.LastCWD",
	"Metrics.LastEventType",
	"Metrics.LastOpenToolNames",
	"Metrics.ModelLimits.Name",
	"Metrics.ModelName",
	"Metrics.OpenBackgroundAgentIDs",
	"Metrics.PassAccess.Calls.ID",
	"Metrics.PassAccess.Calls.Targets.Area",
	"Metrics.PassAccess.Calls.Targets.Source",
	"Metrics.PassAccess.Calls.Targets.Use",
	"Metrics.PassAccess.Calls.Tool",
	"Metrics.PassAccess.Decisions.ID",
	"Metrics.PassAccess.File", // the last part of TranscriptPath
	"Metrics.PassCWDs",
	"Metrics.PassEventTypes",
	"Metrics.PermissionMode",
	"Metrics.PressureLevel",
	"Metrics.PricingSource",
	"Metrics.RateLimit.AttributionEvidence",
	"Metrics.RateLimit.AttributionQuality",
	"Metrics.RateLimit.ConfirmedAccountRef",
	"Metrics.RateLimit.Credits.Currency",
	"Metrics.RateLimit.ObservationSource",
	"Metrics.RateLimit.PlanType",
	"Metrics.RateLimit.Product",
	"Metrics.RateLimit.Provider",
	"Metrics.RateLimit.QuotaID",
	"Metrics.RateLimit.QuotaScope",
	"Metrics.RateLimit.ReachedType",
	"Metrics.RateLimit.RetrievalFailure",
	"Metrics.RateLimit.Windows.LimitKind",
	"Metrics.RateLimit.Windows.Measure",
	"Metrics.SessionError.Class",
	"Metrics.SessionError.Phase",
	"Metrics.SubagentCompletions.AgentID",
	"Metrics.SubagentCompletions.Status",
	"Metrics.SubagentCompletions.ToolUseID",
	"Metrics.TaskEstimate.Source",
	"Metrics.Tasks.ID",
	"Metrics.Tasks.Status",
	"Metrics.TranscriptProvider", // one of the Provider constants, never the transcript's own word
	"Metrics.UnpricedModels",
	"Metrics.UsageCoverage.TokenTypes",
	"Model",
	"NumbersOnly",
	"ParentSessionID",
	"PlanUsage.Days.Day",
	"PlanUsage.Provider",
	"PlanUsage.Ref",
	"ProjectName",
	"Refs.Source", // labels are written by the program that owns the pane, not in the conversation
	"Refs.Value",
	"Refs.key",
	"Route.Endpoint",
	"Route.SettingsFile",
	"Route.Source",
	"Route.Status",
	"SessionID",
	"State",
	"TranscriptPath",
	"YieldState",
}

func TestDropText_LeavesNoUnlistedText(t *testing.T) {
	var s SessionState
	stringfields.Fill(&s)
	before := stringfields.Left(s)
	for _, text := range []string{"Metrics.SessionTitle", "Metrics.LastAssistantText", "Metrics.Tasks.Subject", "Metrics.SessionError.Message", "Background.Name"} {
		if !slices.Contains(before, text) {
			t.Fatalf("the fixture does not fill %s, so the check below would not miss it", text)
		}
	}
	s.DropText()
	if got := stringfields.Left(s); !slices.Equal(got, keptStrings) {
		t.Errorf("strings left after DropText:\n%s", strings.Join(got, "\n"))
	}
}

// TestDropText_TripwireSeesANewField is the mutation for the test above: a
// session with one more string field, which DropText knows nothing about.
func TestDropText_TripwireSeesANewField(t *testing.T) {
	grown := struct {
		SessionState
		Remark string
	}{}
	stringfields.Fill(&grown)
	grown.DropText()
	if got := stringfields.Left(grown); slices.Equal(got, keptStrings) || !slices.Contains(got, "Remark") {
		t.Errorf("a new text field was not noticed: %v", got)
	}
}

// keptUsageStrings lists the string fields of UsageSnapshot, which is all that
// outlives a session and its subagents (FinishedSession, FinishedSubagent). The
// snapshot is made from a last read of the transcript, text included, so only
// what it leaves out keeps the text of a numbers-only session from being stored.
var keptUsageStrings = []string{
	"ModelName",
	"PricingSource",
	"UnpricedModels",
	"UsageCoverage.TokenTypes",
}

func TestUsageSnapshot_TakesNoUnlistedText(t *testing.T) {
	var m SessionMetrics
	stringfields.Fill(&m)
	if before := stringfields.Left(m); !slices.Contains(before, "SessionTitle") {
		t.Fatalf("the fixture has no title, so the check below would not miss it: %v", before)
	}
	if got := stringfields.Left(UsageSnapshot(&m)); !slices.Equal(got, keptUsageStrings) {
		t.Errorf("strings in the usage kept of an ended session:\n%s", strings.Join(got, "\n"))
	}
}

// The records around that usage have only these strings of their own.
func TestFinishedRecords_HaveNoUnlistedText(t *testing.T) {
	var ended FinishedSession
	var subagent FinishedSubagent
	stringfields.Fill(&ended)
	stringfields.Fill(&subagent)
	ended.Usage, subagent.Usage = nil, nil
	for _, c := range []struct {
		record any
		want   []string
	}{
		{ended, []string{"Adapter", "HerdrPaneID", "HerdrSocketPath", "SessionID"}},
		{subagent, []string{"Adapter", "ParentSessionID", "SessionID"}},
	} {
		if got := stringfields.Left(c.record); !slices.Equal(got, c.want) {
			t.Errorf("strings in %T: %v, want %v", c.record, got, c.want)
		}
	}
}

func textMetrics(text string) *SessionMetrics {
	return &SessionMetrics{
		TotalTokens: 7, LastEventType: "turn_done", LastAssistantText: text, SessionTitle: "a title",
		Tasks:        []Task{{ID: "1", Subject: "a subject", Status: "completed", CompletedAt: 5}},
		SessionError: &SessionError{Class: "provider", Message: "a message"},
		TaskEstimate: &TaskEstimate{TotalRounds: 3, Risk: "a risk"},
	}
}

func TestDropText_KeepsWhatTheLastMessageAsks(t *testing.T) {
	for text, want := range map[string]bool{"Shall I go on?": true, "All done.": false, "": false} {
		m := textMetrics(text)
		if got := m.IsWaitingForUserInput(); got != want {
			t.Fatalf("with the text %q: waiting = %v, want %v", text, got, want)
		}
		for range 2 { // dropping again changes nothing
			m.DropText()
			if got := m.IsWaitingForUserInput(); got != want {
				t.Errorf("without the text %q: waiting = %v, want %v", text, got, want)
			}
		}
	}
}

// The metrics may share their structs with the collector or with another
// session copy, which keep their text.
func TestDropText_WritesToNothingShared(t *testing.T) {
	m := textMetrics("Shall I go on?")
	s := &SessionState{Metrics: m, Background: &BackgroundAgent{Name: "a job", Detached: true}}
	copied, metrics := *s, *m
	copied.Metrics = &metrics
	copied.DropText()
	if m.Tasks[0].Subject == "" || m.SessionError.Message == "" || m.TaskEstimate.Risk == "" || s.Background.Name == "" {
		t.Errorf("dropping the copy's text changed the original: %+v, %+v", m, s.Background)
	}
	if got := metrics.Tasks[0]; got.ID != "1" || got.Status != "completed" || got.CompletedAt != 5 {
		t.Errorf("the task's numbers are gone: %+v", got)
	}
	if !copied.Background.Detached || metrics.TaskEstimate.TotalRounds != 3 || metrics.SessionError.Class != "provider" {
		t.Errorf("more than text is gone: %+v, %+v", metrics, copied.Background)
	}
}

// A stop hook brings the last message's text on a way of its own.
func TestSetLastAssistantText_NumbersOnly(t *testing.T) {
	m := textMetrics("All done.")
	m.SetLastAssistantText("Shall I go on?")
	if m.LastAssistantText != "Shall I go on?" || m.LastTextAsks != nil {
		t.Errorf("an ordinary session did not take the text: %+v", m)
	}
	m = textMetrics("All done.")
	m.DropText()
	for text, want := range map[string]bool{"Shall I go on?": true, "All done.": false} {
		m.SetLastAssistantText(text)
		if m.LastAssistantText != "" || m.IsWaitingForUserInput() != want {
			t.Errorf("after the hook's %q: text %q, waiting %v, want no text and %v", text, m.LastAssistantText, m.IsWaitingForUserInput(), want)
		}
	}
}

// A new reading replaces the verdict as it replaces the text, and a rolled
// transcript that has read nothing yet keeps both.
func TestMergeMetrics_LastTextAsks(t *testing.T) {
	old := textMetrics("Shall I go on?")
	old.DropText()
	if got := MergeMetrics(textMetrics("All done."), old); got.LastTextAsks != nil || got.IsWaitingForUserInput() {
		t.Errorf("the old verdict outlived the new text: %+v", got)
	}
	rolled := MergeMetrics(&SessionMetrics{}, old)
	rolled.KeepFinishedTurn(old)
	if !rolled.IsWaitingForUserInput() {
		t.Error("the finished turn lost its question")
	}
}

func TestNumbersOnlyFields_OmittedByDefault(t *testing.T) {
	data, err := json.Marshal(SessionState{Metrics: &SessionMetrics{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"numbers_only", "last_text_asks"} {
		if strings.Contains(string(data), key) {
			t.Errorf("%s is in the JSON of an ordinary session: %s", key, data)
		}
	}
}
