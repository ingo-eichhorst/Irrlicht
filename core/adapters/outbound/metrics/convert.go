package metrics

import (
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// domainRateLimitToTailer is the inbound counterpart to RateLimitToDomain
// — used by IngestRateLimit when the HTTP layer hands us a domain-typed
// snapshot that has to land inside the tailer's mirror type.
func domainRateLimitToTailer(src *session.RateLimitSnapshot) *tailer.RateLimitSnapshot {
	if src == nil {
		return nil
	}
	dst := &tailer.RateLimitSnapshot{
		PlanType:         src.PlanType,
		ReachedType:      src.ReachedType,
		SampledAt:        src.SampledAt,
		LastSuccessAt:    src.LastSuccessAt,
		LastAttemptAt:    src.LastAttemptAt,
		RetrievalFailure: src.RetrievalFailure,

		// The issue #1994 identity stamp — carried through this boundary so
		// a snapshot claudecode/statusline.go stamps (already domain-typed
		// when it reaches IngestRateLimit) survives its round trip through
		// the tailer's own in-memory cache and back out via
		// RateLimitToDomain below.
		Provider:            src.Provider,
		ObservationSource:   src.ObservationSource,
		AttributionEvidence: src.AttributionEvidence,
		AttributionQuality:  src.AttributionQuality,
		QuotaScope:          src.QuotaScope,
		QuotaID:             src.QuotaID,
	}
	if len(src.Windows) > 0 {
		dst.Windows = make([]tailer.RateLimitWindow, len(src.Windows))
		for i, w := range src.Windows {
			dst.Windows[i] = tailer.RateLimitWindow{
				UsedPercent:   w.UsedPercent,
				WindowMinutes: w.WindowMinutes,
				ResetsAt:      w.ResetsAt,
			}
		}
	}
	if src.Credits != nil {
		dst.Credits = &tailer.CreditsSnapshot{
			HasCredits: src.Credits.HasCredits,
			Unlimited:  src.Credits.Unlimited,
			Balance:    src.Credits.Balance,
		}
	}
	return dst
}

// RateLimitToDomain converts a tailer-side snapshot to its domain mirror.
func RateLimitToDomain(src *tailer.RateLimitSnapshot) *session.RateLimitSnapshot {
	if src == nil {
		return nil
	}
	dst := &session.RateLimitSnapshot{
		PlanType:         src.PlanType,
		ReachedType:      src.ReachedType,
		SampledAt:        src.SampledAt,
		LastSuccessAt:    src.LastSuccessAt,
		LastAttemptAt:    src.LastAttemptAt,
		RetrievalFailure: src.RetrievalFailure,

		// The issue #1994 identity stamp — carried through this boundary so
		// a snapshot codex/parser_ratelimit.go stamps still carries it once it reaches
		// the domain type ProviderForSession reads.
		Provider:            src.Provider,
		ObservationSource:   src.ObservationSource,
		AttributionEvidence: src.AttributionEvidence,
		AttributionQuality:  src.AttributionQuality,
		QuotaScope:          src.QuotaScope,
		QuotaID:             src.QuotaID,
	}
	if len(src.Windows) > 0 {
		dst.Windows = make([]session.RateLimitWindow, len(src.Windows))
		for i, w := range src.Windows {
			dst.Windows[i] = session.RateLimitWindow{
				UsedPercent:   w.UsedPercent,
				WindowMinutes: w.WindowMinutes,
				ResetsAt:      w.ResetsAt,
			}
		}
	}
	if src.Credits != nil {
		dst.Credits = &session.CreditsSnapshot{
			HasCredits: src.Credits.HasCredits,
			Unlimited:  src.Credits.Unlimited,
			Balance:    src.Credits.Balance,
		}
	}
	return dst
}

// tailerTaskEstimateToDomain converts a tailer-side task estimate to its
// domain mirror.
// enrichTaskForecast layers the live-only task estimate + completion forecast
// onto result, anchored at `now`. Shared by the live ComputeMetrics
// (now = time.Now()) and the replay ComputeMetricsTimeline (now = a turn's
// VirtualTime) so the two paths can't drift (#753).
//
// A fresh in-band marker is the agent's own holistic estimate and wins; when
// none survives (claude ≥2.1.162 drops mid-task text blocks, #604) — or the
// surviving one has gone stale while the task list kept moving (#622) — the
// estimate derives from the task list's completion stamps. FresherTaskEstimate
// holds the grace rule; the forecast base must follow whichever source won.
func enrichTaskForecast(result *session.SessionMetrics, markerEst, markerBase *session.TaskEstimate, now time.Time) {
	if markerEst != nil {
		markerEst.Source = session.MarkerEstimateSource
	}
	tasksEst, tasksBase := session.TaskEstimateFromTasks(result.Tasks)
	result.TaskEstimate = session.FresherTaskEstimate(markerEst, tasksEst, now)
	estBase := markerBase
	if result.TaskEstimate == tasksEst && tasksEst != nil {
		estBase = tasksBase
	}
	if result.TaskEstimate != nil {
		if eta := session.ForecastTaskCompletion(result.TaskEstimate, estBase, result.ElapsedSeconds, now); eta != nil {
			etaUnix := eta.Unix()
			result.TaskCompletionEta = &etaUnix
		}
	}
}

func tailerTaskEstimateToDomain(src *tailer.TaskEstimate) *session.TaskEstimate {
	if src == nil {
		return nil
	}
	return &session.TaskEstimate{
		TotalRounds:     src.TotalRounds,
		CompletedRounds: src.CompletedRounds,
		Risk:            src.Risk,
		Confidence:      src.Confidence,
		UpdatedAt:       src.ObservedAt,
	}
}

// tailerRateLimitHistoryToDomain copies the rolling history into the
// domain-typed slice the forecast helper consumes.
func tailerRateLimitHistoryToDomain(src []tailer.RateLimitSnapshot) []session.RateLimitSnapshot {
	if len(src) == 0 {
		return nil
	}
	dst := make([]session.RateLimitSnapshot, len(src))
	for i := range src {
		converted := RateLimitToDomain(&src[i])
		dst[i] = *converted
	}
	return dst
}
