package main

import (
	"fmt"

	"irrlicht/core/domain/session"
)

// nullReasons is where one listed session records why each of its null
// fields is null: the document entry's unavailable map, under the dotted-path
// prefix the session's fields sit at ("" for the root, "subagents.<i>." for a
// subagent), with the session's adapter as the reasons name it.
type nullReasons struct {
	adapter string
	prefix  string
	into    map[string]string
}

// harnessUsageFor maps one root session and its descendants to schema 1.
func harnessUsageFor(s *session.SessionState, subs []*session.SessionState) harnessUsage {
	u := harnessUsage{
		SessionID:   s.SessionID,
		Adapter:     strPtr(s.Adapter),
		Model:       modelOf(s),
		Unavailable: map[string]string{},
	}
	if u.Model == nil {
		u.Unavailable["model"] = "no model name observed"
	}
	m := s.Metrics
	reasons := nullReasons{adapter: adapterOrUnnamed(s.Adapter), into: u.Unavailable}

	// Children listed beside their parent must not be counted twice. Only an
	// adapter that has established its parents exclude their children's usage
	// may show a parent's own counts next to them; for any other, the counts
	// of every listed session that has listed children — the root included —
	// are withheld.
	excludes := excludesSubagents(m)
	u.Tokens, u.Cost = accountUsage(m, reasons)
	if len(subs) > 0 && !excludes {
		u.Tokens, u.Cost = withheld(reasons)
	}
	u.Subagents = subagentsOf(subs, excludes, u.Unavailable)

	u.ElapsedSeconds = elapsedOf(m, u.Unavailable)
	u.Unavailable["active_seconds"] = "Irrlicht does not record per-session active time"
	u.RateLimit = rateLimitFor(s, u.Unavailable)
	u.AccountRef = accountRefOf(s, u.Unavailable)
	u.PlanShare = planShareOf(s, "", u.Unavailable)
	return u
}

// excludesSubagents reports whether m's adapter has established that a
// parent's counts exclude its children's usage.
func excludesSubagents(m *session.SessionMetrics) bool {
	return m != nil && m.UsageCoverage != nil && m.UsageCoverage.ExcludesSubagents
}

// rateLimitFor maps s's quota snapshot, or records why there is none.
func rateLimitFor(s *session.SessionState, unavailable map[string]string) *rateLimit {
	if m := s.Metrics; m != nil && m.RateLimit != nil {
		return rateLimitOf(m.RateLimit)
	}
	unavailable["rate_limit"] = whyMissing(s, "rate-limit snapshot", "no rate-limit snapshot observed for this session")
	return nil
}

// subagentsOf maps a root's descendants to subagent entries, recording why
// each null is null under "subagents.<i>." in unavailable.
func subagentsOf(subs []*session.SessionState, excludes bool, unavailable map[string]string) []subagentUsage {
	hasKids := map[string]bool{}
	for _, c := range subs {
		hasKids[c.ParentSessionID] = true
	}
	out := make([]subagentUsage, 0, len(subs))
	for i, c := range subs {
		reasons := nullReasons{
			adapter: adapterOrUnnamed(c.Adapter),
			prefix:  fmt.Sprintf("subagents.%d.", i),
			into:    unavailable,
		}
		tokens, cost := accountUsage(c.Metrics, reasons)
		if hasKids[c.SessionID] && !excludes {
			tokens, cost = withheld(reasons)
		}
		out = append(out, subagentUsage{SessionID: c.SessionID, Tokens: tokens, Cost: cost, PlanShare: planShareOf(c, reasons.prefix, unavailable)})
	}
	return out
}

// Dotted paths of a session's nullable numbers below its own prefix, as they
// appear in `unavailable`: tokensPath takes a token type's name.
const (
	tokensPath = "tokens."
	costPath   = "cost.usd"
)

// noUsageYet is the reason while a session has no metrics at all.
const noUsageYet = "no usage observed for this session yet"

// withheld nulls one session's counts and cost because its adapter has not
// established that they exclude its listed subagents.
func withheld(r nullReasons) (tokenCounts, usageCost) {
	reason := fmt.Sprintf("the %s adapter has not established that a parent's counts exclude its listed subagents", r.adapter)
	for _, f := range tokenFields {
		r.into[r.prefix+tokensPath+f.name] = reason
	}
	r.into[r.prefix+costPath] = reason
	return tokenCounts{}, usageCost{}
}

// elapsedOf returns the session's elapsed seconds, or nil with a reason.
// SessionMetrics.ElapsedSeconds reads 0 whenever a metrics path has measured
// no span yet — the tailer's computeMetrics with no event, one event, or
// events under a second apart; hermes' fold until the session row has an
// ended_at — so a 0 is never printed as a measured zero.
func elapsedOf(m *session.SessionMetrics, unavailable map[string]string) *float64 {
	switch {
	case m == nil:
		unavailable["elapsed_seconds"] = noUsageYet
	case m.ElapsedSeconds <= 0:
		unavailable["elapsed_seconds"] = "no elapsed time measured for this session yet"
	default:
		v := float64(m.ElapsedSeconds)
		return &v
	}
	return nil
}

func adapterOrUnnamed(a string) string {
	if a == "" {
		return "unnamed"
	}
	return a
}

func modelOf(s *session.SessionState) *string {
	if m := s.Metrics; m != nil && knownModel(m.ModelName) {
		return strPtr(m.ModelName)
	}
	if knownModel(s.Model) {
		return strPtr(s.Model)
	}
	return nil
}

// knownModel reports whether name names a model: "unknown" is a placeholder.
func knownModel(name string) bool {
	return name != "" && name != "unknown"
}

// rateLimitOf maps a quota snapshot. Provider and attribution quality are the
// snapshot's own stamps — never derived from the adapter's name — and only
// subscription-allowance windows are windows in schema 1's sense.
func rateLimitOf(rl *session.RateLimitSnapshot) *rateLimit {
	out := &rateLimit{
		Provider:           strPtr(rl.Provider),
		PlanType:           strPtr(rl.PlanType),
		AttributionQuality: strPtr(rl.AttributionQuality),
		Windows:            []rateLimitWindow{},
	}
	for i := range rl.Windows {
		w := &rl.Windows[i]
		if !w.IsSubscriptionAllowance() {
			continue
		}
		win := rateLimitWindow{}
		if w.WindowMinutes > 0 {
			minutes := w.WindowMinutes
			win.WindowMinutes = &minutes
		}
		used := w.UsedPercent
		win.UsedPercent = &used
		if w.ResetsAt > 0 {
			win.ResetsAt = strPtr(rfc3339(w.ResetsAt))
		}
		out.Windows = append(out.Windows, win)
	}
	return out
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
