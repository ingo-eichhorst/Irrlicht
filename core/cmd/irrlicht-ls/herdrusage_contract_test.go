package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The consumer's contract, transcribed from Factory's
// crates/factory-agents/src/usage.rs at commit c3caaafe4
// (repos/ingo-eichhorst/factory) — the owner of schema 1. These are NOT the
// types herdrusage.go writes with; they are an independent mirror, so a field
// this mode adds, renames or retypes fails to decode below.
//
// Some fields are Irrlicht's own additions (#2374), marked below. Factory's types
// at 09c439107 do not have them, and its parser drops them: none of its usage
// types refuses unknown fields.
//
// Two places it is stricter than Factory, on purpose:
//   - DisallowUnknownFields: Factory's serde drops unknown fields, which is
//     what keeps transcript text out of its store; refusing them here is how
//     "usage fields only" is checked at the source.
//   - Counts are uint64 as in Rust (u64), so a negative count fails to decode.
type factoryTokenCounts struct {
	Input      *uint64 `json:"input"`
	Output     *uint64 `json:"output"`
	CacheRead  *uint64 `json:"cache_read"`
	CacheWrite *uint64 `json:"cache_write"`
}

type factoryUsageCost struct {
	USD           *float64 `json:"usd"`
	PricingSource *string  `json:"pricing_source"`
}

type factorySubagentUsage struct {
	SessionID string             `json:"session_id"`
	Tokens    factoryTokenCounts `json:"tokens"`
	Cost      factoryUsageCost   `json:"cost"`

	PlanShare *irrlichtPlanShare `json:"plan_share"` // Irrlicht's addition
}

// irrlichtPlanShare is Irrlicht's addition.
type irrlichtPlanShare struct {
	MonthPercent *float64 `json:"month_percent"`
	USD          *float64 `json:"usd"`
	UncoveredUSD *float64 `json:"uncovered_usd"`
}

type factoryRateLimitWindow struct {
	WindowMinutes *uint32  `json:"window_minutes"`
	UsedPercent   *float64 `json:"used_percent"`
	ResetsAt      *string  `json:"resets_at"`
}

type factoryRateLimit struct {
	Provider           *string                  `json:"provider"`
	PlanType           *string                  `json:"plan_type"`
	AttributionQuality *string                  `json:"attribution_quality"`
	Windows            []factoryRateLimitWindow `json:"windows"`
}

type factoryHarnessUsage struct {
	SessionID      string                 `json:"session_id"`
	Adapter        *string                `json:"adapter"`
	Model          *string                `json:"model"`
	Tokens         factoryTokenCounts     `json:"tokens"`
	Cost           factoryUsageCost       `json:"cost"`
	ElapsedSeconds *float64               `json:"elapsed_seconds"`
	ActiveSeconds  *float64               `json:"active_seconds"`
	Subagents      []factorySubagentUsage `json:"subagents"`
	RateLimit      *factoryRateLimit      `json:"rate_limit"`
	Unavailable    map[string]string      `json:"unavailable"`

	// Irrlicht's additions.
	EndedAt    *string            `json:"ended_at"`
	AccountRef *string            `json:"account_ref"`
	PlanShare  *irrlichtPlanShare `json:"plan_share"`
}

type factorySessionUsage struct {
	Schema    uint32                `json:"schema"`
	PaneID    *string               `json:"pane_id"` // Rust: `handle`, alias "pane_id"
	SampledAt *string               `json:"sampled_at"`
	Sessions  []factoryHarnessUsage `json:"sessions"`

	// Irrlicht's additions.
	Unavailable map[string]string `json:"unavailable"`
	Shortened   *struct {
		Sessions  uint64 `json:"sessions"`
		Subagents uint64 `json:"subagents"`
	} `json:"shortened"`
}

// TestHerdrUsage_GoldensMatchFactorysSchema decodes every committed golden
// into the mirror and checks what SessionUsage::parse checks: schema == 1.
// It also checks each `unavailable` key names a field that is null, since a
// reason for a value that is present would contradict the value.
func TestHerdrUsage_GoldensMatchFactorysSchema(t *testing.T) {
	goldens, err := filepath.Glob(filepath.Join("testdata", "herdr-usage", "*", "want*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(goldens) < 15 {
		t.Fatalf("found %d goldens, want every case's (15); the glob must have missed them", len(goldens))
	}
	for _, path := range goldens {
		t.Run(path, func(t *testing.T) { checkGoldenMatchesFactory(t, path) })
	}
}

// checkGoldenMatchesFactory decodes one golden into the mirror and checks it.
func checkGoldenMatchesFactory(t *testing.T, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc factorySessionUsage
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("does not match Factory's schema 1: %v", err)
	}
	if doc.Schema != 1 {
		t.Errorf("schema = %d, want 1 (SessionUsage::parse refuses anything else)", doc.Schema)
	}
	if doc.Sessions == nil {
		t.Error("sessions is absent; an empty pane must still say sessions: []")
	}
	if reason := doc.Unavailable["sessions"]; (reason != "") != (len(doc.Sessions) == 0) {
		t.Errorf("%d sessions with the reason %q; a document has a reason for listing none, and only then", len(doc.Sessions), reason)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	sessions, _ := generic["sessions"].([]any)
	for i, s := range doc.Sessions {
		checkUnavailableKeysAreNull(t, sessions, i, s.Unavailable)
	}
}

// checkUnavailableKeysAreNull checks that each key of sessions[i]'s
// unavailable map names a field that is null in sessions[i].
func checkUnavailableKeysAreNull(t *testing.T, sessions []any, i int, unavailable map[string]string) {
	for key := range unavailable {
		if v, ok := lookupDotted(sessions[i], key); !ok || v != nil {
			t.Errorf("sessions[%d].unavailable names %q, which is %v (present %t), not null", i, key, v, ok)
		}
	}
}

// lookupDotted reads a dotted path such as "subagents.0.tokens.input" from a
// decoded JSON value. ok is false when the path does not exist.
func lookupDotted(v any, path string) (any, bool) {
	cur := v
	for _, part := range strings.Split(path, ".") {
		next, ok := dottedChild(cur, part)
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

// dottedChild reads one part of a dotted path from a decoded JSON object or
// array. ok is false when the node has no such member or element.
func dottedChild(node any, part string) (any, bool) {
	switch n := node.(type) {
	case map[string]any:
		next, ok := n[part]
		return next, ok
	case []any:
		i, ok := dottedIndex(part)
		if !ok || i >= len(n) {
			return nil, false
		}
		return n[i], true
	}
	return nil, false
}

// dottedIndex reads a path part of decimal digits as an array index.
func dottedIndex(part string) (int, bool) {
	i := 0
	for _, c := range part {
		if c < '0' || c > '9' {
			return 0, false
		}
		i = i*10 + int(c-'0')
	}
	return i, true
}

// TestHerdrUsage_ContractMirrorRefusesStrayFields proves the mirror check
// can fail: a document with a non-usage field, and one with a negative count,
// are both refused.
func TestHerdrUsage_ContractMirrorRefusesStrayFields(t *testing.T) {
	for name, doc := range map[string]string{
		"transcript text":  `{"schema":1,"sessions":[{"session_id":"x","message":"hello"}]}`,
		"negative count":   `{"schema":1,"sessions":[{"session_id":"x","tokens":{"input":-1}}]}`,
		"top-level extras": `{"schema":1,"transcript":"x","sessions":[]}`,
	} {
		dec := json.NewDecoder(strings.NewReader(doc))
		dec.DisallowUnknownFields()
		var got factorySessionUsage
		if err := dec.Decode(&got); err == nil {
			t.Errorf("%s: the mirror accepted %s", name, doc)
		}
	}
}
