package metrics

import (
	"testing"

	"irrlicht/core/domain/session"
)

// Issue #2378: the name of a separate limit survives the way into the tailer's
// cache and back, or its readings would pass for those of the general limits.
func TestRateLimitConversion_KeepsTheQuotaScope(t *testing.T) {
	got := RateLimitToDomain(domainRateLimitToTailer(&session.RateLimitSnapshot{QuotaScope: session.QuotaScopeLimit, QuotaID: "codex_other"}))
	if got == nil || got.QuotaScope != session.QuotaScopeLimit || got.QuotaID != "codex_other" {
		t.Errorf("after both conversions the snapshot is %+v, want the limit codex_other", got)
	}
}
