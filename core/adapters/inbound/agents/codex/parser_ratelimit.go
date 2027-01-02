package codex

import (
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// applyCodexRateLimit sets ev.RateLimit from a token_count event_msg's
// payload.rate_limits. Lives on event_msg.payload.rate_limits and is emitted
// on every API turn (clean cadence — no zero-delta noise like Claude Code's
// statusline). Other event types either don't carry the block or carry stale
// duplicates, so this is a no-op for them.
func applyCodexRateLimit(eventType string, raw map[string]interface{}, ev *tailer.ParsedEvent) {
	if eventType != "event_msg" {
		return
	}
	payload, ok := raw["payload"].(map[string]interface{})
	if !ok {
		return
	}
	if pt, _ := payload["type"].(string); pt == "token_count" {
		ev.RateLimit = extractCodexRateLimits(payload, ev.Timestamp)
	}
}

// codexGeneralLimitID is the limit_id of the plan's general limits. Older
// records, which have no limit_id, are about these too.
const codexGeneralLimitID = "codex"

// extractCodexRateLimits parses payload.rate_limits from a Codex token_count
// event into a tailer.RateLimitSnapshot. Returns nil when no rate_limits
// block is present (older transcripts, or pre-first-response events).
//
// Handles three observed schema versions:
//
//   - v1 (Oct 2025): primary/secondary with window_minutes + resets_in_seconds
//     (relative). 82 samples carry off-by-one minutes (299, 10079); we keep
//     them verbatim — the matching logic downstream tolerates ±1.
//   - v2 (Nov–Dec 2025): adds plan_type + credits, uses resets_at (absolute).
//   - v3 (Jan 2026+): adds limit_id, limit_name, rate_limit_reached_type.
//
// sampledAt is the event's wall-clock time; used as the snapshot timestamp
// and as the anchor when converting v1's relative resets_in_seconds to
// absolute epoch seconds.
//
// This is one of the two places (claudecode/statusline.go is the other)
// that stamps a RateLimitSnapshot's issue #1994 identity fields: reaching
// this line at all means Codex's own transcript reported a rate_limits
// block, which only Codex's OpenAI API ever emits — session-specific,
// confirmed evidence, not a guess from the "codex" adapter name (which
// core/application/services/quotainherit.go's ProviderForSession no longer
// reads). This holds regardless of ChatGPT-subscription vs. API-key auth:
// both talk to the same OpenAI API, so both are confirmed OpenAI evidence
// for THIS session's own cost attribution — auth mode only gates whether a
// session may DONATE its snapshot to a wrapper: that needs a
// ConfirmedAccountRef the AccountBinder stamps from AccountReader (account.go),
// which yields none for a non-chatgpt auth.json — a separate concern.
func extractCodexRateLimits(payload map[string]interface{}, sampledAt time.Time) *tailer.RateLimitSnapshot {
	rl, ok := payload["rate_limits"].(map[string]interface{})
	if !ok {
		return nil
	}
	snap := &tailer.RateLimitSnapshot{
		SampledAt:           sampledAt.Unix(),
		Provider:            tailer.ProviderOpenAI,
		ObservationSource:   "transcript",
		AttributionEvidence: "codex_transcript_rate_limits",
		AttributionQuality:  tailer.AttributionQualityConfirmed,
	}

	if v, ok := rl["plan_type"].(string); ok {
		snap.PlanType = v
	}
	if v, _ := rl["limit_id"].(string); v != "" && v != codexGeneralLimitID {
		snap.QuotaScope, snap.QuotaID = session.QuotaScopeLimit, v
	}
	if v, ok := rl["rate_limit_reached_type"].(string); ok {
		snap.ReachedType = v
	}
	if c, ok := rl["credits"].(map[string]interface{}); ok {
		creds := &tailer.CreditsSnapshot{}
		if v, ok := c["has_credits"].(bool); ok {
			creds.HasCredits = v
		}
		if v, ok := c["unlimited"].(bool); ok {
			creds.Unlimited = v
		}
		if v, ok := c["balance"].(float64); ok {
			creds.Balance = v
		}
		snap.Credits = creds
	}

	// Windows: read primary/secondary in that order so the slice is stable.
	if w := extractCodexRateLimitWindow(rl["primary"], sampledAt); w != nil {
		snap.Windows = append(snap.Windows, *w)
	}
	if w := extractCodexRateLimitWindow(rl["secondary"], sampledAt); w != nil {
		snap.Windows = append(snap.Windows, *w)
	}
	if len(snap.Windows) == 0 && snap.PlanType == "" && snap.Credits == nil {
		// Nothing useful to surface — block was empty.
		return nil
	}
	return snap
}

// extractCodexRateLimitWindow parses one window (primary or secondary) from
// the rate_limits block. Returns nil when the value is missing or not a map.
func extractCodexRateLimitWindow(raw interface{}, sampledAt time.Time) *tailer.RateLimitWindow {
	m, ok := raw.(map[string]interface{})
	if !ok {
		return nil
	}
	w := &tailer.RateLimitWindow{}
	if v, ok := m["used_percent"].(float64); ok {
		w.UsedPercent = v
	}
	if v, ok := m["window_minutes"].(float64); ok {
		w.WindowMinutes = int(v)
	}
	if v, ok := m["resets_at"].(float64); ok && v > 0 {
		w.ResetsAt = int64(v)
	} else if v, ok := m["resets_in_seconds"].(float64); ok && v > 0 {
		// v1 schema: relative seconds. Anchor to the event timestamp so
		// downstream consumers see a consistent absolute epoch.
		w.ResetsAt = sampledAt.Add(time.Duration(v) * time.Second).Unix()
	}
	return w
}
